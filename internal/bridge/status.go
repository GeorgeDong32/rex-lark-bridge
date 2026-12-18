package bridge

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// `rex-lark status` and `status` in a chat: what is bound, to which terminal, and what is running there.

type StreamStatus struct {
	Profile   string  `json:"profile"`
	ChatID    string  `json:"chatId"`
	Label     *string `json:"label"`
	Listening bool    `json:"listening"`
	Buffered  int     `json:"buffered"`
	Dropped   int64   `json:"dropped"`
}

// TracedCLI wraps a CLI so `rex` calls under a traced context are recorded; without one it is `cli` itself.
func TracedCLI(cli RexCLI) RexCLI {
	if !timing {
		return cli
	}
	t := tracedCLI{cli}
	if sub, ok := cli.(rex.Submitter); ok {
		return tracedSubmitCLI{tracedCLI: t, sub: sub}
	}
	return t
}

// NewTrace starts a timing trace of a path a person waits on, when REX_LARK_TIMING=1; otherwise nil, which
// every trace method accepts. `End` prints it as one `TIMING` JSON line to stderr.
func NewTrace(path string) *Trace { return newTrace(path) }

// Trace is what NewTrace started; nil when timing is off.
type Trace = trace

// WithTrace carries the trace so `rex` calls made under the context are recorded.
func WithTrace(ctx context.Context, t *Trace) context.Context { return withTrace(ctx, t) }

// Mark closes the segment named `name` at this moment.
func Mark(t *Trace, name string) { t.mark(name) }

// End prints the trace with `extra` fields.
func End(t *Trace, extra map[string]any) { t.end(extra) }

func chatName(b db.Binding, names map[string]string) string {
	if name, ok := names[b.ChatID]; ok && name != "" {
		return name + "（" + b.ChatID + "）"
	}
	return b.ChatID
}

func labelOr(label *string, fallback string) string {
	if label != nil && *label != "" {
		return *label
	}
	return fallback
}

// BindingLine is one binding as `rex-lark status` lists it: the chat, its name and home mark, then the tab
// or the stream's listener.
func BindingLine(b db.Binding, names map[string]string, homes map[string]bool, stream *StreamStatus) string {
	if b.IsStream() {
		tail := "stream · 无监听者"
		if stream != nil {
			if stream.Listening {
				tail = "stream · 监听中"
			} else if stream.Buffered > 0 {
				tail = fmt.Sprintf("stream · 无监听者（缓存 %d）", stream.Buffered)
			}
		}
		return chatName(b, names) + " → " + labelOr(b.Label, "stream") + "：" + tail
	}
	home := ""
	if homes[b.ChatID] {
		home = " [主渠道]"
	}
	return chatName(b, names) + home + " → " + labelOr(b.Label, b.Path) + "（终端 " + rex.ShortID(*b.BlockID) + "）"
}

func monitorLine(on bool) string {
	if on {
		return "monitor：on（本机全局，本地轮次结束也发 ✅ Done）"
	}
	return "monitor：off（只有飞书发起的轮次结束才发 ✅ Done）"
}

// ChatStatus is `status` in a chat: this chat's binding under the profile the message arrived on, the
// monitor switch and how many binds are pending. The codes are not among this function's inputs, so chat
// output cannot carry one whatever branch is added later.
func ChatStatus(ctx context.Context, store *Store, profile, chatID string, nowMS int64) string {
	binding, _ := store.BindingByChat(ctx, profile, chatID)
	head := "本群绑定（" + profile + "）："
	lines := []string{head}
	homes := map[string]bool{}
	if binding != nil {
		if binding.Mode == "inject" {
			home, _ := store.HomeGet(ctx, profile, *binding.BlockID)
			homes[chatID] = home == chatID
		}
		lines[0] = head + "\n  " + BindingLine(*binding, map[string]string{}, homes, nil)
	} else {
		lines[0] = head + "无"
	}
	on, _ := store.MonitorGet(ctx)
	lines = append(lines, monitorLine(on))
	store.PendingBindsPurgeExpired(ctx, nowMS)
	pending, _ := store.PendingBinds(ctx)
	if len(pending) > 0 {
		lines = append(lines, fmt.Sprintf("待确认的 bind id：%d 个（码只在本机 rex-lark status 显示）", len(pending)))
	}
	return strings.Join(lines, "\n")
}

type LocalStatusExtra struct {
	RexBin      string
	Credentials bool
	// Profiles the bridge is configured with, for one summary line.
	Profiles  []string
	ChatNames map[string]string
	// Homes: chat ids that are some tab's home channel.
	Homes   map[string]bool
	Streams []StreamStatus
}

// LocalStatus is `rex-lark status`: every binding by profile, the live bind codes, the profiles, the rex
// binary and the credentials. Never posted to a chat.
func LocalStatus(ctx context.Context, store *Store, extra LocalStatusExtra, nowMS int64) string {
	bindings, _ := store.ListBindings(ctx)
	streamByChat := map[string]*StreamStatus{}
	for i := range extra.Streams {
		s := &extra.Streams[i]
		streamByChat[s.Profile+":"+s.ChatID] = s
	}
	head := "绑定（profile · 群 → 终端）："
	var lines []string
	for _, b := range bindings {
		lines = append(lines, "  "+b.Profile+" · "+BindingLine(b, extra.ChatNames, extra.Homes, streamByChat[b.Profile+":"+b.ChatID]))
	}
	if len(bindings) == 0 {
		head = "绑定：无"
	}
	out := []string{head}
	out = append(out, lines...)
	on, _ := store.MonitorGet(ctx)
	out = append(out, monitorLine(on))
	store.PendingBindsPurgeExpired(ctx, nowMS)
	pending, _ := store.PendingBinds(ctx)
	if len(pending) > 0 {
		out = append(out, "待确认的 bind id：")
		for _, p := range pending {
			minutes := int64(0)
			if d := p.ExpiresAt - nowMS; d > 0 { // rounded, as the Bun version printed it
				minutes = (d + 30_000) / 60_000
			}
			if p.Mode == "stream" {
				out = append(out, fmt.Sprintf("  %s → %s/%s（stream，%d 分钟后过期）", p.Code, p.Profile, labelOr(p.Label, "stream"), minutes))
			} else {
				out = append(out, fmt.Sprintf("  %s → %s/%s（终端 %s，%d 分钟后过期）", p.Code, p.Profile, labelOr(p.Label, p.Path), rex.ShortID(*p.BlockID), minutes))
			}
		}
	}
	if len(extra.Profiles) > 0 {
		out = append(out, "profile："+strings.Join(extra.Profiles, "、"))
	}
	if extra.RexBin != "" {
		out = append(out, "rex: "+extra.RexBin)
	}
	if extra.Credentials {
		out = append(out, "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置")
	} else {
		out = append(out, "凭据：缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）")
	}
	return strings.Join(out, "\n")
}

// LiveBinding is what is running in a bound terminal right now: the 7501 app (pi, devin, antigravity…),
// its state, or that the terminal is gone.
type LiveBinding struct {
	// live | gone | failed
	Kind  string
	Who   string
	App   string
	State string
	// The tab's title when it is not a plain shell.
	Label   *string
	Message string
}

func LiveBindings(ctx context.Context, cli RexCLI, bindings []db.Binding) []LiveBinding {
	out := make([]LiveBinding, len(bindings))
	var wg sync.WaitGroup
	for i, b := range bindings {
		wg.Add(1)
		go func(i int, b db.Binding) {
			defer wg.Done()
			blockID, sessionID := *b.BlockID, *b.SessionID
			who := fmt.Sprintf("%s · %s · 终端 %s", b.Profile, labelOr(b.Label, b.Path), rex.ShortID(blockID))
			out[i] = LiveBinding{Kind: "gone", Who: who}
			var (
				info       *rex.InspectResult
				status     *rex.ProgramStatus
				inspectErr error
				statusErr  error
				g          sync.WaitGroup
			)
			g.Add(2)
			go func() { defer g.Done(); info, inspectErr = cli.InspectBlock(ctx, blockID, sessionID) }()
			go func() { defer g.Done(); status, statusErr = cli.ProgramStatus(ctx, blockID, sessionID) }()
			g.Wait()
			if info == nil && inspectErr == nil {
				return
			}
			if inspectErr != nil {
				out[i] = LiveBinding{Kind: "failed", Who: who, Message: inspectErr.Error()}
				return
			}
			if statusErr != nil {
				out[i] = LiveBinding{Kind: "failed", Who: who, Message: statusErr.Error()}
				return
			}
			live := LiveBinding{Kind: "live", Who: who}
			root := rex.RootRecord(status.Records)
			if root != nil && root.App != "" {
				live.App = root.App
			} else {
				proc, err := cli.BlockProcess(ctx, blockID, sessionID)
				if err != nil {
					out[i] = LiveBinding{Kind: "failed", Who: who, Message: err.Error()}
					return
				}
				if proc.Foreground != nil && proc.Foreground.Name != "" {
					live.App = proc.Foreground.Name
				} else {
					live.App = "shell"
				}
			}
			if root != nil {
				live.State = root.State
			} else {
				live.State = "无状态"
			}
			if info.Block.Label != "" && info.Block.Label != "shell" {
				label := info.Block.Label
				live.Label = &label
			}
			out[i] = live
		}(i, b)
	}
	wg.Wait()
	return out
}

// LiveStateText is the state on its own: the third column of `rex-lark bindings ls`.
func LiveStateText(l LiveBinding) string {
	switch l.Kind {
	case "gone":
		return "终端已关闭"
	case "failed":
		return "查询失败 " + l.Message
	}
	out := l.App + " · " + l.State
	if l.Label != nil {
		out += " · " + *l.Label
	}
	return out
}

// FormatLiveBinding is `  {who}：{state}` as `rex-lark status` lists them.
func FormatLiveBinding(l LiveBinding) string { return "  " + l.Who + "：" + LiveStateText(l) }
