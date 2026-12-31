package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	assets "github.com/GeorgeDong32/rex-lark-bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
)

func waitExit(t *testing.T, c *child, within time.Duration) int {
	t.Helper()
	select {
	case code := <-c.exited:
		return code
	case <-time.After(within):
		t.Fatalf("listen did not exit within %s; stderr so far: %q", within, c.errr.snapshot())
		return -1
	}
}

func TestListenAgainstBridge(t *testing.T) {
	t.Run("Given a stream binding / When listen runs as a process / Then hello then frames on stdout; it survives a bridge restart; a second listener exits 3; unbind ends it with 0", func(t *testing.T) {
		label := "daemon"
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{{Profile: profiles.DefaultProfile, ChatID: streamCh, Mode: "stream", Label: &label}}})
		l := spawnListen(t, h.home, "--chat", streamCh)
		until(t, "hello", func() bool { return len(l.out.snapshot()) >= 1 }, 6*time.Second)
		if hello := frameJSON(t, l.out.snapshot()[0]); hello["type"] != "hello" || hello["chatId"] != streamCh || hello["buffered"] != float64(0) {
			t.Fatalf("%v", hello)
		}
		if err := h.rec.emit(inbound("第一行\n第二行", func(m *lark.InboundMessage) { m.ChatID = streamCh })); err != nil {
			t.Fatal(err)
		}
		until(t, "the message frame", func() bool { return len(l.out.snapshot()) >= 2 }, 6*time.Second)
		if msg := frameJSON(t, l.out.snapshot()[1]); msg["type"] != "message" || msg["text"] != "第一行\n第二行" {
			t.Fatalf("%v", msg)
		}
		until(t, "the delivered reaction", func() bool {
			h.rec.mu.Lock()
			defer h.rec.mu.Unlock()
			return len(h.rec.reactions) > 0 && strings.HasSuffix(h.rec.reactions[len(h.rec.reactions)-1], " OK")
		}, 3*time.Second)

		h.restartBridge(t)
		until(t, "the reconnect", func() bool { return l.errr.has("重连") || l.errr.count("listen：profile") >= 2 }, 8*time.Second)
		if !l.errr.has("流结束（bridge 停止）") { // the end frame reaches the listener before the socket goes
			t.Fatalf("%q", l.errr.snapshot())
		}
		if err := h.rec.emit(inbound("重启之后", func(m *lark.InboundMessage) { m.ChatID = streamCh })); err != nil {
			t.Fatal(err)
		}
		until(t, "the frame after the restart", func() bool { return len(l.out.snapshot()) >= 4 }, 8*time.Second)
		out := l.out.snapshot()
		if msg := frameJSON(t, out[len(out)-1]); msg["type"] != "message" || msg["text"] != "重启之后" {
			t.Fatalf("%v", msg)
		}

		second := spawnListen(t, h.home, "--chat", streamCh)
		if code := waitExit(t, second, 10*time.Second); code != 3 || !second.errr.has("已有监听者") {
			t.Fatalf("second listener: %d %q", code, second.errr.snapshot())
		}
		unknown := spawnListen(t, h.home, "--chat", "oc_nobody")
		if code := waitExit(t, unknown, 10*time.Second); code != 2 || !unknown.errr.has("没有 stream 绑定") {
			t.Fatalf("unknown chat: %d %q", code, unknown.errr.snapshot())
		}
		rm := cli(t, nil, "bindings", "rm", streamCh)
		if rm.code != 0 {
			t.Fatalf("%d %q %q", rm.code, rm.out, rm.err)
		}
		if code := waitExit(t, l, 10*time.Second); code != 0 || !l.errr.has("绑定已解除") {
			t.Fatalf("first listener: %d %q", code, l.errr.snapshot())
		}
	})
	t.Run("Given no --chat / When listen runs / Then it says what it needs and exits 2", func(t *testing.T) {
		startHarness(t, harnessOptions{})
		r := cli(t, nil, "listen")
		if r.code != 2 || !strings.Contains(r.errText(), "listen 需要 --chat <chat_id>（可重复）") {
			t.Fatalf("%d %q", r.code, r.err)
		}
	})
}

func ndjson(w http.ResponseWriter, frames ...string) {
	w.Header().Set("content-type", "application/x-ndjson")
	w.Header().Set("cache-control", "no-store")
	for _, f := range frames {
		fmt.Fprintln(w, f)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func TestListenEndSemantics(t *testing.T) {
	t.Run("Given an end that is not an unbind (the bridge stopping) / When listen reconnects / Then the exit code follows what the reconnect finds", func(t *testing.T) {
		var calls atomic.Int64
		serveInbound(t, func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) > 1 {
				http.Error(w, "profile rex 下没有 chat oc_x 的绑定\n", http.StatusNotFound)
				return
			}
			ndjson(w,
				`{"type":"hello","chatId":"oc_x","profile":"rex","buffered":0}`,
				`{"type":"end","chatId":"oc_x","profile":"rex","reason":"bridge 停止"}`)
		})
		l := spawnListen(t, config.Dir(), "--chat", "oc_x")
		if code := waitExit(t, l, 15*time.Second); code != 2 || !l.errr.has("流结束（bridge 停止），重连") || !l.errr.has("没有 stream 绑定") || calls.Load() != 2 {
			t.Fatalf("%d %q calls=%d", code, l.errr.snapshot(), calls.Load())
		}
	})
	t.Run("Given a stream that ends as soon as it opens / When listen retries / Then the wait grows; Ctrl-C during a wait ends it at once", func(t *testing.T) {
		if testing.Short() {
			t.Skip("the listener waits out the real 1 s and 2 s backoff steps")
		}
		var calls atomic.Int64
		serveInbound(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1) // a hello, then the socket goes: as when the bridge is killed under the listener
			ndjson(w, `{"type":"hello","chatId":"oc_x","profile":"rex","buffered":0}`)
		})
		l := spawnListen(t, config.Dir(), "--chat", "oc_x")
		until(t, "three tries", func() bool { return calls.Load() >= 3 }, 8*time.Second) // two short-lived streams, each followed by a wait of 1 s and 2 s
		signalled := time.Now()
		_ = l.cmd.Process.Signal(os.Interrupt) // the third wait (4 s) has just begun
		if code := waitExit(t, l, 5*time.Second); code != 0 {
			t.Fatalf("exit %d: %q", code, l.errr.snapshot())
		}
		if took := time.Since(signalled); took >= 2*time.Second {
			t.Fatalf("the signal took %s, not the moment: the 4 s wait had that left", took)
		}
		if !l.errr.has("1 s 后重连") || !l.errr.has("2 s 后重连") {
			t.Fatalf("%q", l.errr.snapshot())
		}
	})
	t.Run("Given a stream that lasted / When it ends / Then it is tried again at once and the wait starts over; one that ended quickly waits a doubling wait up to half a minute", func(t *testing.T) {
		cases := []struct{ backoff, lasted, pause, next int64 }{
			{1000, 10_001, 0, 1000},
			{30_000, 60_000, 0, 1000},
			{1000, 10_000, 1000, 2000},
			{8000, 5, 8000, 16_000},
			{30_000, 5, 30_000, 30_000},
		}
		for _, c := range cases {
			pause, next := ListenPause(c.backoff, c.lasted)
			if pause != c.pause || next != c.next {
				t.Fatalf("ListenPause(%d, %d) = %d, %d", c.backoff, c.lasted, pause, next)
			}
		}
	})
}

func TestWaitForFreshBridge(t *testing.T) {
	statusOf := func(startedAt string) *bridge.StatusResponse { return &bridge.StatusResponse{StartedAt: startedAt} }
	t.Run("Given the bridge launchd was just told to start / When it waits / Then it reports the bridge it just started: not the one being replaced, nor the moment with none; one that never comes back is given up on", func(t *testing.T) {
		askedAt := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC).UnixMilli()
		answers := []*bridge.StatusResponse{
			statusOf(time.UnixMilli(askedAt - 60_000).UTC().Format(time.RFC3339Nano)), // the old bridge, still answering
			nil, // neither
			nil,
			statusOf(time.UnixMilli(askedAt + 400).UTC().Format(time.RFC3339Nano)),
		}
		pauses := 0
		WaitForFreshBridge(func() (*bridge.StatusResponse, error) {
			s := answers[0]
			answers = answers[1:]
			return s, nil
		}, askedAt, 10, func() { pauses++ })
		if len(answers) != 0 || pauses != 3 { // asked until the new one answered, waiting between asks
			t.Fatalf("%d answers left, %d pauses", len(answers), pauses)
		}
		old := statusOf(time.UnixMilli(askedAt - 60_000).UTC().Format(time.RFC3339Nano))
		asks := 0
		WaitForFreshBridge(func() (*bridge.StatusResponse, error) { asks++; return old, nil }, askedAt, 5, func() {})
		if asks != 5 { // the caller then reports what is there
			t.Fatalf("%d asks", asks)
		}
		asks = 0
		WaitForFreshBridge(func() (*bridge.StatusResponse, error) { asks++; return nil, fmt.Errorf("refused") }, askedAt, 3, func() {})
		if asks != 3 {
			t.Fatalf("a refused ask is still an ask: %d", asks)
		}
	})
}

func TestBindingsAndBind(t *testing.T) {
	ctx := context.Background()
	t.Run("Given nothing bound / When bindings add takes --block as documented / Then it binds; one tab keeps one identity; a stream one shows up in status; bind --mode stream prints a code that exists", func(t *testing.T) {
		h := startHarness(t, harnessOptions{})
		add := cli(t, nil, "bindings", "add", "--block", cBlock2, "--session", cSession, "--chat", "oc_new")
		if add.code != 0 || !strings.Contains(add.outText(), "已绑定 rex/oc_new") {
			t.Fatalf("%d %q %q", add.code, add.out, add.err)
		}
		twoIdentities := cli(t, nil, "bindings", "add", "--block", cBlock2, "--session", cSession, "--chat", "oc_alt", "--profile", "alt")
		if twoIdentities.code != 1 || !strings.Contains(twoIdentities.errText(), "一个终端只能有一个身份") {
			t.Fatalf("%d %q", twoIdentities.code, twoIdentities.err)
		}
		if r := cli(t, nil, "bindings", "add", "--chat", "oc_new", "--mode", "stream", "--label", "s"); r.code != 1 {
			t.Fatalf("a terminal-bound chat took a stream binding: %d %q", r.code, r.out)
		}
		stream := cli(t, nil, "bindings", "add", "--chat", "oc_s2", "--mode", "stream", "--label", "s2")
		if stream.code != 0 || !strings.Contains(stream.outText(), "已绑定 rex/oc_s2 → stream「s2」：rex-lark listen --chat oc_s2") {
			t.Fatalf("%d %q %q", stream.code, stream.out, stream.err)
		}
		status := cli(t, nil, "status")
		if status.code != 0 || !strings.Contains(status.outText(), "oc_new → rlb-cli-cwd") || !strings.Contains(status.outText(), "oc_s2 → s2：stream · 无监听者") {
			t.Fatalf("%d %q %q", status.code, status.out, status.err)
		}
		bind := cli(t, nil, "bind", "--mode", "stream", "--label", "s3")
		code := regexp.MustCompile(`bind id: ([A-Z0-9]{6})`).FindStringSubmatch(bind.outText())
		if bind.code != 0 || len(code) != 2 || !strings.Contains(bind.outText(), "在飞书里对 bot-rex 发（群或私聊，不用 @）：bind "+code[1]) {
			t.Fatalf("%d %q %q", bind.code, bind.out, bind.err)
		}
		pending, err := h.store.PendingBindGet(ctx, code[1])
		if err != nil || pending == nil || pending.Mode != "stream" || *pending.Label != "s3" || pending.BlockID != nil {
			t.Fatalf("%+v %v", pending, err)
		}
		bad := cli(t, nil, "bindings", "add", "--block", "block:00000000-0000-0000-0000-000000000000", "--chat", "oc_x")
		if bad.code != 1 || !strings.Contains(bad.errText(), "找不到窗格") || strings.Contains(bad.errText(), "    at ") {
			t.Fatalf("%d %q", bad.code, bad.err)
		}
	})
	t.Run("Given a tab / When bind runs for it / Then it prints a one-time code for that tab, to be said to the bot the bridge reports", func(t *testing.T) {
		h := startHarness(t, harnessOptions{})
		bind := cli(t, nil, "bind", "--block", cBlock, "--session", cSession)
		code := regexp.MustCompile(`bind id: ([A-Z0-9]{6})`).FindStringSubmatch(bind.outText())
		want := []string{"bind id: " + code[1] + "   （profile rex，10 分钟内有效，一次性）", "目标终端: dd86d2 · /tmp/rlb-cli-cwd", "在飞书里对 bot-rex 发（群或私聊，不用 @）：bind " + code[1]}
		if bind.code != 0 || len(code) != 2 || strings.Join(bind.out, "|") != strings.Join(want, "|") {
			t.Fatalf("%d %q %q", bind.code, bind.out, bind.err)
		}
		pending, err := h.store.PendingBindGet(context.Background(), code[1])
		if err != nil || pending == nil || pending.Mode != "inject" || *pending.BlockID != cBlock || pending.Path != cCWD || *pending.Label != "rlb-cli-cwd" {
			t.Fatalf("%+v %v", pending, err)
		}
		home := cli(t, nil, "bind", "--block", cBlock, "--session", cSession, "--ttl", "5", "--home")
		if home.code != 0 || !strings.Contains(home.outText(), "（profile rex，兑换后设为主渠道，5 分钟内有效，一次性）") {
			t.Fatalf("%d %q %q", home.code, home.out, home.err)
		}
	})
	t.Run("Given what bind refuses / When asked / Then it says why, in one line", func(t *testing.T) {
		startHarness(t, harnessOptions{})
		refused := []struct {
			args []string
			want string
		}{
			{[]string{"bind", "--mode", "bogus"}, "--mode 只能是 inject（终端）或 stream（进程）"},
			{[]string{"bind", "--profile", "alt", "--block", cBlock, "--session", cSession}, "profile alt 未配置：rex-lark profile add alt --env-file <含 FEISHU_APP_ID / FEISHU_APP_SECRET 的 .env>"},
			{[]string{"bind", "--mode", "stream", "--label", "x", "--home"}, "stream 绑定只有一个渠道，没有主渠道：去掉 --home"},
			{[]string{"bind"}, "请在 Rex 终端里运行（会自动带 REX_BLOCK），或用 --block <id> 指定目标终端。"},
		}
		for _, r := range refused {
			if got := cli(t, nil, r.args...); got.code != 1 || strings.Join(got.err, "|") != r.want {
				t.Fatalf("%v: %d %q", r.args, got.code, got.err)
			}
		}
	})
	t.Run("Given a block without its session / When bind runs / Then the session is looked up among Rex's sessions; a block none owns is not found", func(t *testing.T) {
		startHarness(t, harnessOptions{})
		if r := cli(t, nil, "bindings", "add", "--block", cBlock2, "--chat", "oc_x"); r.code != 1 || strings.Join(r.err, "|") != "找不到窗格 "+cBlock2 {
			t.Fatalf("%d %q", r.code, r.err)
		}
	})
	t.Run("Given a tab no agent owns / When send runs / Then it refuses as a Feishu message would: never into a bare shell", func(t *testing.T) {
		startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat)}})
		r := cli(t, nil, "send", "--block", cBlock, "--session", cSession, "hello", "world")
		if r.code != 1 || strings.Join(r.err, "|") != "未注入：agent 已退出，未注入" {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if r := cli(t, nil, "send", "--block", cBlock); r.code != 1 || !strings.Contains(r.outText(), "rex-lark — Rex") {
			t.Fatalf("%d %q", r.code, r.out)
		}
	})
}

func TestStatusSelfAndNames(t *testing.T) {
	t.Run("Given what the bridge knows of itself / When status runs / Then it shows each Feishu connection, the Rex event stream and its memory", func(t *testing.T) {
		h := startHarness(t, harnessOptions{health: map[string]lark.TransportHealth{profiles.DefaultProfile: {Connected: true}}})
		first := cli(t, nil, "status")
		if !strings.Contains(first.outText(), "连接：rex ✓ · rex 事件流 ✗ · 内存 ") || !regexp.MustCompile(`内存 \d+ MiB`).MatchString(first.outText()) {
			t.Fatalf("%q %q", first.out, first.err)
		}
		h.rec.mu.Lock()
		h.rec.health[profiles.DefaultProfile] = lark.TransportHealth{Connected: false, Reconnects: 2, LastError: "boom"}
		h.rec.mu.Unlock()
		if second := cli(t, nil, "status"); !strings.Contains(second.outText(), "连接：rex ✗（重连 2）（boom） · rex 事件流 ✗ · 内存 ") {
			t.Fatalf("%q", second.out)
		}
	})
	t.Run("Given a chat whose name the bridge learns / When status runs / Then it shows the name as soon as the bridge has it; a chat Feishu does not name stays an id", func(t *testing.T) {
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab("oc_named", cBlock), tab("oc_unnamed", cBlock2)}})
		h.rec.mu.Lock()
		h.rec.chatLabels["oc_named"] = "Research"
		h.rec.mu.Unlock()
		cli(t, nil, "status") // asks the bridge to learn the names in the background
		var second result
		for deadline := time.Now().Add(2 * time.Second); ; {
			second = cli(t, nil, "status")
			if strings.Contains(second.outText(), "Research（oc_named） → tab") && strings.Contains(second.outText(), "oc_unnamed → tab") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q", second.out)
			}
			time.Sleep(5 * time.Millisecond)
		}
	})
	t.Run("Given no bridge / When status runs / Then it says so first, and still lists what is bound", func(t *testing.T) {
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat)}})
		h.stop()
		if r := cli(t, nil, "status"); r.code != 0 || r.out[0] != "bridge：未运行（rex-lark start 或 rex-lark launchd install）" {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		// Whether a plist is installed is the machine's business (this one may run the real bridge under launchd).
		if r := cli(t, nil, "launchd", "status"); r.code != 0 || !(strings.HasPrefix(r.out[1], "launchd：已安装（") || r.out[1] == "launchd：未安装") {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if r := cli(t, nil, "launchd", "bogus"); r.code != 1 {
			t.Fatalf("%d", r.code)
		}
	})
}

func TestSkillProfileAndLocalCommands(t *testing.T) {
	t.Run("Given a skills directory / When `skill install` runs / Then the bundled skill lands there; again it says so; something else in its place is left alone", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "skills")
		startHarness(t, harnessOptions{})
		target := filepath.Join(dir, "rex-lark", "SKILL.md")
		r := cli(t, nil, "skill", "install", "--dir", dir)
		content, err := os.ReadFile(target)
		if r.code != 0 || err != nil || string(content) != assets.SkillMD || !strings.Contains(r.outText(), "已安装："+filepath.Join(dir, "rex-lark")) {
			t.Fatalf("%d %q %q %v", r.code, r.out, r.err, err)
		}
		if again := cli(t, nil, "skill", "install", "--dir", dir); again.code != 0 || !strings.Contains(again.outText(), "已经装好：") {
			t.Fatalf("%d %q", again.code, again.out)
		}
		if err := os.WriteFile(target, []byte("someone else's skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if foreign := cli(t, nil, "skill", "install", "--dir", dir); foreign.code != 1 || !strings.Contains(foreign.errText(), "已存在且不是本包的 skill，先处理它") {
			t.Fatalf("%d %q", foreign.code, foreign.err)
		}
		if content, _ := os.ReadFile(target); string(content) != "someone else's skill\n" {
			t.Fatal("overwrote a foreign skill")
		}
		if r := cli(t, nil, "skill"); r.code != 1 || !strings.Contains(r.outText(), "rex-lark — Rex") {
			t.Fatalf("%d %q", r.code, r.out)
		}
	})
	t.Run("Given an .env with another identity / When `profile add` runs / Then it is stored under the config dir, listed, and removed on request", func(t *testing.T) {
		startHarness(t, harnessOptions{})
		if r := cli(t, nil, "profile", "ls"); r.code != 0 || strings.Join(r.out, "|") != "rex\t（环境变量 LARK_APP_ID / LARK_APP_SECRET）" {
			t.Fatalf("%d %q", r.code, r.out)
		}
		envFile := filepath.Join(t.TempDir(), "other.env")
		if err := os.WriteFile(envFile, []byte("FEISHU_APP_ID=cli_notarealappid00\nFEISHU_APP_SECRET=secret-value\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		add := cli(t, nil, "profile", "add", "alt", "--env-file", envFile)
		if add.code != 0 || !strings.Contains(add.outText(), "已保存 profile alt（appId cli_notarealappid00）到 "+profiles.Path()+"（600）") {
			t.Fatalf("%d %q %q", add.code, add.out, add.err)
		}
		info, err := os.Stat(profiles.Path())
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("profiles file mode %v %v", info, err)
		}
		if known, _ := profiles.IsKnown("alt", config.Dir()); !known {
			t.Fatal("alt is not a known profile after add")
		}
		if r := cli(t, nil, "profiles"); r.code != 0 || !strings.Contains(r.outText(), "alt\t"+profiles.Path()) {
			t.Fatalf("%d %q", r.code, r.out)
		}
		custom := filepath.Join(t.TempDir(), "custom.env")
		if err := os.WriteFile(custom, []byte("MY_ID=cli_alsoreallyafake0\nMY_SECRET=s\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if r := cli(t, nil, "profile", "add", "alt2", "--env-file", custom, "--id-key", "MY_ID", "--secret-key", "MY_SECRET"); r.code != 0 {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if r := cli(t, nil, "profile", "add", "alt3", "--env-file", custom); r.code != 1 || !strings.Contains(r.errText(), "里没有 FEISHU_APP_ID / FEISHU_APP_SECRET") {
			t.Fatalf("%d %q", r.code, r.err)
		}
		if r := cli(t, nil, "profile", "add", "rex", "--env-file", envFile); r.code != 1 {
			t.Fatalf("the default profile is not something to add: %d", r.code)
		}
		if r := cli(t, nil, "profile", "add", "alt4"); r.code != 1 || !strings.Contains(r.errText(), "profile add 需要 --env-file") {
			t.Fatalf("%d %q", r.code, r.err)
		}
		if r := cli(t, nil, "profile", "rm", "alt"); r.code != 0 || strings.Join(r.out, "|") != "已删除 profile alt" {
			t.Fatalf("%d %q", r.code, r.out)
		}
		if r := cli(t, nil, "profile", "remove", "alt"); r.code != 0 || strings.Join(r.out, "|") != "没有 profile alt" {
			t.Fatalf("%d %q", r.code, r.out)
		}
		if r := cli(t, nil, "profile", "bogus"); r.code != 1 {
			t.Fatalf("%d", r.code)
		}
	})
}

func TestBridgeStatus(t *testing.T) {
	t.Run("Given a bridge that stamps its start in UTC / When its line is written on a machine eight hours ahead / Then the start is that machine's clock, as the Bun version's was", func(t *testing.T) {
		previous := time.Local
		time.Local = time.FixedZone("eight ahead", 8*3600)
		defer func() { time.Local = previous }()
		bot := "Rex"
		line := bridgeStatus(&bridge.StatusResponse{PID: 7, StartedAt: "2026-12-10T03:45:37Z", BotName: &bot})
		if line != "bridge：运行中（pid 7，启动于 11:45:37，bot Rex）" {
			t.Fatalf("%q", line)
		}
	})
}
