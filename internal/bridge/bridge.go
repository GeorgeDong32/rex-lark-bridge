package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

type Deps struct {
	DB     *Store
	Config config.Config
	CLI    RexCLI
	// Transports: one per profile (bot identity). Inbound arrives tagged with its profile; outbound goes out
	// through the binding's profile.
	Transports map[string]Transport
	Log        func(string)
	// The inbox's sweeper, told after each download and stopped with the bridge.
	Inbox  InboxTrigger
	Timers Timers
	// OnFatal is called when the watchdog gives up on a Feishu connection; the bridge is expected to exit
	// and be started again.
	OnFatal func(reason string)
	Now     func() int64
}

// InboxTrigger is what the bridge needs from the inbox's sweeper.
type InboxTrigger interface {
	Trigger()
	Stop()
}

// How often the watchdog looks at the Feishu connections and at the clock.
const WatchdogIntervalMS = 60_000

// SleepJumpMS: a look that comes back this much later than its interval means the machine slept in between.
const SleepJumpMS = 120_000

// WatchdogFatalChecks: looks in a row without a connection before the watchdog gives up on it.
const WatchdogFatalChecks = 3

// WatchdogRepeatEvery: after the third look, a connection still missing is spoken of every this many looks.
const WatchdogRepeatEvery = 15

// OutboxRetryMS: how often a card Feishu could not take is tried again, while there is one.
const OutboxRetryMS = 15_000

// TabLabelTTLMS: how long a tab's name as Rex showed it is trusted: it is on every card, and Rex is asked once.
const TabLabelTTLMS = 10 * 60_000

// ReplyTargetTTLMS: `rex-lark reply` nests under the group's last message if it is this recent; otherwise top-level.
const ReplyTargetTTLMS = 30 * 60 * 1000

// DeliveredReaction marks a Feishu message as delivered to the terminal; removed once the agent answers.
const DeliveredReaction = "OK"

// MaxAgentFiles: files per `rex-lark reply --file`.
const MaxAgentFiles = 4

const usage = "用法：在目标终端里运行 `rex-lark bind` 拿到 bind id，再在这里发 `bind <id>`；`unbind` 解除绑定；`home` 把本群设为该终端的主渠道（rex-lark reply 不带 --to 时发到这里）；`monitor on|off` 本机所有终端本地发起的轮次结束是否也发 ✅ Done；`status` 查看绑定"

type inboundMark struct {
	messageID string
	at        int64
}

type tabNameEntry struct {
	label string
	at    int64
}

type Bridge struct {
	deps     Deps
	queue    *NotifyQueue
	terminal *rex.Terminal
	turns    *Turns
	streams  *StreamRegistry
	now      func() int64
	timers   Timers
	bots     map[string]string // open id → profile of every bot this bridge serves

	mu             sync.Mutex
	pendingReplies map[string][]inboundMark
	lastInbound    map[string]inboundMark
	downChecks     map[string]int64
	givenUp        map[string]bool
	lastLookAt     *int64
	rexEventsUp    bool
	tabNames       map[string]tabNameEntry
	chatNames      map[string]string
	watchdog       any
	outboxTimer    any
	watchdogHalt   bool
}

func New(deps Deps) *Bridge {
	if deps.Log == nil {
		deps.Log = func(string) {}
	}
	if deps.Now == nil {
		deps.Now = func() int64 { return time.Now().UnixMilli() }
	}
	timers := deps.Timers.orBackground()
	turns := NewTurns(TurnOptions{RemoteTurnWindowMS: deps.Config.RemoteTurnWindowMS, DoneSuppressAfterReplyMS: deps.Config.DoneSuppressAfterReplyMS, Now: deps.Now})
	b := &Bridge{
		deps:           deps,
		terminal:       rex.NewTerminal(TracedCLI(deps.CLI), rex.TerminalOptions{SubmitDelayMS: deps.Config.SubmitDelayMS, SubmitVerifyMS: deps.Config.SubmitVerifyMS, BeforeSubmit: turns.Injected, Log: deps.Log}),
		turns:          turns,
		streams:        NewStreamRegistry(),
		now:            deps.Now,
		timers:         timers,
		bots:           map[string]string{},
		pendingReplies: map[string][]inboundMark{},
		lastInbound:    map[string]inboundMark{},
		downChecks:     map[string]int64{},
		givenUp:        map[string]bool{},
		tabNames:       map[string]tabNameEntry{},
		chatNames:      map[string]string{},
	}
	b.queue = NewNotifyQueue(deps.Config.DebounceMS, deps.Config.BlockedHoldMS, b.deliver, deps.Log, timers)
	ctx := context.Background()
	if pending, _ := deps.DB.OutboxPending(ctx); pending > 0 {
		b.armOutbox() // cards kept by an earlier run
	}
	b.watchdog = b.timers.Set(b.look, WatchdogIntervalMS*time.Millisecond)
	return b
}

// BindInbound wires every transport's inbound handler and learns each bot's open id. Call once before running.
func (b *Bridge) BindInbound(ctx context.Context) error {
	for profile, transport := range b.deps.Transports {
		if namer, ok := transport.(Namer); ok {
			if id, err := namer.BotOpenID(ctx); err == nil && id != "" {
				b.mu.Lock()
				b.bots[id] = profile
				b.mu.Unlock()
			}
		}
	}
	for profile, transport := range b.deps.Transports {
		transport.OnMessage(func(ctx context.Context, m *lark.InboundMessage) error {
			b.onInbound(ctx, profile, m)
			return nil
		})
	}
	return nil
}

// Handle takes what the Rex event stream reported.
func (b *Bridge) Handle(ctx context.Context, ev rex.Event) error {
	switch ev.Type {
	case "connected":
		b.mu.Lock()
		b.rexEventsUp = true
		b.mu.Unlock()
		return b.Resync(ctx)
	case "disconnected":
		b.mu.Lock()
		b.rexEventsUp = false
		b.mu.Unlock()
		return nil
	case "status":
		return b.handleStatus(ctx, ev.SessionID, ev.BlockID, ev.Record.State, ev.Record, ev.Reason)
	case "removed":
		if err := b.deps.DB.BlockStateUpsert(ctx, db.BlockState{BlockID: ev.BlockID, SessionID: ev.SessionID}); err != nil {
			return err
		}
		b.queue.CancelBlocked(ev.BlockID)
		return nil
	case "closed":
		return b.handleClosed(ctx, ev.BlockID)
	}
	return nil
}

func notifyStatesHas(states []string, state string) bool {
	for _, s := range states {
		if s == state {
			return true
		}
	}
	return false
}

func parseISOTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseISO reads a status record's `updated_at` the way `Date.parse` did: zero when it cannot.
func parseISO(s string) int64 {
	if t, ok := parseISOTime(s); ok {
		return t.UnixMilli()
	}
	return 0
}

// streamLagMS: how long after Rex stamped the record the bridge saw it, or -1 when timing is off or the
// stamp cannot be read. The stamps come from the same clock, so this is the event stream's own latency.
func streamLagMS(updatedAt string, arrivedAt time.Time) float64 {
	if !timing {
		return -1
	}
	t, ok := parseISOTime(updatedAt)
	if !ok {
		return -1
	}
	return round1(ms(arrivedAt.Sub(t)))
}

func (b *Bridge) handleStatus(ctx context.Context, sessionID, blockID, state string, record rex.StatusRecord, reason string) error {
	dbst, cfg, log := b.deps.DB, b.deps.Config, b.deps.Log
	var arrivedAt time.Time
	var tr *trace
	if timing {
		arrivedAt = time.Now()
		tr = newTrace("status-event")
		defer func() {
			tr.end(map[string]any{"state": state, "reason": reason, "block": rex.ShortID(blockID), "stream_lag_ms": streamLagMS(record.UpdatedAt, arrivedAt)})
		}()
	}
	b.terminal.NotifyState(blockID, state)
	bindings, err := dbst.ListBindingsByBlock(ctx, blockID)
	if err != nil {
		return err
	}
	if len(bindings) == 0 {
		return nil
	}
	prev, _ := dbst.BlockStateGet(ctx, blockID)
	if state == "working" && (prev == nil || prev.LastState == nil || *prev.LastState != "working") {
		b.turns.Started(blockID)
	}
	if err := dbst.BlockStateUpsert(ctx, db.BlockState{BlockID: blockID, SessionID: sessionID, LastState: &state, LastStatusAt: &record.UpdatedAt}); err != nil {
		return err
	}
	tr.mark("db")
	if state != "blocked" {
		b.queue.CancelBlocked(blockID)
	}
	if reason == "resync" && state == "done" {
		return nil
	}
	if !notifyStatesHas(cfg.NotifyStates, state) {
		return nil
	}
	if prev != nil && prev.LastNotifiedAt != nil && parseISO(*prev.LastNotifiedAt) >= parseISO(record.UpdatedAt) {
		log(fmt.Sprintf("[%s] %s 已通知过（%s），跳过", rex.ShortID(blockID), state, reason))
		return nil
	}
	b.queue.Push(StatusEvent{
		SessionID: sessionID,
		BlockID:   blockID,
		State:     state,
		Kind:      record.Kind,
		App:       record.App,
		Msg:       record.Msg,
		UpdatedAt: record.UpdatedAt,
		Reason:    reason,
		Arrived:   arrivedAt,
	})
	return nil
}

func (b *Bridge) handleClosed(ctx context.Context, blockID string) error {
	dbst, cfg, log := b.deps.DB, b.deps.Config, b.deps.Log
	if err := dbst.BlockStateDelete(ctx, blockID); err != nil {
		return err
	}
	binding, _ := dbst.BindingByBlock(ctx, blockID)
	channels, _ := dbst.ListBindingsByBlock(ctx, blockID)
	for _, bind := range channels {
		if err := b.releaseBinding(ctx, bind); err != nil {
			return err
		}
	}
	transport := b.deps.Transports[bindingProfile(binding)]
	if binding != nil && transport != nil && cfg.NotifyBlockClosed {
		spec := NoticeCard(NoticeCardInput{
			Provenance: Provenance{Workspace: labelOr(binding.Label, filepath.Base(binding.Path)), BlockLabel: b.tabName(ctx, blockID, *binding.SessionID), BlockID: rex.ShortID(blockID), HostLabel: cfg.HostLabel, Time: FormatTime(time.Now().UTC().Format(time.RFC3339Nano), "")},
			Emoji:      "👋", Text: "终端已退出，绑定已解除",
		})
		b.mu.Lock()
		delete(b.tabNames, blockID)
		b.mu.Unlock()
		for _, c := range channels {
			if err := transport.PostCard(ctx, c.ChatID, spec, ""); err != nil {
				log(fmt.Sprintf("通知终端关闭失败: %v", err))
			}
		}
	}
	return nil
}

func bindingProfile(binding *db.Binding) string {
	if binding == nil {
		return ""
	}
	return binding.Profile
}

func (b *Bridge) latestInboundChannel(profile string, channels []Channel) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var latest *inboundMark
	latestChat := ""
	for _, c := range channels {
		if hit, ok := b.lastInbound[profile+":"+c.ChatID]; ok && (latest == nil || hit.at > latest.at) {
			mark := hit
			latest, latestChat = &mark, c.ChatID
		}
	}
	if latest != nil && b.now()-latest.at < ReplyTargetTTLMS {
		return latestChat
	}
	return ""
}

func (b *Bridge) channelsOf(ctx context.Context, binding db.Binding) ([]Channel, string) {
	home, _ := b.deps.DB.HomeGet(ctx, binding.Profile, *binding.BlockID)
	rows, _ := b.deps.DB.ListBindingsByBlock(ctx, *binding.BlockID)
	channels := make([]Channel, len(rows))
	for i, bind := range rows {
		channels[i] = Channel{ChatID: bind.ChatID, Label: bind.ChatID, Home: bind.ChatID == home, BoundAt: bind.BoundAt}
	}
	return channels, home
}

func chatLabel(ctx context.Context, transport Transport, chatID string) string {
	namer, ok := transport.(Namer)
	if !ok {
		return chatID
	}
	return WithinMS(ctx, func(ctx context.Context) string { return namer.ChatLabel(ctx, chatID) }, LabelTimeoutMS, chatID)
}

// boundTabs: every bound tab once, however many chats are bound to it.
func (b *Bridge) boundTabs(ctx context.Context) []db.Binding {
	all, _ := b.deps.DB.ListBindings(ctx)
	seen := map[string]bool{}
	var out []db.Binding
	for _, bind := range all {
		if bind.IsStream() || seen[*bind.BlockID] {
			continue
		}
		seen[*bind.BlockID] = true
		out = append(out, bind)
	}
	return out
}

// look, every minute. A clock that jumped means the machine slept: the bound tabs are reconciled, and the
// long connection finds its own way back (the official client notices its pings going unanswered). A
// connection still missing after `WatchdogFatalChecks` looks is one nobody is reconnecting. The default
// identity's is the bridge's end; a secondary identity's only when every connection is missing, as at start a
// secondary identity that fails to connect is served without. The bridge is told to exit, and launchd starts
// it again.
func (b *Bridge) look() {
	b.mu.Lock()
	if b.watchdogHalt {
		b.mu.Unlock()
		return
	}
	ctx := context.Background()
	now := b.now()
	if b.lastLookAt != nil && now-*b.lastLookAt > WatchdogIntervalMS+SleepJumpMS {
		b.deps.Log(fmt.Sprintf("时钟跳了 %d 秒，按休眠唤醒处理：对账绑定终端", (now-*b.lastLookAt)/1000))
		go func() { _ = b.Resync(ctx) }()
	}
	b.lastLookAt = &now
	var reporting []string
	for profile, transport := range b.deps.Transports {
		if _, ok := transport.(HealthReporter); ok {
			reporting = append(reporting, profile)
		}
	}
	for profile, transport := range b.deps.Transports {
		reporter, ok := transport.(HealthReporter)
		if !ok {
			continue
		}
		if reporter.Health().Connected {
			delete(b.downChecks, profile)
			continue
		}
		checks := b.downChecks[profile] + 1
		b.downChecks[profile] = checks
		if checks <= WatchdogFatalChecks || (checks-WatchdogFatalChecks)%WatchdogRepeatEvery == 0 {
			b.deps.Log(fmt.Sprintf("飞书连接（%s）未就绪，第 %d 次检查", profile, checks))
		}
	}
	// The default identity is the bridge; a secondary one is given up on only when nothing is left connected.
	allDown := len(reporting) > 0
	for _, profile := range reporting {
		if _, down := b.downChecks[profile]; !down {
			allDown = false
		}
	}
	var fatal []string
	for profile, checks := range b.downChecks {
		if checks < WatchdogFatalChecks || b.givenUp[profile] || (profile != profiles.DefaultProfile && !allDown) {
			continue
		}
		b.givenUp[profile] = true
		fatal = append(fatal, fmt.Sprintf("飞书连接（%s）连续 %d 次检查未就绪，退出交由 launchd 拉起", profile, checks))
	}
	if !b.watchdogHalt {
		b.watchdog = b.timers.Set(b.look, WatchdogIntervalMS*time.Millisecond)
	}
	onFatal := b.deps.OnFatal
	b.mu.Unlock()
	for _, reason := range fatal {
		if onFatal != nil {
			onFatal(reason)
		}
	}
}

// TransportHealth is each transport's connection, by profile; a transport without a connection of its own is left out.
func (b *Bridge) TransportHealth() map[string]lark.TransportHealth {
	out := map[string]lark.TransportHealth{}
	for profile, transport := range b.deps.Transports {
		if reporter, ok := transport.(HealthReporter); ok {
			out[profile] = reporter.Health()
		}
	}
	return out
}

// RexEventsConnected: whether the Rex event stream is up, as its last coming or going said.
func (b *Bridge) RexEventsConnected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rexEventsUp
}

// Resync snapshots each bound tab's root record, so a blocked state that happened while the bridge was down
// still reaches Feishu. Dedupe happens downstream.
func (b *Bridge) Resync(ctx context.Context) error {
	tabs := b.boundTabs(ctx)
	targets := make([]rex.Target, len(tabs))
	for i, t := range tabs {
		targets[i] = rex.Target{BlockID: *t.BlockID, SessionID: *t.SessionID}
	}
	events, err := rex.ResyncBound(ctx, b.deps.CLI, targets, b.deps.Log, rex.Observe{})
	if err != nil {
		return err
	}
	for _, e := range events {
		if err := b.handleStatus(ctx, e.SessionID, e.BlockID, e.State, rex.StatusRecord{Kind: e.Kind, App: e.App, Msg: e.Msg, UpdatedAt: e.UpdatedAt}, "resync"); err != nil {
			return err
		}
	}
	b.deps.Log(fmt.Sprintf("对账完成：%d 个绑定终端有状态记录", len(events)))
	return nil
}

func (b *Bridge) deliver(ev StatusEvent) error {
	ctx := context.Background()
	dbst, cfg, log := b.deps.DB, b.deps.Config, b.deps.Log
	var tr *trace
	if timing {
		tr = newTrace("deliver")
		defer func() { tr.end(map[string]any{"state": ev.State, "reason": ev.Reason}) }()
		ctx = withTrace(ctx, tr)
		if !ev.Arrived.IsZero() {
			// The trace starts when the event arrived, so the queue's wait is the first segment.
			tr.started = ev.Arrived
			tr.mark("queue-wait")
		}
	}
	binding, _ := dbst.BindingByBlock(ctx, ev.BlockID)
	if binding == nil {
		return nil
	}
	transport := b.deps.Transports[binding.Profile]
	if transport == nil {
		log(fmt.Sprintf("[%s] profile %s 未连接，%s 未发送", rex.ShortID(ev.BlockID), binding.Profile, ev.State))
		return nil
	}
	if ev.State == "done" {
		if verdict := b.turns.Finished(ev.BlockID, monitorOn(ctx, dbst)); !verdict.Send {
			log(fmt.Sprintf("[%s] %s", rex.ShortID(ev.BlockID), verdict.Reason))
			return nil
		}
	}
	channels, home := b.channelsOf(ctx, *binding)
	if len(channels) == 0 {
		return nil
	}
	target, errText := PickChannel(channels, "", home)
	if errText != "" {
		target = channels[len(channels)-1]
		log(fmt.Sprintf("[%s] %s；%s 发到最新绑定的渠道 %s", rex.ShortID(ev.BlockID), errText, ev.State, chatLabel(ctx, transport, target.ChatID)))
	}
	workspace := labelOr(binding.Label, filepath.Base(binding.Path))
	tr.mark("binding")
	if ev.State != "done" {
		raw := b.terminal.Screen(ctx, ev.BlockID, ev.SessionID)
		tr.mark("capture")
		pending, _ := dbst.PendingBinds(ctx)
		codes := make([]string, len(pending))
		for i, p := range pending {
			codes[i] = p.Code
		}
		tail := TruncateTail(CleanCapture(RedactCodes(raw, codes)), TailLimits{TailLines: int(cfg.TailLines), MaxLines: int(cfg.MaxLines), MaxChars: int(cfg.MaxChars)})
		msg := ev.Msg
		if msg != "" {
			msg = RedactCodes(msg, codes)
		}
		spec := StatusCard(StatusCardInput{
			State: ev.State, Kind: ev.Kind, App: ev.App, Msg: msg, Workspace: workspace,
			BlockLabel: b.tabName(ctx, ev.BlockID, ev.SessionID), BlockID: rex.ShortID(ev.BlockID),
			Tail: tail.Lines, Omitted: tail.Omitted, HostLabel: cfg.HostLabel, Time: FormatTime(ev.UpdatedAt, ""),
		})
		tr.mark("card")
		logLine := fmt.Sprintf("已发送 %s → %s（%s，%s）", ev.State, target.ChatID, rex.ShortID(ev.BlockID), ev.Reason)
		if postErr := transport.PostCard(ctx, target.ChatID, spec, ""); postErr != nil {
			specJSON, err := json.Marshal(spec)
			if err != nil {
				return err
			}
			id, err := dbst.OutboxAdd(ctx, db.OutboxItem{
				Profile: binding.Profile, ChatID: target.ChatID, Spec: specJSON, Log: logLine,
				BlockID: &ev.BlockID, UpdatedAt: &ev.UpdatedAt, BoundAt: &target.BoundAt,
			}, b.now())
			if err != nil || id == 0 {
				return err
			}
			b.armOutbox()
			log(fmt.Sprintf("[%s] %s 卡片未发出，已排队补发：%v", rex.ShortID(ev.BlockID), ev.State, postErr))
			return nil
		}
		tr.mark("post")
		log(logLine)
		err := dbst.MarkNotified(ctx, ev.BlockID, ev.UpdatedAt)
		tr.mark("mark-notified")
		return err
	}
	spec := NoticeCard(NoticeCardInput{
		Provenance: Provenance{Workspace: workspace, BlockLabel: b.tabName(ctx, ev.BlockID, ev.SessionID), BlockID: rex.ShortID(ev.BlockID), HostLabel: cfg.HostLabel, Time: FormatTime(ev.UpdatedAt, "")},
		Emoji:      "✅", Text: "Done",
	})
	tr.mark("card")
	if err := transport.PostCard(ctx, target.ChatID, spec, ""); err != nil {
		return err
	}
	tr.mark("post")
	log(fmt.Sprintf("已发送 done → %s（%s，%s）", target.ChatID, rex.ShortID(ev.BlockID), ev.Reason))
	err := dbst.MarkNotified(ctx, ev.BlockID, ev.UpdatedAt)
	tr.mark("mark-notified")
	return err
}

func monitorOn(ctx context.Context, store *Store) bool {
	on, _ := store.MonitorGet(ctx)
	return on
}

// ArmOutbox tries what Feishu could not take a round from now; only while something waits.
func (b *Bridge) armOutbox() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.outboxTimer != nil {
		return
	}
	b.outboxTimer = b.timers.Set(func() { b.flushOutbox() }, OutboxRetryMS*time.Millisecond)
}

func (b *Bridge) flushOutbox() {
	b.mu.Lock()
	b.outboxTimer = nil
	b.mu.Unlock()
	ctx := context.Background()
	dbst, log := b.deps.DB, b.deps.Log
	now := b.now()
	dropped, _ := dbst.OutboxDropExpired(ctx, now)
	if dropped > 0 {
		log(fmt.Sprintf("已放弃补发：超过 %d 分钟的卡片 %d 张", db.OutboxLifetimeMS/60_000, dropped))
	}
	due, _ := dbst.OutboxDue(ctx, now)
	for _, item := range due {
		eligible, err := dbst.OutboxCanRetry(ctx, item)
		if err != nil {
			log(fmt.Sprintf("补发前检查绑定失败：%v", err))
			continue
		}
		if !eligible {
			_ = dbst.OutboxRemove(ctx, item)
			continue
		}
		transport := b.deps.Transports[item.Profile]
		var spec lark.CardSpec
		err = json.Unmarshal(item.Spec, &spec)
		if err == nil && transport == nil {
			err = fmt.Errorf("profile %s 未连接", item.Profile)
		}
		if err == nil {
			err = transport.PostCard(ctx, item.ChatID, spec, "")
		}
		if err != nil {
			_ = dbst.OutboxFailed(ctx, item, b.now()+OutboxRetryMS)
			log(fmt.Sprintf("补发未成功（第 %d 次）：%v", item.Attempts+1, err))
			continue
		}
		_ = dbst.OutboxRemove(ctx, item)
		if item.BlockID != nil && item.UpdatedAt != nil {
			_ = dbst.MarkNotified(ctx, *item.BlockID, *item.UpdatedAt)
		}
		log(item.Log + "（补发）")
	}
	if pending, _ := dbst.OutboxPending(ctx); pending > 0 {
		b.armOutbox()
	}
}

// SendTarget is where a send goes: the sender's tab (with an optional channel), or the chat a stream
// binding serves — never both.
type SendTarget struct {
	PendingID string
	BlockID   string
	To        string
	ChatID    string
	Profile   string
}

type SendFiles struct {
	Sent   []string `json:"sent"`
	Failed []string `json:"failed"`
}

// SendResponse: the bridge always reports `files` on success; the CLI reads it optionally so older bridges
// stay compatible.
type SendResponse struct {
	OK      bool       `json:"ok"`
	ChatID  string     `json:"chatId,omitempty"`
	Channel string     `json:"channel,omitempty"`
	Files   *SendFiles `json:"files,omitempty"`
	Reason  string     `json:"reason,omitempty"`
}

func refuse(reason string) SendResponse { return SendResponse{Reason: reason} }

// SendFromAgent is `rex-lark reply|notify [--file]`: the text goes out as the usual card (top-level when
// files follow, so they stay adjacent), then each file as an image / file message. Files that cannot be
// sent are reported per file; the call fails only when nothing went out.
func (b *Bridge) SendFromAgent(ctx context.Context, target SendTarget, text, kind string, files []string) SendResponse {
	dbst, cfg := b.deps.DB, b.deps.Config
	var binding *db.Binding
	var err error
	if target.BlockID != "" {
		binding, err = dbst.BindingByBlock(ctx, target.BlockID)
	} else {
		profile := target.Profile
		if profile == "" {
			profile = profiles.DefaultProfile
		}
		binding, err = dbst.BindingByChat(ctx, profile, target.ChatID)
		if err == nil && binding == nil {
			return refuse(fmt.Sprintf("profile %s 下没有 chat %s 的绑定", profile, target.ChatID))
		}
	}
	if err != nil {
		return refuse(err.Error())
	}
	if binding == nil {
		return refuse("当前终端没有绑定飞书群，先运行 rex-lark bind 并在群里 bind <id>")
	}
	if target.ChatID != "" && !binding.IsStream() {
		return refuse(fmt.Sprintf("chat %s 是终端绑定，不是 stream 绑定；在终端里直接 rex-lark reply 就行（多渠道加 --to）。", binding.ChatID))
	}
	transport := b.deps.Transports[binding.Profile]
	if transport == nil {
		return refuse(fmt.Sprintf("绑定的 profile %s 未连接（bridge 启动时该身份失败或未配置）", binding.Profile))
	}
	blockID := rex.ShortID(binding.ChatID)
	var channels []Channel
	home := ""
	if binding.IsStream() {
		channels = []Channel{{ChatID: binding.ChatID, Label: labelOr(binding.Label, binding.ChatID), Home: true}}
		home = binding.ChatID
	} else {
		blockID = *binding.BlockID
		channels, home = b.channelsOf(ctx, *binding)
	}
	to := target.To
	if kind == "reply" && to == "" {
		to = b.latestInboundChannel(binding.Profile, channels)
	}
	picked, pickErr := pickChannel(channels, to, home, func(channels []Channel) string {
		if len(channels) < 2 {
			return DescribeChannels(channels)
		}
		named, _ := rex.MapLimit(channels, rex.REXConcurrency, func(c Channel, _ int) (Channel, error) {
			c.Label = chatLabel(ctx, transport, c.ChatID)
			return c, nil
		})
		return DescribeChannels(named)
	})
	if pickErr != "" {
		return refuse(pickErr)
	}
	if len(channels) > 1 {
		picked.Label = chatLabel(ctx, transport, picked.ChatID)
	}
	trimmed := JSTrim(text)
	if trimmed == "" && len(files) == 0 {
		return refuse("文本为空（或用 --file <路径>）")
	}
	result := SendFiles{Sent: []string{}, Failed: []string{}}
	type validFile struct {
		path string
		meta lark.UploadMeta
	}
	var valid []validFile
	limited := files
	if len(limited) > MaxAgentFiles {
		limited = limited[:MaxAgentFiles]
	}
	for _, f := range limited {
		meta, err := lark.ClassifyUpload(f, -1)
		if err != nil {
			result.Failed = append(result.Failed, fmt.Sprintf("%s：%v", f, err))
			continue
		}
		valid = append(valid, validFile{f, meta})
	}
	if len(files) > MaxAgentFiles {
		result.Failed = append(result.Failed, fmt.Sprintf("一次最多 %d 个文件，多出的 %d 个未发", MaxAgentFiles, len(files)-MaxAgentFiles))
	}
	chatID := picked.ChatID
	if trimmed != "" {
		var replyTo string
		if kind == "reply" && len(valid) == 0 {
			key := profileKey(binding.Profile, chatID)
			if binding.IsStream() {
				var ok bool
				replyTo, ok = b.claimStreamReply(key, target.PendingID)
				if !ok {
					return refuse("原消息已回复、已过期或不属于该群")
				}
			} else if mark, ok := b.mark(key); ok && b.now()-mark.at < ReplyTargetTTLMS {
				replyTo = mark.messageID
			}
		}
		blockLabel := "stream"
		if !binding.IsStream() {
			blockLabel = b.tabName(ctx, blockID, *binding.SessionID)
		}
		spec := AgentMessageCard(AgentMessageInput{
			Kind: kind, Text: trimmed, Workspace: labelOr(binding.Label, filepath.Base(binding.Path)),
			BlockLabel: blockLabel, BlockID: rex.ShortID(blockID), HostLabel: cfg.HostLabel, Time: FormatTime(time.Now().UTC().Format(time.RFC3339Nano), ""),
		})
		if err := transport.PostCard(ctx, chatID, spec, replyTo); err != nil {
			return refuse(err.Error())
		}
		if !binding.IsStream() {
			b.turns.AgentPosted(blockID)
		}
		suffix := ""
		if replyTo != "" {
			suffix = " 回复 " + replyTo
		}
		b.deps.Log(fmt.Sprintf("agent %s → %s/%s%s（%s）", kind, binding.Profile, picked.Label, suffix, rex.ShortID(blockID)))
		if replyTo != "" {
			_ = transport.RemoveReact(ctx, chatID, replyTo, DeliveredReaction)
			if !binding.IsStream() {
				b.clearMark(profileKey(binding.Profile, chatID))
			}
		}
	}
	if len(valid) > 0 {
		poster, canPost := transport.(FilePoster)
		if !canPost {
			for _, f := range valid {
				result.Failed = append(result.Failed, f.path+"：当前 transport 不支持发文件")
			}
		} else {
			for _, f := range valid {
				meta := f.meta
				if sent, err := poster.PostFile(ctx, chatID, f.path, &meta); err != nil {
					result.Failed = append(result.Failed, fmt.Sprintf("%s：%v", f.path, err))
				} else {
					result.Sent = append(result.Sent, sent.Name)
				}
			}
			if !binding.IsStream() {
				b.turns.AgentPosted(blockID)
			}
			b.deps.Log(fmt.Sprintf("agent files → %s：成功 %d，失败 %d（%s）", chatID, len(result.Sent), len(result.Failed), rex.ShortID(blockID)))
		}
	}
	if trimmed == "" && len(result.Sent) == 0 {
		reason := strings.Join(result.Failed, "；")
		if reason == "" {
			reason = "没有可发的内容"
		}
		return refuse(reason)
	}
	return SendResponse{OK: true, ChatID: chatID, Channel: picked.Label, Files: &result}
}

func lastRune(s string) string {
	r, _ := utf8.DecodeLastRuneInString(s)
	return string(r)
}

func profileKey(profile, chatID string) string { return profile + ":" + chatID }

func (b *Bridge) mark(key string) (inboundMark, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, ok := b.lastInbound[key]
	return m, ok
}

func (b *Bridge) setMark(key string, m inboundMark) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lastInbound[key] = m
}

func (b *Bridge) clearMark(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.lastInbound, key)
}

func (b *Bridge) onInbound(ctx context.Context, profile string, msg *lark.InboundMessage) {
	log := b.deps.Log
	transport := b.deps.Transports[profile]
	if transport == nil {
		return
	}
	err := b.routeInbound(ctx, profile, msg, transport)
	if err != nil {
		log(fmt.Sprintf("处理入站消息失败: %v", err))
	}
}

func (b *Bridge) routeInbound(ctx context.Context, profile string, msg *lark.InboundMessage, transport Transport) error {
	dbst, log := b.deps.DB, b.deps.Log
	var tr *trace
	if timing {
		tr = newTrace("inbound")
		defer func() { tr.end(map[string]any{"profile": profile, "has_resources": len(msg.Resources) > 0}) }()
		ctx = withTrace(ctx, tr)
	}
	if msg.AuthorIsMe {
		return nil
	}
	b.mu.Lock()
	addressedTo := ""
	for _, m := range msg.Mentions {
		if id := strOf(m, "openId"); id != "" {
			if p, ok := b.bots[id]; ok && p != profile {
				addressedTo = p
			}
		}
	}
	b.mu.Unlock()
	if addressedTo != "" {
		log(fmt.Sprintf("来自 %s 的消息 @ 的是 %s，不是 %s：已忽略", msg.ChatID, addressedTo, profile))
		return nil
	}
	if cmd := ParseCommand(msg.Text); cmd != nil {
		bound, _ := dbst.BindingByChat(ctx, profile, msg.ChatID)
		if cmd.Name == "bind" || cmd.Name == "help" || bound != nil {
			return b.runCommand(ctx, profile, cmd.Name, cmd.Arg, msg, transport)
		}
		return transport.PostText(ctx, msg.ChatID, "本群未绑定：这里只接受 bind <id>（先在该终端运行 rex-lark bind）。", msg.ReplyTo)
	}
	binding, _ := dbst.BindingByChat(ctx, profile, msg.ChatID)
	if binding == nil {
		who := msg.AuthorName
		if who == "" {
			who = "unknown"
		}
		log(fmt.Sprintf("来自未绑定的会话 %s（profile %s，%s）：%s —— 已忽略，在该终端 rex-lark bind --profile %s 后发 bind <id>",
			msg.ChatID, profile, who, firstN(NormalizeInboundText(msg.Text), 60), profile))
		return nil
	}
	if binding.IsStream() {
		return b.onStreamInbound(ctx, profile, *binding, msg, transport)
	}
	refs := downloadableRefs(msg.Resources)
	text := NormalizeInboundText(msg.Text)
	if text == "" && len(refs) == 0 {
		return nil
	}
	b.setMark(profileKey(profile, msg.ChatID), inboundMark{messageID: msg.MessageID, at: b.now()})
	tr.mark("lookup")
	files := b.fetchFiles(ctx, profile, msg, refs)
	tr.mark("fetch")
	body := text
	if body == "" {
		if len(files) > 0 {
			body = fmt.Sprintf("发了 %d 个附件", len(files))
		} else {
			body = "发了附件，但没能下载"
		}
	}
	if len(files) > 0 {
		paths := make([]string, len(files))
		for i, f := range files {
			paths[i] = f.Path
		}
		body = fmt.Sprintf("%s（附件 %d 个：%s，用 read 查看）", body, len(files), strings.Join(paths, " "))
	}
	siblings, _ := dbst.ListBindingsByBlock(ctx, *binding.BlockID)
	channel := ""
	if len(siblings) > 1 {
		channel = chatLabel(ctx, transport, msg.ChatID)
	}
	tr.mark("siblings")
	result, err := b.InjectText(ctx, *binding.BlockID, *binding.SessionID, b.renderInbound(msg.AuthorName, body, channel))
	tr.mark("inject")
	if err != nil {
		return err
	}
	if result.OK {
		err = transport.React(ctx, msg.ChatID, msg.MessageID, DeliveredReaction)
		tr.mark("react")
		return err
	}
	if err := transport.PostText(ctx, msg.ChatID, "注入失败："+result.Reason, msg.ReplyTo); err != nil {
		return err
	}
	if result.Gone {
		for _, bind := range siblings {
			if err := b.releaseBinding(ctx, bind); err != nil {
				return err
			}
		}
	}
	return nil
}

func strOf(v any, key string) string {
	if o, ok := v.(*lark.Obj); ok {
		if s, ok := o.Get(key).(string); ok {
			return s
		}
	}
	return ""
}

func firstN(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (b *Bridge) onStreamInbound(ctx context.Context, profile string, binding db.Binding, msg *lark.InboundMessage, transport Transport) error {
	refs := downloadableRefs(msg.Resources)
	text := JSTrim(rex.StripControlChars(StripLeadingMention(msg.Text)))
	if text == "" && len(refs) == 0 {
		return nil
	}
	b.trackStreamReply(profileKey(profile, msg.ChatID), msg.MessageID)
	files := b.fetchFiles(ctx, profile, msg, refs)
	resources := make([]StreamResource, len(refs))
	for i, ref := range refs {
		idx := -1
		for j, f := range files {
			if f.FileKey == ref.FileKey {
				idx = j
				break
			}
		}
		if idx == -1 {
			resources[i] = StreamResource{Type: ref.Type, FileKey: ref.FileKey, FileName: ref.FileName, Error: "下载失败"}
			continue
		}
		f := files[idx]
		files = append(files[:idx], files[idx+1:]...)
		resources[i] = StreamResource{Type: f.Kind, FileKey: f.FileKey, FileName: f.FileName, Path: f.Path}
	}
	live := b.streams.Push(profile, msg.ChatID, InboundFrame{MessageID: msg.MessageID, ReplyTo: msg.ReplyTo, Text: text, AuthorName: msg.AuthorName, Resources: resources, At: b.now()})
	state := "缓存"
	if live {
		state = "已推送"
	}
	b.deps.Log(fmt.Sprintf("入站 → %s/%s（stream，%s）", profile, labelOr(binding.Label, msg.ChatID), state))
	if live {
		return transport.React(ctx, msg.ChatID, msg.MessageID, DeliveredReaction)
	}
	return nil
}

// downloadableRefs are the message's images and files as the fetcher takes them.
func downloadableRefs(resources []lark.Resource) []lark.ResourceRef {
	out := make([]lark.ResourceRef, len(resources))
	for i, r := range resources {
		out[i] = lark.ResourceRef{Type: r.Type, FileKey: r.FileKey, FileName: r.FileName}
	}
	return out
}

func (b *Bridge) fetchFiles(ctx context.Context, profile string, msg *lark.InboundMessage, refs []lark.ResourceRef) []lark.FetchedResource {
	if len(refs) == 0 {
		return nil
	}
	fetcher, ok := b.deps.Transports[profile].(ResourceFetcher)
	if !ok {
		return nil
	}
	files := fetcher.FetchResources(ctx, msg.MessageID, refs)
	if len(files) > 0 && b.deps.Inbox != nil {
		b.deps.Inbox.Trigger()
	}
	return files
}

// renderInbound makes one line: the prefix says who/where it came from, the template tells the agent how to answer.
func (b *Bridge) renderInbound(authorName, text, channel string) string {
	p := b.deps.Config.InboundPrefix
	var parts []string
	if authorName != "" {
		parts = append(parts, authorName)
	}
	if channel != "" {
		parts = append(parts, channel)
	}
	prefix := p
	if len(parts) > 0 && p != "" {
		// `【…】` opens with its first character and closes with its last: the names go in before the close.
		head, tail := p[:len(p)-len(lastRune(p))], lastRune(p)
		prefix = head + "·" + strings.Join(parts, "·") + tail
	}
	hint := ""
	if channel != "" {
		hint = "（本终端绑了多个渠道：不带 --to 的 reply 回到最近一条消息的渠道，notify 发主渠道；--to <chat_id> 指定）"
	}
	out := strings.Replace(b.deps.Config.InboundTemplate, "{prefix}", prefix+hint, 1)
	return strings.Replace(out, "{text}", text, 1)
}

func (b *Bridge) runCommand(ctx context.Context, profile, name, arg string, msg *lark.InboundMessage, transport Transport) error {
	dbst, cli := b.deps.DB, b.deps.CLI
	reply := func(text string) error { return transport.PostText(ctx, msg.ChatID, text, msg.ReplyTo) }
	switch name {
	case "help":
		return reply(usage)
	case "bind":
		code := NormalizeCode(arg)
		b.purgePending(ctx)
		var pending *db.PendingBind
		if code != "" {
			pending, _ = dbst.PendingBindGet(ctx, code)
		}
		if pending == nil {
			return reply(fmt.Sprintf("bind id「%s」无效或已过期（10 分钟）。请在目标终端里重新运行 rex-lark bind。", EscapeLarkMarkdown(firstN(arg, 32))))
		}
		if pending.Profile != profile {
			return reply(fmt.Sprintf("这个 bind id 属于 profile %s，请对那个机器人发送 bind %s。", pending.Profile, code))
		}
		if pending.Mode == "inject" {
			info, err := cli.InspectBlock(ctx, *pending.BlockID, *pending.SessionID)
			if err != nil || info == nil {
				_, _ = dbst.PendingBindRemove(ctx, code) // before anything is rebound: a chat keeps the binding it had
				return reply("发起 bind 的终端已经退出，请换一个终端重新运行 rex-lark bind。")
			}
		}
		bound, err := dbst.Bind(ctx, db.BindInput{Profile: profile, ChatID: msg.ChatID, Pending: pending, Now: b.now})
		if err != nil {
			return err
		}
		if !bound.OK {
			return reply(EscapeLarkMarkdown(bound.Reason))
		}
		if pending.Mode == "stream" {
			b.streams.Forget(profile, msg.ChatID)
			return reply(fmt.Sprintf("✅ 已绑定 %s → 本群（stream）。\n接收：rex-lark listen --chat %s%s；回复：rex-lark reply \"…\" --chat %s%s。",
				EscapeLarkMarkdown(labelOr(pending.Label, "stream")), msg.ChatID, ProfileArg(profile, profiles.DefaultProfile), msg.ChatID, ProfileArg(profile, profiles.DefaultProfile)))
		}
		homeNote := ""
		if bound.Home {
			homeNote = "，并设为该终端的主渠道"
		}
		return reply(fmt.Sprintf("✅ 已绑定 %s（终端 %s）→ 本群%s。\n这个终端的 blocked 会发在这里，从飞书发起的轮次结束也会发 ✅ Done；在这里直接说话即可注入到它（不用 @）。离开前在任意终端里 rex-lark monitor on，本机所有终端本地轮次的 Done 也会发。",
			EscapeLarkMarkdown(labelOr(pending.Label, "")), rex.ShortID(*pending.BlockID), homeNote))
	case "unbind":
		prev, _ := dbst.BindingByChat(ctx, profile, msg.ChatID)
		if prev == nil {
			return reply(fmt.Sprintf("本群没有 profile %s 的绑定。", profile))
		}
		if err := b.releaseAny(ctx, *prev); err != nil {
			return err
		}
		if prev.IsStream() {
			return reply(fmt.Sprintf("已解除 stream 绑定 %s 在 profile %s 的绑定，监听者会收到 end。", EscapeLarkMarkdown(labelOr(prev.Label, "")), profile))
		}
		return reply(fmt.Sprintf("已解除 %s（终端 %s）在 profile %s 的绑定。", EscapeLarkMarkdown(labelOr(prev.Label, prev.Path)), rex.ShortID(*prev.BlockID), profile))
	case "status":
		return reply(ChatStatus(ctx, dbst, profile, msg.ChatID, b.now()))
	case "home":
		bind, _ := dbst.BindingByChat(ctx, profile, msg.ChatID)
		if bind == nil {
			return reply("本群没有绑定，先 bind <id>。")
		}
		if bind.IsStream() {
			return reply("stream 绑定只有一个渠道，不需要主渠道。")
		}
		if err := dbst.HomeSet(ctx, profile, *bind.BlockID, msg.ChatID); err != nil {
			return err
		}
		siblings, _ := dbst.ListBindingsByBlock(ctx, *bind.BlockID)
		note := ""
		if len(siblings) > 1 {
			note = fmt.Sprintf("，发其他渠道用 --to <chat_id>（共 %d 个，rex-lark status 查看）", len(siblings))
		}
		return reply(fmt.Sprintf("已把本群设为 %s（终端 %s）的主渠道：rex-lark reply / notify 不带 --to 时发到这里%s。", EscapeLarkMarkdown(labelOr(bind.Label, bind.Path)), rex.ShortID(*bind.BlockID), note))
	case "monitor":
		binding, err := dbst.BindingByChat(ctx, profile, msg.ChatID)
		if err != nil {
			return err
		}
		if binding == nil || binding.IsStream() {
			return reply("stream 绑定不连终端，没法在这里开关 monitor（去绑定了终端的群发，或在本机跑 rex-lark monitor on/off）。")
		}
		on := strings.ToLower(JSTrim(arg))
		if on != "off" && on != "on" {
			return reply("用法：monitor on | off")
		}
		if on == "off" {
			if _, err := b.SetMonitor(ctx, false); err != nil {
				return err
			}
			return reply("monitor off（本机全局）：只有从飞书发起的轮次结束才发 ✅ Done。")
		}
		if err := reply("monitor on（本机全局）：所有终端本地发起的轮次结束也会发 ✅ Done。"); err != nil {
			return err
		}
		r, err := b.SetMonitor(ctx, true)
		if err != nil {
			return err
		}
		if r != nil && (len(r.Delivered) > 0 || len(r.Skipped) > 0) {
			skipped := ""
			if len(r.Skipped) > 0 {
				skipped = fmt.Sprintf("，跳过 %d 个（详情见本机日志）", len(r.Skipped))
				b.deps.Log("monitor 广播跳过：" + strings.Join(r.Skipped, "；"))
			}
			return reply(fmt.Sprintf("已通知 %d 个终端%s。", len(r.Delivered), skipped))
		}
	}
	return nil
}

// ProfileArg is how a command names a profile other than the default one.
func ProfileArg(profile, defaultProfile string) string {
	if profile == defaultProfile {
		return ""
	}
	return " --profile " + profile
}

func (b *Bridge) purgePending(ctx context.Context) {
	_ = b.deps.DB.PendingBindsPurgeExpired(ctx, b.now())
}

func (b *Bridge) releaseBinding(ctx context.Context, binding db.Binding) error {
	dbst := b.deps.DB
	blockID := *binding.BlockID
	if _, err := dbst.RemoveBinding(ctx, binding.Profile, binding.ChatID); err != nil {
		return err
	}
	b.clearMark(profileKey(binding.Profile, binding.ChatID))
	if home, _ := dbst.HomeGet(ctx, binding.Profile, blockID); home == binding.ChatID {
		if err := dbst.HomeClear(ctx, binding.Profile, blockID); err != nil {
			return err
		}
	}
	if left, _ := dbst.ListBindingsByBlock(ctx, blockID); len(left) == 0 {
		b.queue.Drop(blockID)
		b.turns.Drop(blockID)
	}
	return nil
}

func (b *Bridge) releaseAny(ctx context.Context, binding db.Binding) error {
	if !binding.IsStream() {
		return b.releaseBinding(ctx, binding)
	}
	key := profileKey(binding.Profile, binding.ChatID)
	b.mu.Lock()
	delete(b.pendingReplies, key)
	delete(b.lastInbound, key)
	b.mu.Unlock()
	b.streams.End(binding.Profile, binding.ChatID, "unbind")
	_, err := b.deps.DB.RemoveBinding(ctx, binding.Profile, binding.ChatID)
	return err
}

// ReleaseChat is `POST /v1/unbind`: the chat's `unbind` without the chat reply.
func (b *Bridge) ReleaseChat(ctx context.Context, profile, chatID string) SendResponse {
	binding, _ := b.deps.DB.BindingByChat(ctx, profile, chatID)
	if binding == nil {
		return refuse(fmt.Sprintf("profile %s 下没有 chat %s 的绑定", profile, chatID))
	}
	if err := b.releaseAny(ctx, *binding); err != nil {
		return refuse(err.Error())
	}
	return SendResponse{OK: true, ChatID: chatID}
}

// A listener's stream of frames, as `rex-lark listen` reads it: newline-delimited JSON.
type Listener struct {
	reader  *io.PipeReader
	writer  *io.PipeWriter
	bridge  *Bridge
	profile string
	sinks   []listenerSink
	// frames hands a frame to the writer without waiting for the reader, as a stream the CLI reads does.
	frames chan []byte
	done   chan struct{}
	once   sync.Once
}

// listenerQueue: a reader this far behind is not reading.
const listenerQueue = 256

var errListenerGone = errors.New("listener is not reading")

type listenerSink struct {
	chatID string
	sink   *Sink
}

func (l *Listener) Read(p []byte) (int, error) { return l.reader.Read(p) }

// write hands the queued frames to the reader one by one, and ends the stream once the listener is finished
// and nothing is left.
func (l *Listener) write() {
	for {
		data, ok := l.next()
		if !ok {
			l.writer.Close()
			return
		}
		if _, err := l.writer.Write(data); err != nil {
			return
		}
	}
}

// next: the next frame; none once the listener is finished and the queue has run dry, so the last frame
// is never dropped behind the finish.
func (l *Listener) next() ([]byte, bool) {
	select {
	case data := <-l.frames:
		return data, true
	case <-l.done:
		select {
		case data := <-l.frames:
			return data, true
		default:
			return nil, false
		}
	}
}

// finish: no more frames will come; the writer ends the stream once what is queued has gone out.
func (l *Listener) finish() {
	l.once.Do(func() { close(l.done) })
}

// Close is the listener going away: its slots are released, and what arrives later is buffered instead.
func (l *Listener) Close() error {
	for _, s := range l.sinks {
		l.bridge.streams.Detach(l.profile, s.chatID, s.sink)
	}
	l.finish()
	return l.reader.Close()
}

// AttachListener is `rex-lark listen`: every chat must be a stream binding of this profile with its
// listener slot free; then one stream carries all their frames, hello and backlog first. The slots are
// taken before the stream is returned, so two listeners cannot both win. A write that fails means the
// connection is gone: the sink panics so the registry drops the slot and buffers instead. Once every chat
// on the connection has ended, the stream closes.
func (b *Bridge) AttachListener(ctx context.Context, profile string, chats []string) (status int, message string, listener *Listener) {
	dbst := b.deps.DB
	bindings := make([]*db.Binding, len(chats))
	for i, chatID := range chats {
		bindings[i], _ = dbst.BindingByChat(ctx, profile, chatID)
	}
	for i, binding := range bindings {
		if binding == nil {
			return 404, fmt.Sprintf("profile %s 下没有 chat %s 的绑定", profile, chats[i]), nil
		}
	}
	for i, binding := range bindings {
		if !binding.IsStream() {
			return 400, fmt.Sprintf("chat %s 是终端绑定，不是 stream 绑定", chats[i]), nil
		}
	}
	for _, chatID := range chats {
		if b.streams.Stats(profile, chatID).Listening {
			return 409, fmt.Sprintf("chat %s 已有监听者", chatID), nil
		}
	}
	pr, pw := io.Pipe()
	l := &Listener{reader: pr, writer: pw, bridge: b, profile: profile, frames: make(chan []byte, listenerQueue), done: make(chan struct{})}
	go l.write()
	ended := map[string]bool{}
	var mu sync.Mutex
	for _, chatID := range chats {
		chatID := chatID
		sink := NewSink(func(f InboundFrame) {
			mu.Lock()
			defer mu.Unlock()
			select {
			case l.frames <- append(mustJSON(f), '\n'):
			default:
				panic(errListenerGone) // the registry drops the slot and buffers instead
			}
			if f.Type == "end" {
				ended[chatID] = true
				if len(ended) == len(chats) {
					l.finish()
				}
			}
		})
		l.sinks = append(l.sinks, listenerSink{chatID, sink})
		buffered, ok := b.streams.Attach(profile, chatID, sink)
		if !ok {
			continue
		}
		sink.send(InboundFrame{Type: "hello", ChatID: chatID, Profile: profile, Buffered: len(buffered)})
		transport := b.deps.Transports[profile]
		for _, m := range buffered {
			sink.send(m)
			if transport != nil {
				go func(messageID string) {
					_ = transport.React(context.Background(), chatID, messageID, DeliveredReaction)
				}(m.MessageID)
			}
		}
	}
	return 200, "", l
}

func mustJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte("null")
	}
	return data
}

// ChatLabels are the names of the bound chats the bridge has learned, by `profile:chatId`.
func (b *Bridge) ChatLabels() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]string, len(b.chatNames))
	for k, v := range b.chatNames {
		out[k] = v
	}
	return out
}

// WarmChatLabels asks for the name of every bound chat in the background, so that the next `status` prints
// names instead of ids without each CLI process fetching a token and asking Feishu itself. A chat whose
// name Feishu does not give stays out, and the CLI asks for it itself.
func (b *Bridge) WarmChatLabels(ctx context.Context) {
	bound, _ := b.deps.DB.ListBindings(ctx)
	live := map[string]bool{}
	for _, bind := range bound {
		live[bind.Profile+":"+bind.ChatID] = true
	}
	b.mu.Lock()
	for key := range b.chatNames {
		if !live[key] {
			delete(b.chatNames, key)
		}
	}
	b.mu.Unlock()
	for _, bind := range bound {
		transport, ok := b.deps.Transports[bind.Profile].(Namer)
		if !ok {
			continue
		}
		key := bind.Profile + ":" + bind.ChatID
		chatID := bind.ChatID
		go func() {
			label := transport.ChatLabel(ctx, chatID)
			b.mu.Lock()
			defer b.mu.Unlock()
			if label == chatID {
				delete(b.chatNames, key)
			} else {
				b.chatNames[key] = label
			}
		}()
	}
}

func (b *Bridge) StreamStatuses() []StreamStatus {
	ctx := context.Background()
	all, _ := b.deps.DB.ListBindings(ctx)
	var out []StreamStatus
	for _, bind := range all {
		if !bind.IsStream() {
			continue
		}
		stats := b.streams.Stats(bind.Profile, bind.ChatID)
		out = append(out, StreamStatus{Profile: bind.Profile, ChatID: bind.ChatID, Label: bind.Label, Listening: stats.Listening, Buffered: stats.Buffered, Dropped: stats.Dropped})
	}
	return out
}

type MonitorBroadcast struct {
	Delivered []string `json:"delivered"`
	Skipped   []string `json:"skipped"`
}

// SetMonitor flips the machine-wide switch, from the chat or the socket; `on` also tells every bound
// terminal when configured. The result is nil when nothing was broadcast.
func (b *Bridge) SetMonitor(ctx context.Context, on bool) (*MonitorBroadcast, error) {
	if err := b.deps.DB.MonitorSet(ctx, on); err != nil {
		return nil, err
	}
	if on && b.deps.Config.MonitorBroadcast {
		r, err := b.BroadcastMonitor(ctx)
		if err != nil {
			return nil, err
		}
		return &r, nil
	}
	return nil, nil
}

// BroadcastMonitor is `monitor on`: tell every bound terminal the user left. The injected line makes each
// idle agent run a short turn, so that turn's Done card is suppressed; a terminal that is already working
// gets the line queued and keeps its own Done. Coming back is silent: the user simply talks to the agents.
func (b *Bridge) BroadcastMonitor(ctx context.Context) (MonitorBroadcast, error) {
	text := b.deps.Config.MonitorAwayText
	tabs := b.boundTabs(ctx)
	type outcome struct {
		ok     bool
		reason string
	}
	outcomes := make([]outcome, len(tabs))
	_, err := rex.MapLimit(tabs, rex.REXConcurrency, func(bind db.Binding, i int) (struct{}, error) {
		blockID, sessionID := *bind.BlockID, *bind.SessionID
		info, err := b.deps.CLI.InspectBlock(ctx, blockID, sessionID)
		if err != nil || info == nil {
			outcomes[i] = outcome{reason: "已关闭"}
			return struct{}{}, nil
		}
		status, err := b.deps.CLI.ProgramStatus(ctx, blockID, sessionID)
		if err != nil {
			status = &rex.ProgramStatus{}
		}
		if root := rex.RootRecord(status.Records); root == nil || root.State != "working" {
			b.turns.Acknowledged(blockID)
		}
		r, err := b.InjectText(ctx, blockID, sessionID, text)
		if err != nil {
			r = rex.InjectResult{Reason: err.Error()}
		}
		if !r.OK {
			b.turns.NotAcknowledged(blockID)
		}
		outcomes[i] = outcome{ok: r.OK, reason: r.Reason}
		return struct{}{}, nil
	})
	if err != nil {
		return MonitorBroadcast{}, err
	}
	out := MonitorBroadcast{Delivered: []string{}, Skipped: []string{}}
	for i, o := range outcomes {
		name := fmt.Sprintf("%s（%s）", labelOr(tabs[i].Label, tabs[i].Path), rex.ShortID(*tabs[i].BlockID))
		if o.ok {
			out.Delivered = append(out.Delivered, name)
		} else {
			out.Skipped = append(out.Skipped, name+"："+o.reason)
		}
	}
	return out, nil
}

func (b *Bridge) tabName(ctx context.Context, blockID, sessionID string) string {
	b.mu.Lock()
	if hit, ok := b.tabNames[blockID]; ok && b.now()-hit.at < TabLabelTTLMS {
		b.mu.Unlock()
		return hit.label
	}
	b.mu.Unlock()
	label := b.terminal.Label(ctx, blockID, sessionID)
	if label != "" {
		b.mu.Lock()
		b.tabNames[blockID] = tabNameEntry{label: label, at: b.now()}
		b.mu.Unlock()
	}
	return label
}

// InjectText puts one line into the tab.
func (b *Bridge) InjectText(ctx context.Context, blockID, sessionID, text string) (rex.InjectResult, error) {
	return b.terminal.Inject(ctx, blockID, sessionID, text)
}

// Stop ends the bridge's background work; the listeners get their end frames while the socket still serves them.
func (b *Bridge) Stop() {
	b.mu.Lock()
	b.watchdogHalt = true
	if b.watchdog != nil {
		b.timers.Clear(b.watchdog)
	}
	b.watchdog = nil
	if b.outboxTimer != nil {
		b.timers.Clear(b.outboxTimer)
	}
	b.outboxTimer = nil
	b.mu.Unlock()
	if b.deps.Inbox != nil {
		b.deps.Inbox.Stop()
	}
	b.streams.EndAll("bridge 停止")
	b.queue.Dispose()
}

func (b *Bridge) trackStreamReply(key, id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := inboundMark{messageID: id, at: b.now()}
	pending := b.pendingReplies[key]
	for _, prev := range pending {
		if prev.messageID == id {
			return
		}
	}
	b.lastInbound[key] = m
	if len(pending) >= StreamBufferMax {
		pending = pending[1:]
	}
	b.pendingReplies[key] = append(pending, m)
}

func (b *Bridge) claimStreamReply(key, expected string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	id := expected
	if id == "" {
		id = b.lastInbound[key].messageID
	}
	pending := b.pendingReplies[key]
	for i, m := range pending {
		if m.messageID != id || b.now()-m.at >= ReplyTargetTTLMS {
			continue
		}
		b.pendingReplies[key] = append(pending[:i], pending[i+1:]...)
		if b.lastInbound[key].messageID == id {
			delete(b.lastInbound, key)
		}
		return id, true
	}
	return "", expected == ""
}
