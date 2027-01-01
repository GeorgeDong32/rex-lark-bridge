package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

const (
	cBlock    = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2"
	cBlock2   = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2e"
	cSession  = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d"
	cChat     = "oc_test"
	cCWD      = "/tmp/rlb-cli-cwd"
	homeChat  = "oc_home"
	otherChat = "oc_other"
	streamCh  = "oc_stream"
)

func tab(chat string, block ...string) db.BindInput {
	b := cBlock
	if len(block) > 0 {
		b = block[0]
	}
	label := "tab"
	return db.BindInput{Profile: profiles.DefaultProfile, ChatID: chat, BlockID: b, SessionID: cSession, Path: cCWD, Label: &label}
}

// ---- what stands in for Feishu and for Rex ----

type postedCard struct {
	chatID, replyTo string
	spec            lark.CardSpec
}

// recorder is the recording transport: what would have gone to the chat platform, and the way in.
type recorder struct {
	mu         sync.Mutex
	cards      []postedCard
	texts      []string
	reactions  []string
	unreacts   []string
	handler    func(context.Context, *lark.InboundMessage) error
	chatLabels map[string]string
	health     map[string]lark.TransportHealth
	logs       []string
	injected   []string
}

func (r *recorder) emit(msg *lark.InboundMessage) error {
	r.mu.Lock()
	handler := r.handler
	r.mu.Unlock()
	return handler(context.Background(), msg)
}

func (r *recorder) lastCard() postedCard {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cards[len(r.cards)-1]
}

func (r *recorder) log(msg string) {
	r.mu.Lock()
	r.logs = append(r.logs, msg)
	r.mu.Unlock()
}

type recTransport struct {
	r        *recorder
	profile  string
	reported bool
}

func (f *recTransport) Start(context.Context) error { return nil }
func (f *recTransport) Stop()                       {}

func (f *recTransport) PostCard(_ context.Context, chatID string, spec lark.CardSpec, replyTo string) error {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	f.r.cards = append(f.r.cards, postedCard{chatID, replyTo, spec})
	return nil
}

func (f *recTransport) PostText(_ context.Context, chatID, text, replyTo string) error {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	f.r.texts = append(f.r.texts, chatID+" "+replyTo+" "+text)
	return nil
}

func (f *recTransport) React(_ context.Context, chatID, messageID, emoji string) error {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	f.r.reactions = append(f.r.reactions, chatID+" "+messageID+" "+emoji)
	return nil
}

func (f *recTransport) RemoveReact(_ context.Context, chatID, messageID, emoji string) error {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	f.r.unreacts = append(f.r.unreacts, chatID+" "+messageID+" "+emoji)
	return nil
}

func (f *recTransport) OnMessage(handler func(context.Context, *lark.InboundMessage) error) {
	f.r.mu.Lock()
	f.r.handler = handler
	f.r.mu.Unlock()
}

func (f *recTransport) ChatLabel(_ context.Context, chatID string) string {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	return f.r.chatLabels[chatID]
}

func (f *recTransport) BotName(context.Context) (string, error) {
	return "bot-" + f.profile, nil
}

func (f *recTransport) BotOpenID(context.Context) (string, error) { return "", nil }

func (f *recTransport) Health() lark.TransportHealth {
	f.r.mu.Lock()
	defer f.r.mu.Unlock()
	return f.r.health[f.profile]
}

// stubRex answers the Rex CLI the way a live tab would, for the known tabs; anything else is "not found".
type stubRex struct{ rec *recorder }

func (stubRex) InspectBlock(_ context.Context, blockID, sessionID string) (*rex.InspectResult, error) {
	if blockID != cBlock && blockID != cBlock2 {
		return nil, nil
	}
	return &rex.InspectResult{SessionID: sessionID, Block: rex.BlockInfo{BlockID: blockID, Label: "shell", Flavor: "com.superlogical.terminal", WindowID: "w"}}, nil
}

func (stubRex) ProgramStatus(context.Context, string, string) (*rex.ProgramStatus, error) {
	owner := &struct {
		PID  int    `json:"pid"`
		Name string `json:"name"`
	}{PID: 4242, Name: "node"}
	return &rex.ProgramStatus{Records: []rex.StatusRecord{{State: "blocked", Kind: "permission", UpdatedAt: "2026-11-25T10:00:00.000000+08:00", Owner: owner}}}, nil
}

func (stubRex) BlockProcess(context.Context, string, string) (*rex.ProcessInfo, error) {
	return &rex.ProcessInfo{Foreground: &rex.ProcInfo{PID: 4242, Name: "node", Argv0: "pi", Cwd: cCWD}}, nil
}

func (stubRex) Capture(context.Context, string, string) (string, error) {
	return "screen line\n╭────╮\n> approve?", nil
}
func (s stubRex) Send(_ context.Context, _, _, text string) error {
	s.rec.mu.Lock()
	defer s.rec.mu.Unlock()
	s.rec.injected = append(s.rec.injected, text)
	return nil
}
func (stubRex) SendKey(context.Context, string, string, string) error { return nil }

func (stubRex) Events(ctx context.Context, _ *error) func(yield func(string) bool) {
	return func(yield func(string) bool) { <-ctx.Done() }
}

func (stubRex) ListSessions(context.Context) (rex.SessionList, error) {
	return rex.SessionList{Sessions: []rex.SessionInfo{{SessionID: cSession, Label: "pi-cc-core"}}}, nil
}
func (stubRex) ListBlocks(context.Context, string) (rex.BlockList, error) {
	return rex.BlockList{}, nil
}

// rexStub is the `rex` binary the CLI itself runs, as a shell script answering the same as stubRex.
const rexStub = `#!/bin/sh
KNOWN=" ` + cBlock + ` ` + cBlock2 + ` "
value_of() { flag="$1"; shift; prev=""; for a in "$@"; do if [ "$prev" = "$flag" ]; then printf '%s' "$a"; return; fi; prev="$a"; done; }
has() { needle="$1"; shift; for a in "$@"; do [ "$a" = "$needle" ] && return 0; done; return 1; }
if has inspect "$@"; then
  id=$(value_of inspect "$@"); s=$(value_of -s "$@")
  case "$KNOWN" in *" $id "*) printf '{"session_id":"%s","block":{"block_id":"%s","label":"shell","flavor":"com.superlogical.terminal","window_id":"w"}}\n' "$s" "$id" ;; *) printf 'null\n' ;; esac
elif has program_status "$@"; then printf '{"records":[]}\n'
elif has process "$@"; then printf '{"foreground":{"pid":4242,"name":"zsh","argv0":"zsh","cwd":"` + cCWD + `"},"child":null,"ancestors":[]}\n'
elif has capture "$@"; then printf '❯ _\n'
elif has ls "$@"; then if has -s "$@"; then printf '{"blocks":[]}\n'; else printf '{"sessions":[]}\n'; fi
fi
`

// ---- a real bridge behind the real socket, in a throwaway home ----

type harnessOptions struct {
	profiles []string
	// health: the connection each recording transport reports, when it reports one.
	health   map[string]lark.TransportHealth
	bindings []db.BindInput
}

type harness struct {
	t          *testing.T
	home       string
	rec        *recorder
	store      *db.Store
	cfg        config.Config
	transports map[string]bridge.Transport
	identities []bridge.ProfileIdentity
	served     *bridge.Served
}

// startHarness is a real bridge behind the real socket, in a throwaway REX_LARK_HOME and without Feishu
// credentials, with recording transports: `Main` runs against it exactly as the `rex-lark` binary would.
func startHarness(t *testing.T, o harnessOptions) *harness {
	t.Helper()
	home, err := os.MkdirTemp("", "rlb-cli-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("REX_LARK_HOME", home)
	t.Setenv("REX_BIN_DIR", home)
	t.Setenv("LARK_APP_ID", "")
	t.Setenv("LARK_APP_SECRET", "")
	t.Setenv("REX_BLOCK", "")
	if err := os.WriteFile(filepath.Join(home, "rex"), []byte(rexStub), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, b := range o.bindings {
		if bound, err := store.Bind(ctx, b); err != nil || !bound.OK {
			t.Fatalf("seeding %+v: %+v %v", b, bound, err)
		}
	}
	if o.profiles == nil {
		o.profiles = []string{profiles.DefaultProfile}
	}
	rec := &recorder{chatLabels: map[string]string{}, health: o.health}
	transports := map[string]bridge.Transport{}
	var identities []bridge.ProfileIdentity
	for _, p := range o.profiles {
		transports[p] = &recTransport{r: rec, profile: p, reported: o.health != nil}
		identities = append(identities, bridge.ProfileIdentity{Name: p, BotName: strp("bot-" + p)})
	}
	cfg := config.Defaults()
	cfg.HostLabel, cfg.DebounceMS, cfg.BlockedHoldMS, cfg.SubmitDelayMS, cfg.SubmitVerifyMS = "rlb-test-host", 30, 40, 5, 60
	h := &harness{t: t, home: home, rec: rec, store: store, cfg: cfg, transports: transports, identities: identities}
	h.restartBridge(t)
	t.Cleanup(h.stop)
	return h
}

func strp(s string) *string { return &s }

func (h *harness) restartBridge(t *testing.T) {
	t.Helper()
	if h.served != nil {
		h.served.Stop()
		h.served = nil
	}
	// The served bridge owns its connection: Stop closes it. The harness keeps its own to look at the state.
	sdb, err := db.Open(config.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	h.served, err = bridge.Serve(context.Background(), bridge.ServeDeps{
		DB: sdb, Config: h.cfg, CLI: stubRex{rec: h.rec}, Transports: h.transports, Log: h.rec.log, Identity: h.identities, SockPath: config.SockPath(),
	}, false)
	if err != nil {
		t.Fatal(err)
	}
}

// stop is the bridge process going away; `restart` brings it back on the same socket path.
func (h *harness) stop() {
	if h.served != nil {
		h.served.Stop()
		h.served = nil
	}
}

type result struct {
	code int
	out  []string
	err  []string
}

func (r result) outText() string { return strings.Join(r.out, "\n") }
func (r result) errText() string { return strings.Join(r.err, "\n") }

// cli is `Main` with stdout and stderr captured, line by line; `env` is set for the call.
func cli(t *testing.T, env map[string]string, args ...string) result {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	var out, errr bytes.Buffer
	code := Main(args, &out, &errr)
	return result{code: code, out: lines(out.String()), err: lines(errr.String())}
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func until(t *testing.T, what string, cond func() bool, ms time.Duration, witnesses ...*child) {
	t.Helper()
	deadline := time.Now().Add(ms)
	for !cond() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !cond() {
		for _, c := range witnesses {
			t.Logf("%s: stdout so far %q; stderr so far %q", what, c.out.snapshot(), c.errr.snapshot())
		}
		t.Fatalf("timed out waiting for %s", what)
	}
}

func inbound(text string, over func(*lark.InboundMessage)) *lark.InboundMessage {
	msg := &lark.InboundMessage{ChatID: cChat, MessageID: fmt.Sprintf("om_%d", time.Now().UnixNano()), Text: text, AuthorName: "someone"}
	if over != nil {
		over(msg)
	}
	return msg
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" && i+1 < len(os.Args) {
			args = os.Args[i+1:]
		}
	}
	os.Exit(Main(args, os.Stdout, os.Stderr))
}

// child is `rex-lark listen` as a real child process: its stdout and stderr, line by line, read as they arrive.
type child struct {
	cmd    *exec.Cmd
	out    *lineReader
	errr   *lineReader
	exited chan int
}

type lineReader struct {
	mu    sync.Mutex
	lines []string
}

func (l *lineReader) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.lines...)
}

func (l *lineReader) has(part string) bool {
	for _, s := range l.snapshot() {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

func (l *lineReader) count(part string) int {
	n := 0
	for _, s := range l.snapshot() {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

func readInto(r io.Reader, into *lineReader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		into.mu.Lock()
		into.lines = append(into.lines, sc.Text())
		into.mu.Unlock()
	}
}

func spawnListen(t *testing.T, home string, args ...string) *child {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=TestHelperProcess", "--", "listen"}, args...)...)
	cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", "REX_LARK_HOME="+home, "REX_BIN_DIR="+home)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	errs, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &child{cmd: cmd, out: &lineReader{}, errr: &lineReader{}, exited: make(chan int, 1)}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go readInto(out, c.out)
	go readInto(errs, c.errr)
	go func() {
		code := 0
		if err := cmd.Wait(); err != nil {
			code = 1
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				code = exit.ExitCode()
			}
		}
		c.exited <- code
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return c
}

// ---- the command line, against a real bridge ----

func TestCLIAgainstBridge(t *testing.T) {
	t.Run("Given a bridge behind the socket / When status and help are asked / Then status sees it, and the help names the log inside the config dir", func(t *testing.T) {
		startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat)}})
		if _, err := os.Stat(config.SockPath()); err != nil {
			t.Fatalf("the harness does not serve the socket the CLI dials: %v", err)
		}
		r := cli(t, nil, "status")
		if r.code != 0 || !strings.Contains(r.out[0], "bridge：运行中") || !strings.Contains(r.outText(), cChat+" → tab（终端") {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		help := cli(t, nil, "--help")
		if help.code != 0 || !strings.Contains(help.outText(), "launchd.log") || strings.Contains(help.outText(), "Library/Logs") {
			t.Fatalf("%d %q", help.code, help.out)
		}
	})
	t.Run("Given a bridge whose status call takes a moment / When rex-lark status runs / Then live terminal checks start while the socket status is still in flight", func(t *testing.T) {
		home, err := os.MkdirTemp("", "rlb-cli-status-overlap-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(home) })
		t.Setenv("REX_LARK_HOME", home)
		t.Setenv("REX_BIN_DIR", home)
		t.Setenv("LARK_APP_ID", "")
		t.Setenv("LARK_APP_SECRET", "")
		marker := filepath.Join(home, "rex-started")
		stub := "#!/bin/sh\n: > '" + marker + "'\n" + strings.TrimPrefix(rexStub, "#!/bin/sh\n")
		if err := os.WriteFile(filepath.Join(home, "rex"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		store, err := db.Open(config.DBPath())
		if err != nil {
			t.Fatal(err)
		}
		if bound, err := store.Bind(context.Background(), tab(cChat)); err != nil || !bound.OK {
			t.Fatalf("%+v %v", bound, err)
		}
		store.Close()

		var overlapped atomic.Bool
		srv, err := bridge.StartLocalServer(bridge.ServerOptions{
			SockPath: config.SockPath(),
			Status: func(ctx context.Context) bridge.StatusResponse {
				deadline := time.Now().Add(500 * time.Millisecond)
				for time.Now().Before(deadline) {
					if _, err := os.Stat(marker); err == nil {
						overlapped.Store(true)
						break
					}
					time.Sleep(5 * time.Millisecond)
				}
				return bridge.StatusResponse{StartedAt: time.Now().UTC().Format(time.RFC3339Nano), Bindings: 1}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(srv.Stop)

		r := cli(t, nil, "status")
		if r.code != 0 || !strings.Contains(r.outText(), "终端现状：") {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if !overlapped.Load() {
			t.Fatal("LiveBindings did not start while socket-status was in flight")
		}
	})
	t.Run("Given a tab with two channels / When reply names --to / Then it reaches the bridge; a bad --to is the bridge's refusal, not 'bridge down'", func(t *testing.T) {
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(homeChat), tab(otherChat)}})
		if err := h.store.HomeSet(context.Background(), profiles.DefaultProfile, cBlock, homeChat); err != nil {
			t.Fatal(err)
		}
		env := map[string]string{"REX_BLOCK": cBlock}
		if r := cli(t, env, "reply", "默认去主渠道", "--to", "bogus"); r.code != 1 { // no channel of this tab: the bridge's refusal
			t.Fatalf("%d %q", r.code, r.err)
		}
		bad := cli(t, env, "reply", "x", "--to", "nope")
		if bad.code != 1 || !strings.Contains(bad.errText(), "未发送：") || !strings.Contains(bad.errText(), "不是这个终端的渠道 chat_id") || strings.Contains(bad.errText(), "bridge 未运行") || countLinesWith(bad.err, "未发送：") != 1 {
			t.Fatalf("%d %q", bad.code, bad.err)
		}
		if r := cli(t, env, "reply", "去另一个渠道", "--to", otherChat); r.code != 0 || h.rec.lastCard().chatID != otherChat {
			t.Fatalf("%d %+v", r.code, h.rec.lastCard())
		}
		home := cli(t, env, "reply", "回主渠道")
		if home.code != 0 || h.rec.lastCard().chatID != homeChat || !strings.Contains(home.outText(), homeChat) {
			t.Fatalf("%d %+v %q", home.code, h.rec.lastCard(), home.out)
		}
	})
	t.Run("Given five files / When notify is asked / Then it is a refusal with its reason, and nothing reaches Feishu", func(t *testing.T) {
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat)}})
		var files []string
		for _, n := range []string{"a", "b", "c", "d", "e"} {
			p := filepath.Join(h.home, n+".png")
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			files = append(files, p)
		}
		r := cli(t, map[string]string{"REX_BLOCK": cBlock}, "notify", "x", "--file", strings.Join(files, ","))
		if r.code != 1 || !strings.Contains(r.errText(), "未发送：") || strings.Contains(r.errText(), "bridge 未运行") || len(h.rec.cards) != 0 {
			t.Fatalf("%d %q", r.code, r.err)
		}
	})
	t.Run("Given a stream binding / When reply uses --chat / Then it is addressed by the chat even from a tab that has REX_BLOCK, and --to does not apply", func(t *testing.T) {
		label := "daemon"
		stream := db.BindInput{Profile: profiles.DefaultProfile, ChatID: streamCh, Mode: "stream", Label: &label}
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat), stream}})
		env := map[string]string{"REX_BLOCK": cBlock}
		if r := cli(t, env, "reply", "x", "--block", cBlock, "--chat", streamCh); r.code != 1 || !strings.Contains(r.errText(), "只能给一个") {
			t.Fatalf("%d %q", r.code, r.err)
		}
		if r := cli(t, env, "reply", "x", "--chat", streamCh, "--to", streamCh); r.code != 1 || !strings.Contains(r.errText(), "没有 --to") {
			t.Fatalf("%d %q", r.code, r.err)
		}
		r := cli(t, env, "reply", "给守护进程的群", "--chat", streamCh)
		if last := h.rec.lastCard(); r.code != 0 || last.chatID != streamCh || !strings.Contains(last.spec.Footer, "stream-") {
			t.Fatalf("%d %+v %q", r.code, last, r.err)
		}
		if r := cli(t, env, "reply", "x", "--chat", "oc_nobody"); r.code != 1 || !strings.Contains(r.errText(), "没有 chat oc_nobody 的绑定") {
			t.Fatalf("%d %q", r.code, r.err)
		}
	})
	t.Run("Given nobody answering the socket / When reply is asked / Then the CLI says the bridge is down", func(t *testing.T) {
		h := startHarness(t, harnessOptions{})
		h.stop()
		r := cli(t, map[string]string{"REX_BLOCK": cBlock}, "reply", "x")
		if r.code != 1 || !strings.Contains(r.errText(), "bridge 未运行或不可达") {
			t.Fatalf("%d %q", r.code, r.err)
		}
	})
	t.Run("Given a config that turns the broadcast off / When the bridge is restarted and `monitor on` is asked / Then the CLI says local turns will send Done, and no terminal is told", func(t *testing.T) {
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat)}})
		h.cfg.MonitorBroadcast = false // config.json changed: the bridge reads it when it starts
		h.restartBridge(t)
		r := cli(t, nil, "monitor", "on")
		if r.code != 0 || !strings.Contains(r.outText(), "monitor on（本机全局）：本机所有终端本地发起的轮次结束也会发 ✅ Done") || strings.Contains(r.outText(), "已通知") || len(h.rec.sentTexts()) != 0 {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if on, _ := h.store.MonitorGet(context.Background()); !on {
			t.Fatal("the switch was not flipped")
		}
	})
	t.Run("Given monitor off / When `monitor on` is asked with the bridge down / Then only the switch is flipped; with the bridge up the terminal is told", func(t *testing.T) {
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat)}})
		h.stop()
		r := cli(t, nil, "monitor", "on")
		if r.code != 0 || !strings.Contains(r.outText(), "monitor on（本机全局）：bridge 未运行，只切了开关、没有通知终端") {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if on, _ := h.store.MonitorGet(context.Background()); !on {
			t.Fatal("the switch was not flipped")
		}
		h.restartBridge(t)
		r = cli(t, nil, "monitor", "on")
		if r.code != 0 || !strings.Contains(r.outText(), "monitor on（本机全局）：已通知 1 个终端") || len(h.rec.sentTexts()) != 1 {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if r := cli(t, nil, "monitor", "bogus"); r.code != 1 || !strings.Contains(r.outText(), "rex-lark — Rex") {
			t.Fatalf("%d %q", r.code, r.out)
		}
	})
	t.Run("Given bindings / When `bindings ls` runs / Then each is one tab-separated line, live state included", func(t *testing.T) {
		label := "daemon"
		stream := db.BindInput{Profile: profiles.DefaultProfile, ChatID: streamCh, Mode: "stream", Label: &label}
		startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat), stream}})
		r := cli(t, nil, "bindings", "ls")
		want := []string{
			"rex\toc_stream\toc_stream\tdaemon\tstream · 无监听者",
			"rex\toc_test\toc_test\ttab\tzsh · 无状态", // asked of the shell stub, as the real CLI would
		}
		got := r.out
		sort.Strings(got)
		if r.code != 0 || strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
	})
	t.Run("Given nothing bound / When `bindings ls` runs / Then it says so", func(t *testing.T) {
		startHarness(t, harnessOptions{})
		if r := cli(t, nil, "bindings"); r.code != 0 || strings.Join(r.out, "|") != "没有绑定" {
			t.Fatalf("%d %q", r.code, r.out)
		}
		if r := cli(t, nil, "bindings", "bogus"); r.code != 1 {
			t.Fatalf("%d", r.code)
		}
	})
	t.Run("Given a chat bound under two profiles / When `bindings rm` runs / Then both are released, through the bridge when it is up", func(t *testing.T) {
		alt := "alt"
		b2 := tab(cChat, cBlock2)
		b2.Profile = alt
		h := startHarness(t, harnessOptions{bindings: []db.BindInput{tab(cChat), b2}})
		r := cli(t, nil, "bindings", "rm", cChat)
		if r.code != 0 || !strings.Contains(r.outText(), "已解除 oc_test（2 个 profile）") {
			t.Fatalf("%d %q %q", r.code, r.out, r.err)
		}
		if list, _ := h.store.ListBindings(context.Background()); len(list) != 0 {
			t.Fatalf("%+v", list)
		}
		if r := cli(t, nil, "bindings", "rm", "oc_nobody"); r.code != 0 || !strings.Contains(r.outText(), "没有绑定 oc_nobody") {
			t.Fatalf("%d %q", r.code, r.out)
		}
	})
}

func countLinesWith(lines []string, part string) int {
	n := 0
	for _, l := range lines {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

// sentTexts is what was typed into tabs.
func (r *recorder) sentTexts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.injected...)
}

func frameJSON(t *testing.T, line string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatalf("%q: %v", line, err)
	}
	return m
}

// socketServer is a stand-in for the bridge's socket that answers `/v1/inbound` as a test needs.
type socketServer struct {
	srv  *httptest.Server
	home string
}

func serveInbound(t *testing.T, handler http.HandlerFunc) *socketServer {
	t.Helper()
	home, err := os.MkdirTemp("", "rlb-cli-end-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("REX_LARK_HOME", home)
	t.Setenv("REX_BIN_DIR", "")
	srv := httptest.NewUnstartedServer(handler)
	ln, err := net.Listen("unix", config.SockPath())
	if err != nil {
		t.Fatal(err)
	}
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)
	return &socketServer{srv: srv, home: home}
}

func TestGivenOrcaListenerWhenReplyHasNoChatThenUseOnlyTheCurrentTerminal(t *testing.T) {
	h := startHarness(t, harnessOptions{bindings: []db.BindInput{{ChatID: cChat, Profile: "rex", Mode: "stream", Label: strp("alt")}, {ChatID: otherChat, Profile: "rex", Mode: "stream", Label: strp("other")}}})
	ctx := t.Context()
	_, _, l := h.served.Bridge.AttachListener(ctx, "rex", []string{cChat, otherChat})
	defer l.Close()
	client := bridge.NewClient(config.SockPath(), time.Second)
	register := func(chat, terminal string) {
		if _, err := client.OrcaRoute(ctx, bridge.OrcaRoute{ChatID: chat, Profile: "rex", Terminal: terminal}); err != nil {
			t.Fatal(err)
		}
	}
	register(cChat, "term_here")
	register(otherChat, "term_elsewhere")
	env := map[string]string{"ORCA_TERMINAL_HANDLE": "term_here"}
	if r := cli(t, env, "reply", "答复"); r.code != 0 || h.rec.lastCard().chatID != cChat {
		t.Fatalf("%+v", r)
	}
	if r := cli(t, env, "reply", "答复", "--to", otherChat); r.code == 0 {
		t.Fatal("crossed terminals")
	}
	register(otherChat, "term_here")
	if r := cli(t, env, "reply", "答复"); r.code == 0 {
		t.Fatal("guessed a recipient")
	}
	if r := cli(t, env, "reply", "答复", "--to", otherChat); r.code != 0 || h.rec.lastCard().chatID != otherChat {
		t.Fatalf("%+v", r)
	}
	if err := h.rec.emit(inbound("问", func(m *lark.InboundMessage) { m.ChatID = otherChat; m.MessageID = "om_new" })); err != nil {
		t.Fatal(err)
	}
	rt, err := client.OrcaRoute(ctx, bridge.OrcaRoute{Terminal: "term_here", Profile: "rex", ChatID: otherChat, MessageID: "om_new", Tag: "receipt"})
	if err != nil || rt.Count != 2 {
		t.Fatalf("%+v %v", rt, err)
	}
	if r := cli(t, env, "reply", "--receipt"); r.code != 0 || r.outText() != "receipt" {
		t.Fatalf("%+v", r)
	}
	if r := cli(t, env, "reply", "答复"); r.code != 0 || h.rec.lastCard().chatID != otherChat || h.rec.lastCard().replyTo != "om_new" {
		t.Fatalf("%+v %+v", r, h.rec.lastCard())
	}
	if r := cli(t, env, "reply", "--receipt"); r.code == 0 {
		t.Fatal("returned a spent receipt")
	}
	l.Close()
	if r := cli(t, env, "reply", "答复"); r.code == 0 {
		t.Fatal("used a closed listener")
	}
}
