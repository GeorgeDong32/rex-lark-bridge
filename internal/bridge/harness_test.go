package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// The fixtures every bridge-level test shares: a tab, a chat, a second tab, a workspace.

const (
	testCWD     = "/tmp/rlb-bridge-test/repo"
	testSession = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d"
	testBlock   = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2"
	testBlock2  = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2e"
	testChat    = "oc_test"
	clock0      = int64(1_800_000_000_000)
)

type postedCard struct {
	chatID  string
	spec    lark.CardSpec
	replyTo string
}

type postedFile struct {
	chatID, path string
}

type posted struct {
	cards     []postedCard
	texts     []string
	reactions []string
	unreacts  []string
	files     []postedFile
}

type fetchedCall struct {
	messageID string
	keys      []string
}

// harness: everything the fakes recorded, safe to read while the bridge is still working.
type harness struct {
	mu           sync.Mutex
	byProfile    map[string]*posted
	sent         []string
	keys         []string
	fetched      []fetchedCall
	injected     []string
	logs         []string
	labelLookups []string
	chatLabels   map[string]string
	botIDs       map[string]string
	health       map[string]lark.TransportHealth
	stops        []string
	// fetchResources replaces the recording fetch: the files a message's resources turn into.
	fetchResources func(messageID string, refs []lark.ResourceRef) []lark.FetchedResource
	// postCardErr makes the n-th card (1-based, per profile) fail; a refused card is not recorded.
	postCardErr func(profile string, n int) error
	// wrapPostCard runs each card post inside the test's own code.
	wrapPostCard func(post func() error) error
	handlers     map[string]func(context.Context, *lark.InboundMessage) error
	cardCounts   map[string]int
}

func newHarness() *harness {
	return &harness{byProfile: map[string]*posted{}, chatLabels: map[string]string{"oc_group": "Group", "oc_dm": "私聊"}, botIDs: map[string]string{}, handlers: map[string]func(context.Context, *lark.InboundMessage) error{}, cardCounts: map[string]int{}}
}

func (h *harness) of(profile string) *posted {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lockedOf(profile)
}

// Snapshots of what a profile's transport was asked to post, safe to read while more is coming.
func (h *harness) cardsOf(profile string) []postedCard {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]postedCard(nil), h.lockedOf(profile).cards...)
}

func (h *harness) textsOf(profile string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lockedOf(profile).texts...)
}

func (h *harness) reactionsOf(profile string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lockedOf(profile).reactions...)
}

func (h *harness) unreactsOf(profile string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.lockedOf(profile).unreacts...)
}

func (h *harness) filesOf(profile string) []postedFile {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]postedFile(nil), h.lockedOf(profile).files...)
}

// lockedOf is `of` for a caller that already holds the lock.
func (h *harness) lockedOf(profile string) *posted {
	if h.byProfile[profile] == nil {
		h.byProfile[profile] = &posted{}
	}
	return h.byProfile[profile]
}

func (h *harness) log(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.logs = append(h.logs, msg)
}

func (h *harness) logLines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.logs...)
}

func (h *harness) sentLines() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.sent...)
}

func (h *harness) keysPressed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.keys...)
}

func (h *harness) injectedBlocks() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.injected...)
}

func (h *harness) fetches() []fetchedCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]fetchedCall(nil), h.fetched...)
}

func (h *harness) stopsOf() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.stops...)
}

func (h *harness) setChatLabel(chatID, name string) {
	h.mu.Lock()
	h.chatLabels[chatID] = name
	h.mu.Unlock()
}

func (h *harness) lookups() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.labelLookups...)
}

// emit delivers a message to the profile's transport, as the platform would.
func (h *harness) emit(profile string, msg *lark.InboundMessage) error {
	h.mu.Lock()
	handler := h.handlers[profile]
	h.mu.Unlock()
	if handler == nil {
		return errors.New("no handler for " + profile)
	}
	return handler(context.Background(), msg)
}

func (h *harness) cardTitles() []string {
	var out []string
	for _, c := range h.cardsOf(profiles.DefaultProfile) {
		out = append(out, c.spec.Title)
	}
	return out
}

func (h *harness) lastCard() postedCard {
	cards := h.cardsOf(profiles.DefaultProfile)
	return cards[len(cards)-1]
}

// fakeTransport records what would have gone to the chat platform.
type fakeTransport struct {
	h       *harness
	profile string
}

func (f *fakeTransport) Start(context.Context) error { return nil }
func (f *fakeTransport) Stop() {
	f.h.mu.Lock()
	f.h.stops = append(f.h.stops, f.profile)
	f.h.mu.Unlock()
}

func (f *fakeTransport) ChatLabel(_ context.Context, chatID string) string {
	f.h.mu.Lock()
	f.h.labelLookups = append(f.h.labelLookups, chatID)
	label, ok := f.h.chatLabels[chatID]
	f.h.mu.Unlock()
	if !ok {
		return chatID
	}
	return label
}

func (f *fakeTransport) BotName(context.Context) (string, error) { return "FakeBot", nil }

func (f *fakeTransport) BotOpenID(context.Context) (string, error) {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	return f.h.botIDs[f.profile], nil
}

func (f *fakeTransport) healthOf() lark.TransportHealth {
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	if f.h.health == nil {
		return lark.TransportHealth{}
	}
	return f.h.health[f.profile]
}

func (f *fakeTransport) PostCard(_ context.Context, chatID string, spec lark.CardSpec, replyTo string) error {
	f.h.mu.Lock()
	f.h.cardCounts[f.profile]++
	n := f.h.cardCounts[f.profile]
	errFn, wrap := f.h.postCardErr, f.h.wrapPostCard
	f.h.mu.Unlock()
	post := func() error {
		if errFn != nil {
			if err := errFn(f.profile, n); err != nil {
				return err
			}
		}
		f.h.mu.Lock()
		f.h.lockedOf(f.profile).cards = append(f.h.lockedOf(f.profile).cards, postedCard{chatID, spec, replyTo})
		f.h.mu.Unlock()
		return nil
	}
	if wrap != nil {
		return wrap(post)
	}
	return post()
}

func (f *fakeTransport) PostText(_ context.Context, chatID, text, replyTo string) error {
	suffix := ""
	if replyTo != "" {
		suffix = " ↩" + replyTo
	}
	f.h.mu.Lock()
	f.h.lockedOf(f.profile).texts = append(f.h.lockedOf(f.profile).texts, chatID+suffix+" "+text)
	f.h.mu.Unlock()
	return nil
}

func (f *fakeTransport) React(_ context.Context, chatID, messageID, emoji string) error {
	f.h.mu.Lock()
	f.h.lockedOf(f.profile).reactions = append(f.h.lockedOf(f.profile).reactions, chatID+" "+messageID+" "+emoji)
	f.h.mu.Unlock()
	return nil
}

func (f *fakeTransport) RemoveReact(_ context.Context, chatID, messageID, emoji string) error {
	f.h.mu.Lock()
	f.h.lockedOf(f.profile).unreacts = append(f.h.lockedOf(f.profile).unreacts, chatID+" "+messageID+" "+emoji)
	f.h.mu.Unlock()
	return nil
}

func (f *fakeTransport) PostFile(_ context.Context, chatID, path string, _ *lark.UploadMeta) (lark.UploadMeta, error) {
	f.h.mu.Lock()
	f.h.lockedOf(f.profile).files = append(f.h.lockedOf(f.profile).files, postedFile{chatID, path})
	f.h.mu.Unlock()
	kind := "file"
	if strings.HasSuffix(path, ".png") {
		kind = "image"
	}
	return lark.UploadMeta{Kind: kind, Name: filepath.Base(path)}, nil
}

func (f *fakeTransport) OnMessage(handler func(context.Context, *lark.InboundMessage) error) {
	f.h.mu.Lock()
	f.h.handlers[f.profile] = handler
	f.h.mu.Unlock()
}

func (f *fakeTransport) FetchResources(_ context.Context, messageID string, refs []lark.ResourceRef) []lark.FetchedResource {
	keys := make([]string, len(refs))
	for i, r := range refs {
		keys[i] = r.FileKey
	}
	f.h.mu.Lock()
	f.h.fetched = append(f.h.fetched, fetchedCall{messageID, keys})
	custom := f.h.fetchResources
	f.h.mu.Unlock()
	if custom != nil {
		return custom(messageID, refs)
	}
	out := make([]lark.FetchedResource, len(refs))
	for i, r := range refs {
		out[i] = lark.FetchedResource{Path: fmt.Sprintf("/tmp/inbox/%s-%d.png", messageID, i+1), Kind: r.Type, FileKey: r.FileKey, FileName: r.FileName}
	}
	return out
}

// Only a transport given a health report is one the watchdog listens to.
type reportingTransport struct{ *fakeTransport }

func (r *reportingTransport) Health() lark.TransportHealth { return r.fakeTransport.healthOf() }

// fakeRex answers each call with canned data, with hooks for what a test needs to vary.
type fakeRex struct {
	mu           sync.Mutex
	inspect      func(blockID string) *rex.InspectResult
	inspectErr   func(blockID string) error
	statusErr    func(blockID string) error
	processErr   func(blockID string) error
	status       func(blockID string) *rex.ProgramStatus
	process      func(blockID string) *rex.ProcessInfo
	capture      func(blockID string) (string, error)
	send         func(blockID, text string)
	sendKey      func(blockID, key string)
	statusCalls  map[string]int
	captureCalls map[string]int
	inflight     atomic.Int64
	peak         atomic.Int64
}

func newFakeRex() *fakeRex {
	return &fakeRex{
		inspect: func(string) *rex.InspectResult {
			return &rex.InspectResult{SessionID: testSession, Block: rex.BlockInfo{BlockID: testBlock, Label: "shell", Flavor: "com.superlogical.terminal", WindowID: "w"}}
		},
		status: func(string) *rex.ProgramStatus {
			return &rex.ProgramStatus{Records: []rex.StatusRecord{{State: "blocked", Kind: "permission", UpdatedAt: "2026-11-25T10:00:00.000000+08:00", Owner: &struct {
				PID  int    `json:"pid"`
				Name string `json:"name"`
			}{PID: 4242, Name: "node"}}}}
		},
		process: func(string) *rex.ProcessInfo {
			return &rex.ProcessInfo{Foreground: &rex.ProcInfo{PID: 4242, Name: "node", Argv0: "pi", Cwd: testCWD}}
		},
		capture:     func(string) (string, error) { return "screen line\n╭────╮\n> approve?", nil },
		statusCalls: map[string]int{}, captureCalls: map[string]int{},
	}
}

func (f *fakeRex) enter() func() {
	n := f.inflight.Add(1)
	for {
		peak := f.peak.Load()
		if n <= peak || f.peak.CompareAndSwap(peak, n) {
			break
		}
	}
	return func() { f.inflight.Add(-1) }
}

func (f *fakeRex) InspectBlock(_ context.Context, blockID, _ string) (*rex.InspectResult, error) {
	if f.inspectErr != nil {
		if err := f.inspectErr(blockID); err != nil {
			return nil, err
		}
	}
	return f.inspect(blockID), nil
}

func (f *fakeRex) ProgramStatus(_ context.Context, blockID, _ string) (*rex.ProgramStatus, error) {
	f.mu.Lock()
	f.statusCalls[blockID]++
	f.mu.Unlock()
	if f.statusErr != nil {
		if err := f.statusErr(blockID); err != nil {
			return nil, err
		}
	}
	return f.status(blockID), nil
}

func (f *fakeRex) BlockProcess(_ context.Context, blockID, _ string) (*rex.ProcessInfo, error) {
	if f.processErr != nil {
		if err := f.processErr(blockID); err != nil {
			return nil, err
		}
	}
	return f.process(blockID), nil
}

func (f *fakeRex) Capture(_ context.Context, blockID, _ string) (string, error) {
	f.mu.Lock()
	f.captureCalls[blockID]++
	f.mu.Unlock()
	return f.capture(blockID)
}

func (f *fakeRex) Send(_ context.Context, blockID, _, text string) error {
	f.mu.Lock()
	fn := f.send
	f.mu.Unlock()
	if fn != nil {
		fn(blockID, text)
	}
	return nil
}

func (f *fakeRex) SendKey(_ context.Context, blockID, _, key string) error {
	f.mu.Lock()
	fn := f.sendKey
	f.mu.Unlock()
	if fn != nil {
		fn(blockID, key)
	}
	return nil
}

func (f *fakeRex) ListSessions(context.Context) (rex.SessionList, error) {
	return rex.SessionList{Sessions: []rex.SessionInfo{{SessionID: testSession, Label: "pi-cc-core"}}}, nil
}

func (f *fakeRex) ListBlocks(context.Context, string) (rex.BlockList, error) {
	return rex.BlockList{}, nil
}

func (f *fakeRex) Events(context.Context, *error) func(yield func(string) bool) {
	return func(yield func(string) bool) {}
}

func (f *fakeRex) statusesOf(blockID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statusCalls[blockID]
}

// Timers the test fires by hand, on a clock it sets; `queue` is what is still armed.
type handTimer struct {
	id int
	fn func()
	at int64
}

type handTimers struct {
	mu    sync.Mutex
	clock *int64
	next  int
	queue []*handTimer
}

func newHandTimers(clock *int64) *handTimers { return &handTimers{clock: clock} }

func (t *handTimers) Set(fn func(), d time.Duration) any {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.next++
	t.queue = append(t.queue, &handTimer{t.next, fn, *t.clock + d.Milliseconds()})
	return t.next
}

func (t *handTimers) Clear(handle any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, tm := range t.queue {
		if tm.id == handle.(int) {
			t.queue = append(t.queue[:i], t.queue[i+1:]...)
			return
		}
	}
}

// fire runs the timer at index `i`, optionally `lateBy` milliseconds late: as when the machine slept
// through it. The clock moves to when it was due.
func (t *handTimers) fire(i int, lateBy int64) {
	t.mu.Lock()
	tm := t.queue[i]
	t.queue = append(t.queue[:i], t.queue[i+1:]...)
	*t.clock = tm.at + lateBy
	fn := tm.fn
	t.mu.Unlock()
	fn()
}

// fireID runs the timer with this handle, however late the clock already is.
func (t *handTimers) fireID(handle any) {
	t.mu.Lock()
	for i, tm := range t.queue {
		if tm.id == handle.(int) {
			t.queue = append(t.queue[:i], t.queue[i+1:]...)
			if tm.at > *t.clock {
				*t.clock = tm.at
			}
			fn := tm.fn
			t.mu.Unlock()
			fn()
			return
		}
	}
	t.mu.Unlock()
}

// tick lets `ms` pass: every timer due within it runs, in order, and the clock ends `ms` later.
func (t *handTimers) tick(ms int64) {
	target := *t.clock + ms
	for {
		t.mu.Lock()
		sort.SliceStable(t.queue, func(i, j int) bool { return t.queue[i].at < t.queue[j].at })
		if len(t.queue) == 0 || t.queue[0].at > target {
			*t.clock = target
			t.mu.Unlock()
			return
		}
		tm := t.queue[0]
		t.queue = t.queue[1:]
		*t.clock = tm.at
		fn := tm.fn
		t.mu.Unlock()
		fn()
	}
}

func (t *handTimers) armed() []int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []int64
	for _, tm := range t.queue {
		out = append(out, tm.at)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// nowValue is the clock as the timers see it, safe to read while another goroutine fires one.
func (t *handTimers) nowValue() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return *t.clock
}

// fireAt runs the timer due at `at`, optionally late; a missing timer is not an error: it was cleared.
func (t *handTimers) fireAt(at int64, lateBy int64) {
	t.mu.Lock()
	index := -1
	for i, tm := range t.queue {
		if tm.at == at {
			index = i
			break
		}
	}
	t.mu.Unlock()
	if index >= 0 {
		t.fire(index, lateBy)
	}
}

func (t *handTimers) timers() Timers { return Timers{Set: t.Set, Clear: t.Clear} }

// setup arranges a bridge on a fresh in-memory store, with a binding in place unless asked otherwise.
type fixture struct {
	t      *testing.T
	h      *harness
	bridge *Bridge
	store  *Store
	cli    *fakeRex
	term   *rex.Terminal
	timers *handTimers
	now    int64
	cfg    config.Config
	fatal  []string
}

type setupOptions struct {
	configOver   func(*config.Config)
	unbound      bool
	monitored    bool
	profiles     []string
	reportHealth []string
	inbox        *inboxRecorder
}

// inboxRecorder stands in for the inbox's sweeper: the bridge only tells it and stops it.
type inboxRecorder struct{ calls []string }

func (r *inboxRecorder) Trigger() { r.calls = append(r.calls, "trigger") }
func (r *inboxRecorder) Stop()    { r.calls = append(r.calls, "stop") }

func inboxOf(r *inboxRecorder) InboxTrigger {
	if r == nil {
		return nil
	}
	return r
}

func setup(t *testing.T, o setupOptions) *fixture {
	t.Helper()
	if o.profiles == nil {
		o.profiles = []string{profiles.DefaultProfile}
	}
	if o.configOver == nil {
		o.configOver = func(*config.Config) {}
	}
	h := newHarness()
	cli := newFakeRex()
	cli.send = func(blockID, text string) {
		h.mu.Lock()
		h.injected = append(h.injected, blockID)
		h.sent = append(h.sent, text)
		h.mu.Unlock()
	}
	cli.sendKey = func(_, key string) {
		h.mu.Lock()
		h.keys = append(h.keys, key)
		h.mu.Unlock()
	}
	store, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	if !o.unbound {
		seed(t, ctx, store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: testChat, BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rlb-bridge-test")})
	}
	if o.monitored {
		if err := store.MonitorSet(ctx, true); err != nil {
			t.Fatal(err)
		}
	}
	f := &fixture{t: t, h: h, store: store, cli: cli, now: clock0}
	cfg := config.Defaults()
	cfg.HostLabel, cfg.DebounceMS, cfg.BlockedHoldMS, cfg.SubmitDelayMS, cfg.SubmitVerifyMS = "rlb-test-host", 30, 40, 5, 60
	o.configOver(&cfg)
	f.cfg = cfg
	f.timers = newHandTimers(&f.now)
	transports := map[string]Transport{}
	for _, p := range o.profiles {
		ft := &fakeTransport{h: h, profile: p}
		if slicesContains(o.reportHealth, p) {
			transports[p] = &reportingTransport{ft}
		} else {
			transports[p] = ft
		}
	}
	bridge := New(Deps{DB: store, Config: cfg, CLI: cli, Transports: transports, Log: h.log, Now: func() int64 { return f.now }, Timers: f.timers.timers(), Inbox: inboxOf(o.inbox),
		OnFatal: func(reason string) { f.fatal = append(f.fatal, reason) }})
	if err := bridge.BindInbound(ctx); err != nil {
		t.Fatal(err)
	}
	f.bridge = bridge
	t.Cleanup(bridge.Stop)
	f.term = rex.NewTerminal(cli, rex.TerminalOptions{SubmitDelayMS: cfg.SubmitDelayMS, SubmitVerifyMS: cfg.SubmitVerifyMS, Log: func(string) {}})
	return f
}

func slicesContains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func strPtr(s string) *string { return &s }

// seed puts a binding in place without the rules `Bind` enforces: a fixture, for arranging a state the
// rules would refuse.
func seed(t *testing.T, ctx context.Context, store *Store, b db.BindInput) {
	t.Helper()
	mode := "inject"
	if b.Mode == "stream" {
		mode = "stream"
	}
	_, err := store.ExecContext(ctx, `INSERT INTO bindings (profile, chat_id, mode, block_id, session_id, path, label, bound_at) VALUES (?, ?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(bound_at)+1, ?) FROM bindings))
		ON CONFLICT(profile, chat_id) DO UPDATE SET mode = excluded.mode, block_id = excluded.block_id, session_id = excluded.session_id,
		  path = excluded.path, label = excluded.label, bound_at = excluded.bound_at`,
		b.Profile, b.ChatID, mode, b.BlockID, b.SessionID, b.Path, b.Label, clock0-60*60_000)
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) handle(state, at string, reason ...string) {
	f.t.Helper()
	why := "report"
	if len(reason) > 0 {
		why = reason[0]
	}
	err := f.bridge.Handle(context.Background(), rex.Event{Type: "status", SessionID: testSession, BlockID: testBlock, Reason: why,
		Record: rex.StatusRecord{State: state, UpdatedAt: at, Kind: "permission", App: "probe", Msg: "m-" + state}})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) emit(text string, over func(*lark.InboundMessage)) {
	f.t.Helper()
	msg := &lark.InboundMessage{ChatID: testChat, MessageID: "om_user_1", ReplyTo: "om_user_1", Text: text}
	if over != nil {
		over(msg)
	}
	if err := f.h.emit(profiles.DefaultProfile, msg); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) tick(ms int64) { f.timers.tick(ms) }

func textsInclude(texts []string, part string) bool {
	for _, t := range texts {
		if strings.Contains(t, part) {
			return true
		}
	}
	return false
}

func writeTemp(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func specText(spec lark.CardSpec) string { return SpecToText(spec) }

func hasLog(logs []string, part string) bool {
	for _, l := range logs {
		if strings.Contains(l, part) {
			return true
		}
	}
	return false
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func event(action, detail string) string { return action + " " + detail }
