package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

func tempSock(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rlb-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "bridge.sock")
}

func tempSockPath() string {
	dir, _ := os.MkdirTemp("", "rlb-sock-")
	return filepath.Join(dir, "bridge.sock")
}

func unixClient(sockPath string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
		DisableKeepAlives: true,
	}}
}

// call is a one-off request over the socket, as a process outside the bridge would make it.
func call(t *testing.T, sockPath, method, route, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, "http://rex-lark"+route, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("content-type", "application/json")
	}
	res, err := unixClient(sockPath).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(raw)
}

func jsonKeys(t *testing.T, raw string) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return strings.Join(keys, ",")
}

// ---- the main loop: what code the process exits with ----

func TestRunUntilStopped(t *testing.T) {
	ctx := context.Background()
	serve := func(t *testing.T, o setupOptions) (*Served, *fixture) {
		t.Helper()
		f := setup(t, o)
		f.bridge.Stop() // the fixture's own bridge is not the one served: its watchdog would answer for it
		s, err := Serve(ctx, ServeDeps{DB: f.store, Config: f.cfg, CLI: f.cli, Transports: f.bridge.deps.Transports, Log: f.h.log, SockPath: tempSock(t), Timers: f.timers.timers()}, false)
		if err != nil {
			t.Fatal(err)
		}
		return s, f
	}
	t.Run("Given a stop asked for by a signal / When it arrives / Then the process ends with 0, stopping everything once however many times Stop is asked", func(t *testing.T) {
		s, f := serve(t, setupOptions{})
		sig := make(chan os.Signal, 1)
		sig <- syscall.SIGTERM // as launchd's `rex-lark launchd restart` delivers it
		if code := runUntilStopped(s, sig); code != 0 {
			t.Fatalf("exit code %d", code)
		}
		s.Stop() // the one after the loop ended changes nothing
		if stops := f.h.stopsOf(); strings.Join(stops, ",") != "rex" {
			t.Fatalf("transport stopped %v", stops)
		}
		if armed := f.timers.armed(); len(armed) != 0 {
			t.Fatalf("timers left to tick against the closed database: %v", armed)
		}
	})
	t.Run("Given the watchdog giving up / When it says so / Then the process ends with 1, which is what launchd needs to start the bridge again", func(t *testing.T) {
		s, f := serve(t, setupOptions{unbound: true, profiles: []string{altName}, reportHealth: []string{altName}})
		f.h.mu.Lock()
		f.h.health = map[string]lark.TransportHealth{altName: {}}
		f.h.mu.Unlock()
		codes := make(chan int, 1)
		go func() { codes <- runUntilStopped(s, make(chan os.Signal)) }()
		for i := 0; i < WatchdogFatalChecks; i++ {
			f.timers.fireAt(f.timers.nowValue()+WatchdogIntervalMS, 0)
		}
		if code := <-codes; code != 1 {
			t.Fatalf("exit code %d", code)
		}
	})
	t.Run("Given the bridge stopped from outside the loop / When the loop notices / Then the process ends with 0", func(t *testing.T) {
		s, _ := serve(t, setupOptions{})
		codes := make(chan int, 1)
		go func() { codes <- runUntilStopped(s, make(chan os.Signal)) }()
		s.Stop()
		if code := <-codes; code != 0 {
			t.Fatalf("exit code %d", code)
		}
	})
	t.Run("Given a stop asked before the loop is even entered / When Run is called / Then it returns at once", func(t *testing.T) {
		s, _ := serve(t, setupOptions{})
		s.Stop()
		done := make(chan struct{})
		go func() { _ = s.Run(ctx); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return on a stopped bridge")
		}
	})
}

// ---- serving: the socket is the bridge's, or nothing runs ----

type countingTimers struct {
	inner    Timers
	armed    atomic.Int64
	disarmed atomic.Int64
}

func (c *countingTimers) Set(fn func(), d time.Duration) any {
	c.armed.Add(1)
	return c.inner.Set(fn, d)
}

func (c *countingTimers) Clear(h any) {
	c.disarmed.Add(1)
	c.inner.Clear(h)
}

func TestServeSocketTaken(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a socket already taken / When the bridge is served / Then it ends before the database closes: no timer is left to tick against it", func(t *testing.T) {
		sockPath := tempSock(t)
		unused := func(context.Context, SendRequest) SendResponse { return refuse("unused") }
		other, err := StartLocalServer(ServerOptions{
			SockPath: sockPath,
			Status:   func(context.Context) StatusResponse { return StatusResponse{StartedAt: ""} },
			Send:     unused,
			Monitor:  func(context.Context, bool) (*MonitorBroadcast, error) { return &MonitorBroadcast{}, nil },
			Inbound:  func(context.Context, string, []string) (int, string, *Listener) { return 404, "", nil },
			Unbind:   func(context.Context, string, string) SendResponse { return refuse("unused") },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer other.Stop()
		f := setup(t, setupOptions{unbound: true})
		f.bridge.Stop()
		f.timers.queue = nil
		counted := &countingTimers{inner: f.timers.timers()}
		var logs []string
		_, err = Serve(ctx, ServeDeps{
			DB: f.store, Config: config.Defaults(), CLI: f.cli, Transports: map[string]Transport{profiles.DefaultProfile: &fakeTransport{h: f.h, profile: "rex"}},
			Log: func(m string) { logs = append(logs, m) }, SockPath: sockPath, Timers: Timers{Set: counted.Set, Clear: counted.Clear},
		}, false)
		var inUse *SocketInUseError
		if !errors.As(err, &inUse) {
			t.Fatalf("served a taken socket: %v", err)
		}
		if counted.armed.Load() == 0 || counted.armed.Load() != counted.disarmed.Load() || len(f.timers.armed()) != 0 {
			t.Fatalf("armed %d, disarmed %d, left %v", counted.armed.Load(), counted.disarmed.Load(), f.timers.armed())
		}
		if stops := f.h.stopsOf(); strings.Join(stops, ",") != "rex" {
			t.Fatalf("transport stopped %v", stops)
		}
		if strings.Join(logs, "|") != "" {
			t.Fatalf("logged %q", logs)
		}
		if _, err := f.store.ListBindings(ctx); err == nil {
			t.Fatal("the database is still open")
		}
	})
	t.Run("Given a free socket / When the bridge is served / Then the routes reach the bridge, and Stop ends in order: listeners, socket, transport", func(t *testing.T) {
		f := setup(t, setupOptions{})
		sockPath := tempSock(t)
		s, err := Serve(ctx, ServeDeps{DB: f.store, Config: f.cfg, CLI: f.cli, Transports: f.bridge.deps.Transports, Log: f.h.log,
			Identity: []ProfileIdentity{{Name: "rex", BotName: strPtr("Rex")}}, SockPath: sockPath, Timers: f.timers.timers()}, false)
		if err != nil {
			t.Fatal(err)
		}
		client := NewClient(sockPath, 2*time.Second)
		st, err := client.Status(ctx)
		if err != nil || st == nil || !st.OK || st.PID != os.Getpid() || st.Bindings != 1 || st.BotName == nil || *st.BotName != "Rex" || st.StartedAt == "" {
			t.Fatalf("%+v %v", st, err)
		}
		if r, err := client.Send(ctx, SendRequest{BlockID: testBlock, Kind: "reply", Text: "hi"}); err != nil || !r.OK || r.ChatID != testChat {
			t.Fatalf("%+v %v", r, err)
		}
		if !hasLog(f.h.logLines(), "bridge 已启动，rex=rex，socket="+sockPath) {
			t.Fatalf("%q", f.h.logLines())
		}
		order := []string{}
		f.h.mu.Lock()
		f.h.stops = nil
		f.h.mu.Unlock()
		s.Stop()
		order = append(order, f.h.stopsOf()...)
		if strings.Join(order, ",") != "rex" || !hasLog(f.h.logLines(), "bridge 已停止") {
			t.Fatalf("%v %q", order, f.h.logLines())
		}
		if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
			t.Fatalf("the socket file is still there: %v", err)
		}
	})
	t.Run("Given a free socket path / When the bridge is served / Then the socket file is a socket only its owner may read or write", func(t *testing.T) {
		f := setup(t, setupOptions{})
		sockPath := tempSock(t)
		s, err := Serve(ctx, ServeDeps{DB: f.store, Config: f.cfg, CLI: f.cli, Transports: f.bridge.deps.Transports, Log: f.h.log, SockPath: sockPath, Timers: f.timers.timers()}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Stop()
		info, err := os.Stat(sockPath)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode(); mode&os.ModeSocket == 0 || mode.Perm()&0o777 != 0o600 {
			t.Fatalf("socket file mode %v", mode)
		}
	})
}

// ---- status ----

const statusSession = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d"

func bindForStatus(t *testing.T, ctx context.Context, store *Store, profile, chat, block, label string) {
	t.Helper()
	seed(t, ctx, store, db.BindInput{Profile: profile, ChatID: chat, BlockID: "block:" + block, SessionID: statusSession, Path: "/repo/" + label, Label: strPtr(label)})
}

func TestChatStatus(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T) *Store {
		t.Helper()
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		return store
	}
	t.Run("Given two chats bound and two codes pending / When status is asked in one / Then it shows that chat's binding, the monitor switch and a count; never a code or another chat", func(t *testing.T) {
		store := open(t)
		bindForStatus(t, ctx, store, "rex", "oc_a", "aaa", "alpha")
		bindForStatus(t, ctx, store, "rex", "oc_b", "bbb", "beta")
		store.MonitorSet(ctx, true)
		for _, c := range []struct{ code, block, label string }{{"K7Q2XF", "aaa", "alpha"}, {"MMM222", "bbb", "beta"}} {
			if err := store.PendingBindAdd(ctx, db.PendingBind{Code: c.code, Profile: "rex", Mode: "inject", BlockID: strPtr("block:" + c.block), SessionID: strPtr(statusSession), Path: "/repo/" + c.label, Label: strPtr(c.label), ExpiresAt: clock0 + 60_000}); err != nil {
				t.Fatal(err)
			}
		}
		text := ChatStatus(ctx, store, "rex", "oc_a", clock0)
		want := strings.Join([]string{
			"本群绑定（rex）：",
			"  oc_a → alpha（终端 aaa）",
			"monitor：on（本机全局，本地轮次结束也发 ✅ Done）",
			"待确认的 bind id：2 个（码只在本机 rex-lark status 显示）",
		}, "\n")
		if text != want {
			t.Fatalf("%q", text)
		}
		for _, secret := range []string{"K7Q2XF", "MMM222", "beta", "oc_b"} {
			if strings.Contains(text, secret) {
				t.Fatalf("%q leaks %q", text, secret)
			}
		}
	})
	t.Run("Given an unbound chat with nothing pending / When status is asked / Then it is told so, with the monitor line and no pending line", func(t *testing.T) {
		text := ChatStatus(ctx, open(t), "rex", "oc_none", clock0)
		if text != "本群绑定（rex）：无\nmonitor：off（只有飞书发起的轮次结束才发 ✅ Done）" {
			t.Fatalf("%q", text)
		}
	})
	t.Run("Given a chat's binding with a name and a home mark / When status is asked elsewhere / Then the local status shows the name and the mark", func(t *testing.T) {
		store := open(t)
		bindForStatus(t, ctx, store, "rex", "oc_a", "aaa", "alpha")
		store.HomeSet(ctx, "rex", "block:aaa", "oc_a")
		text := LocalStatus(ctx, store, LocalStatusExtra{ChatNames: map[string]string{"oc_a": "Group"}, Homes: map[string]bool{"oc_a": true}}, clock0)
		if !strings.Contains(text, "  rex · Group（oc_a） [主渠道] → alpha（终端 aaa）") {
			t.Fatalf("%q", text)
		}
	})
}

func TestLocalStatus(t *testing.T) {
	ctx := context.Background()
	open := func(t *testing.T) *Store {
		t.Helper()
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		return store
	}
	t.Run("Given bindings and a live code / When `rex-lark status` runs / Then it lists every binding with the code's minutes to expiry, the profiles, the rex binary and the credentials", func(t *testing.T) {
		store := open(t)
		bindForStatus(t, ctx, store, "rex", "oc_a", "aaa", "alpha")
		bindForStatus(t, ctx, store, "rex", "oc_b", "bbb", "beta")
		if err := store.PendingBindAdd(ctx, db.PendingBind{Code: "K7Q2XF", Profile: "rex", Mode: "inject", BlockID: strPtr("block:aaa"), SessionID: strPtr(statusSession), Path: "/repo/alpha", Label: strPtr("alpha"), ExpiresAt: clock0 + 5*60_000}); err != nil {
			t.Fatal(err)
		}
		text := LocalStatus(ctx, store, LocalStatusExtra{RexBin: "/x/rex", Profiles: []string{"alt", "rex"}}, clock0)
		for _, want := range []string{"绑定（profile · 群 → 终端）：", "  rex · oc_a → alpha（终端 aaa）", "  rex · oc_b → beta（终端 bbb）", "profile：alt、rex", "rex: /x/rex", "凭据：缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%q lacks %q", text, want)
			}
		}
		if !strings.Contains(text, "K7Q2XF → rex/alpha（终端 aaa，") || !strings.Contains(text, " 分钟后过期）") {
			t.Fatalf("%q", text)
		}
		if strings.Contains(text, "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置") {
			t.Fatalf("%q", text)
		}
	})
	t.Run("Given nothing bound and credentials present / When `rex-lark status` runs / Then it says so", func(t *testing.T) {
		text := LocalStatus(ctx, open(t), LocalStatusExtra{Credentials: true}, clock0)
		if !strings.Contains(text, "绑定：无") || !strings.Contains(text, "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置") {
			t.Fatalf("%q", text)
		}
	})
	t.Run("Given an expired code / When `rex-lark status` runs / Then the code is gone and prints 0 minutes, not a negative number", func(t *testing.T) {
		store := open(t)
		if err := store.PendingBindAdd(ctx, db.PendingBind{Code: "OLDSIX", Profile: "rex", Mode: "inject", BlockID: strPtr("block:aaa"), SessionID: strPtr(statusSession), Path: "/repo/alpha", Label: strPtr("alpha"), ExpiresAt: clock0 - 1000}); err != nil {
			t.Fatal(err)
		}
		text := LocalStatus(ctx, store, LocalStatusExtra{Credentials: true}, clock0)
		if strings.Contains(text, "OLDSIX") {
			t.Fatalf("%q", text)
		}
	})
	t.Run("Given a stream code pending / When `rex-lark status` runs / Then it is listed as a stream, with its label", func(t *testing.T) {
		store := open(t)
		if err := store.PendingBindAdd(ctx, db.PendingBind{Code: "STRM01", Profile: "rex", Mode: "stream", Path: "", Label: strPtr("daemon"), ExpiresAt: clock0 + 4*60_000}); err != nil {
			t.Fatal(err)
		}
		text := LocalStatus(ctx, store, LocalStatusExtra{Credentials: true}, clock0)
		if !strings.Contains(text, "  STRM01 → rex/daemon（stream，4 分钟后过期）") {
			t.Fatalf("%q", text)
		}
	})
}

func TestLiveBindings(t *testing.T) {
	ctx := context.Background()
	t.Run("Given bound tabs live with and without a title, gone and failed / When asked what runs there / Then each answers in binding order, however fast each answers", func(t *testing.T) {
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bindForStatus(t, ctx, store, "rex", "oc_1", "111", "slow")
		bindForStatus(t, ctx, store, "rex", "oc_2", "222", "titled")
		bindForStatus(t, ctx, store, "rex", "oc_3", "333", "gone")
		bindForStatus(t, ctx, store, "rex", "oc_4", "444", "broken")
		cli := newFakeRex()
		cli.inspect = func(b string) *rex.InspectResult {
			if strings.HasSuffix(b, "111") {
				time.Sleep(20 * time.Millisecond)
			}
			if strings.HasSuffix(b, "333") {
				return nil
			}
			label := "shell"
			if strings.HasSuffix(b, "222") {
				label = "pi"
			}
			return &rex.InspectResult{SessionID: statusSession, Block: rex.BlockInfo{BlockID: b, Label: label, Flavor: "t", WindowID: "w"}}
		}
		cli.inspectErr = func(b string) error {
			if strings.HasSuffix(b, "444") {
				return errors.New("rex 挂了")
			}
			return nil
		}
		cli.status = func(b string) *rex.ProgramStatus {
			if strings.HasSuffix(b, "222") {
				return &rex.ProgramStatus{Records: []rex.StatusRecord{{State: "working", UpdatedAt: "now", App: "pi"}}}
			}
			return &rex.ProgramStatus{}
		}
		cli.process = func(string) *rex.ProcessInfo {
			return &rex.ProcessInfo{Foreground: &rex.ProcInfo{PID: 1, Name: "zsh", Cwd: "/repo"}}
		}
		bindings, _ := store.ListBindings(ctx)
		live := LiveBindings(ctx, cli, bindings)
		kinds, states := make([]string, len(live)), make([]string, len(live))
		for i, l := range live {
			kinds[i], states[i] = l.Kind, LiveStateText(l)
		}
		if strings.Join(kinds, ",") != "live,live,gone,failed" {
			t.Fatalf("%v", kinds)
		}
		if strings.Join(states, "|") != "zsh · 无状态|pi · working · pi|终端已关闭|查询失败 rex 挂了" {
			t.Fatalf("%v", states)
		}
		if FormatLiveBinding(live[1]) != "  rex · titled · 终端 222：pi · working · pi" || FormatLiveBinding(live[2]) != "  rex · gone · 终端 333：终端已关闭" {
			t.Fatalf("%q / %q", FormatLiveBinding(live[1]), FormatLiveBinding(live[2]))
		}
	})
	t.Run("Given a tab whose questions all fail / When asked what runs there / Then it is the first failure that is reported", func(t *testing.T) {
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bindForStatus(t, ctx, store, "rex", "oc_1", "111", "tab")
		cli := newFakeRex()
		cli.statusErr = func(string) error { return errors.New("status 挂了") }
		cli.processErr = func(string) error { return errors.New("process 挂了") }
		bindings, _ := store.ListBindings(ctx)
		live := LiveBindings(ctx, cli, bindings)
		if live[0].Kind != "failed" || LiveStateText(live[0]) != "查询失败 status 挂了" {
			t.Fatalf("%+v", live[0])
		}
	})
	t.Run("Given a tab that reports its 7501 app / When asked what runs there / Then inspect and status run together and process is skipped", func(t *testing.T) {
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bindForStatus(t, ctx, store, "rex", "oc_1", "111", "agent")
		cli := newFakeRex()
		var entered atomic.Int32
		bothIn := make(chan struct{})
		barrier := func() {
			if entered.Add(1) == 2 {
				close(bothIn)
			}
			select {
			case <-bothIn:
			case <-time.After(500 * time.Millisecond):
				t.Errorf("only %d of inspect and status were in flight at once", entered.Load())
			}
		}
		cli.inspect = func(b string) *rex.InspectResult {
			barrier()
			return &rex.InspectResult{SessionID: statusSession, Block: rex.BlockInfo{BlockID: b, Label: "pi", Flavor: "t", WindowID: "w"}}
		}
		cli.status = func(string) *rex.ProgramStatus {
			barrier()
			return &rex.ProgramStatus{Records: []rex.StatusRecord{{State: "done", UpdatedAt: "now", App: "pi"}}}
		}
		var procCalls atomic.Int32
		cli.process = func(string) *rex.ProcessInfo {
			procCalls.Add(1)
			return &rex.ProcessInfo{Foreground: &rex.ProcInfo{PID: 1, Name: "zsh", Cwd: "/repo"}}
		}
		bindings, _ := store.ListBindings(ctx)
		live := LiveBindings(ctx, cli, bindings)
		if len(live) != 1 || live[0].Kind != "live" || LiveStateText(live[0]) != "pi · done · pi" {
			t.Fatalf("%+v", live)
		}
		if got := procCalls.Load(); got != 0 {
			t.Fatalf("BlockProcess called %d times when 7501 app was already present", got)
		}
	})
	t.Run("Given a tab that is gone so status fails too / When asked what runs there / Then it is still reported gone, not failed", func(t *testing.T) {
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bindForStatus(t, ctx, store, "rex", "oc_1", "111", "gone")
		cli := newFakeRex()
		cli.inspect = func(string) *rex.InspectResult { return nil }
		cli.statusErr = func(string) error { return errors.New("block not found") }
		bindings, _ := store.ListBindings(ctx)
		live := LiveBindings(ctx, cli, bindings)
		if len(live) != 1 || live[0].Kind != "gone" || LiveStateText(live[0]) != "终端已关闭" {
			t.Fatalf("%+v", live)
		}
	})
	t.Run("Given a live shell tab with no 7501 app whose process call fails / When asked what runs there / Then it is reported failed", func(t *testing.T) {
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bindForStatus(t, ctx, store, "rex", "oc_1", "111", "shell")
		cli := newFakeRex()
		cli.status = func(string) *rex.ProgramStatus { return &rex.ProgramStatus{} }
		cli.processErr = func(string) error { return errors.New("process 挂了") }
		bindings, _ := store.ListBindings(ctx)
		live := LiveBindings(ctx, cli, bindings)
		if len(live) != 1 || live[0].Kind != "failed" || LiveStateText(live[0]) != "查询失败 process 挂了" {
			t.Fatalf("%+v", live)
		}
	})
}

func TestStatusProfiles(t *testing.T) {
	ctx := context.Background()
	t.Run("Given one group under two profiles / When status is asked / Then the chat status answers per profile, and the local status lists both", func(t *testing.T) {
		store, err := db.Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		bindForStatus(t, ctx, store, "rex", "oc_g", "aaa", "alpha")
		bindForStatus(t, ctx, store, altName, "oc_g", "bbb", "beta")
		if text := ChatStatus(ctx, store, altName, "oc_g", clock0); !strings.Contains(text, "  oc_g → beta（终端 bbb）") || strings.Contains(text, "alpha") {
			t.Fatalf("%q", text)
		}
		if text := ChatStatus(ctx, store, "rex", "oc_g", clock0); !strings.Contains(text, "  oc_g → alpha（终端 aaa）") || strings.Contains(text, "beta") {
			t.Fatalf("%q", text)
		}
		text := LocalStatus(ctx, store, LocalStatusExtra{Credentials: true, Profiles: []string{"alt", "rex"}}, clock0)
		for _, want := range []string{"  rex · oc_g → alpha（终端 aaa）", "  alt · oc_g → beta（终端 bbb）", "profile：alt、rex"} {
			if !strings.Contains(text, want) {
				t.Fatalf("%q lacks %q", text, want)
			}
		}
	})
}

// ---- the local server ----

func TestLocalServer(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a delayed status body / When headers arrive first / Then the client can still read the body", func(t *testing.T) {
		sock := tempSock(t)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		sendBody := make(chan struct{})
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.(http.Flusher).Flush()
			select {
			case <-sendBody:
				io.WriteString(w, `{"ok":true}`)
			case <-r.Context().Done():
			}
		})}
		go srv.Serve(ln)
		defer srv.Close()
		res, err := NewClient(sock, 0).do(ctx, http.MethodGet, RouteStatus, nil, 2*time.Second)
		close(sendBody)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var status StatusResponse
		if err := json.NewDecoder(res.Body).Decode(&status); err != nil || !status.OK {
			t.Fatalf("status %+v, %v", status, err)
		}
	})
	t.Run("Given an incomplete status response / When probing ownership / Then the socket is left alone", func(t *testing.T) {
		sock := tempSock(t)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"ok":true,`)
		})}
		go srv.Serve(ln)
		defer srv.Close()
		var inUse *SocketInUseError
		if err := RefuseIfOwned(sock); !errors.As(err, &inUse) {
			t.Fatalf("ownership: %v", err)
		}
	})
	type options func(sockPath string) ServerOptions
	var opts options = func(sockPath string) ServerOptions {
		return ServerOptions{
			SockPath: sockPath,
			Status:   func(context.Context) StatusResponse { return StatusResponse{StartedAt: "2026-11-26T00:00:00.000Z"} },
			Send:     func(_ context.Context, r SendRequest) SendResponse { return SendResponse{OK: true, ChatID: "oc"} },
		}
	}
	start := func(t *testing.T, o ServerOptions) *LocalServer {
		t.Helper()
		s, err := StartLocalServer(o)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Stop)
		return s
	}
	t.Run("Given a bridge on the socket / When the CLI client talks to it / Then they agree on every route; with nothing listening status is null and monitor is not reached", func(t *testing.T) {
		sockPath := tempSock(t)
		client := NewClient(sockPath, 2*time.Second)
		if st, err := client.Status(ctx); st != nil || err != nil {
			t.Fatalf("%+v %v", st, err)
		}
		server := start(t, ServerOptions{
			SockPath: sockPath,
			Status: func(context.Context) StatusResponse {
				return StatusResponse{StartedAt: "2026-11-26T00:00:00.000Z", Bindings: 1, BotName: strPtr("Rex")}
			},
			Monitor: func(_ context.Context, on bool) (*MonitorBroadcast, error) {
				return map[bool]*MonitorBroadcast{true: {Delivered: []string{"a"}, Skipped: []string{"b：已关闭"}}}[on], nil
			},
			Send: func(_ context.Context, b SendRequest) SendResponse {
				if b.Text == "no" {
					return refuse("nope")
				}
				return SendResponse{OK: true, ChatID: "oc", Files: &SendFiles{Sent: []string{}, Failed: []string{}}}
			},
		})
		st, err := client.Status(ctx)
		if err != nil || st == nil || !st.OK || st.PID != os.Getpid() || st.StartedAt != "2026-11-26T00:00:00.000Z" || st.Bindings != 1 || st.BotName == nil || *st.BotName != "Rex" {
			t.Fatalf("%+v %v", st, err)
		}
		r, err := client.Send(ctx, SendRequest{BlockID: "block:1", Kind: "reply", Text: "hi"})
		if err != nil || !r.OK || r.ChatID != "oc" || r.Files == nil || len(r.Files.Sent) != 0 || len(r.Files.Failed) != 0 {
			t.Fatalf("%+v %v", r, err)
		}
		if r, _ := client.Send(ctx, SendRequest{BlockID: "block:1", Kind: "notify", Text: "no"}); r.OK || r.Reason != "nope" {
			t.Fatalf("%+v", r)
		}
		m := client.Monitor(ctx, true)
		if !m.Reached || m.Broadcast == nil || strings.Join(m.Broadcast.Delivered, ",") != "a" || strings.Join(m.Broadcast.Skipped, ",") != "b：已关闭" {
			t.Fatalf("%+v %+v", m, m.Broadcast)
		}
		if m := client.Monitor(ctx, false); !m.Reached || m.Broadcast != nil {
			t.Fatalf("%+v %+v", m, m.Broadcast)
		}
		server.Stop()
		if st, _ := client.Status(ctx); st != nil {
			t.Fatalf("a stopped bridge answered: %+v", st)
		}
		if m := client.Monitor(ctx, true); m.Reached {
			t.Fatalf("a stopped bridge took the monitor call: %+v", m)
		}
	})
	t.Run("Given a socket file / When deciding whether it is stale / Then only a missing, non-socket or refused listener counts; anything uncertain is not touched", func(t *testing.T) {
		for _, stale := range []error{os.ErrNotExist, syscall.ENOTSOCK, syscall.ECONNREFUSED} {
			if !isStaleSocketErr(stale) {
				t.Fatalf("%v is stale", stale)
			}
		}
		for _, uncertain := range []error{errors.New("unknown"), os.ErrPermission, syscall.EACCES, context.DeadlineExceeded} {
			if isStaleSocketErr(uncertain) {
				t.Fatalf("%v is uncertain", uncertain)
			}
		}
	})
	t.Run("Given a socket another bridge answers on / When a second bridge starts / Then it is refused and the first keeps working, its file untouched", func(t *testing.T) {
		sockPath := tempSock(t)
		first := start(t, opts(sockPath))
		_, err := StartLocalServer(opts(sockPath))
		var inUse *SocketInUseError
		if !errors.As(err, &inUse) || inUse.Reason != "socket 已有 bridge 响应" {
			t.Fatalf("%v", err)
		}
		status, body := call(t, sockPath, http.MethodGet, RouteStatus, "")
		if status != 200 || !strings.Contains(body, fmt.Sprintf(`"pid":%d`, os.Getpid())) {
			t.Fatalf("%d %q", status, body)
		}
		first.Stop()
	})
	t.Run("Given a stale socket nobody listens on / When a bridge starts / Then the file is replaced and the bridge answers", func(t *testing.T) {
		sockPath := tempSockPath()
		defer os.RemoveAll(filepath.Dir(sockPath))
		dead, err := net.Listen("unix", sockPath) // the file stays, the listener is gone
		if err != nil {
			t.Fatal(err)
		}
		dead.Close()
		start(t, opts(sockPath))
		if status, body := call(t, sockPath, http.MethodGet, RouteStatus, ""); status != 200 || !strings.Contains(body, `"ok":true`) {
			t.Fatalf("%d %q", status, body)
		}
	})
	t.Run("Given a socket something answers on that is not a bridge / When a bridge starts / Then the file is the bridge's to take", func(t *testing.T) {
		sockPath := tempSockPath()
		defer os.RemoveAll(filepath.Dir(sockPath))
		other, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		go func() {
			for {
				conn, err := other.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer c.Close()
					buf := make([]byte, 4096)
					c.Read(buf)
					c.Write([]byte("HTTP/1.1 404 Not Found\r\nContent-Length: 2\r\n\r\n{}"))
				}(conn)
			}
		}()
		if err := RefuseIfOwned(sockPath); err != nil {
			t.Fatalf("a non-bridge answerer blocks the socket: %v", err)
		}
	})
	t.Run("Given a socket something holds without answering / When a bridge starts / Then it is refused: a stuck bridge may own it", func(t *testing.T) {
		if testing.Short() {
			t.Skip("the ownership probe waits out the real 3000 ms silence")
		}
		sockPath := tempSockPath()
		defer os.RemoveAll(filepath.Dir(sockPath))
		mute, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer mute.Close()
		err = RefuseIfOwned(sockPath)
		var inUse *SocketInUseError
		if !errors.As(err, &inUse) || !strings.Contains(inUse.Reason, "存在但 3000ms 内无响应") {
			t.Fatalf("%v", err)
		}
	})
	t.Run("Given the bridge's routes / When the CLI posts to them / Then /v1/send reaches the handler (409 on a refusal), bad shapes are 400, bodies over 64 KiB are 413, and anything else is 404", func(t *testing.T) {
		sockPath := tempSock(t)
		var seen []SendRequest
		start(t, ServerOptions{
			SockPath: sockPath,
			Status: func(context.Context) StatusResponse {
				return StatusResponse{StartedAt: "2026-11-26T00:00:00.000Z", Bindings: 2, BotName: strPtr("Rex on Air")}
			},
			Monitor: func(_ context.Context, on bool) (*MonitorBroadcast, error) {
				return map[bool]*MonitorBroadcast{true: {Delivered: []string{"a", "b", "c"}, Skipped: []string{}}}[on], nil
			},
			Send: func(_ context.Context, b SendRequest) SendResponse {
				seen = append(seen, b)
				if b.Text == "fail" {
					return refuse("no binding")
				}
				return SendResponse{OK: true, ChatID: "oc"}
			},
		})
		post := func(body string) (int, string) { return call(t, sockPath, http.MethodPost, RouteSend, body) }
		status, body := post(`{"blockId":"block:1","text":"hello","kind":"reply"}`)
		if status != 200 || body != `{"ok":true,"chatId":"oc"}` {
			t.Fatalf("%d %q", status, body)
		}
		status, body = post(`{"blockId":"block:1","text":"fail","kind":"notify"}`)
		if status != 409 || body != `{"ok":false,"reason":"no binding"}` {
			t.Fatalf("%d %q", status, body)
		}
		if len(seen) != 2 || seen[0].BlockID != "block:1" || seen[0].Text != "hello" || seen[0].Kind != "reply" || len(seen[0].Files) != 0 || seen[1].Kind != "notify" {
			t.Fatalf("%+v", seen)
		}
		if status, _ := post(`{"text":"x"}`); status != 400 {
			t.Fatalf("%d", status)
		}
		if status, _ := post(`{"blockId":"block:1","text":"","kind":"reply"}`); status != 400 { // nothing to send
			t.Fatalf("%d", status)
		}
		if status, _ := post(`{"blockId":"block:1","text":"","kind":"reply","files":["a","b","c","d","e"]}`); status != 400 { // too many files
			t.Fatalf("%d", status)
		}
		if status, _ := post(`{"blockId":"block:1","text":"","kind":"reply","files":["/tmp/a.png"]}`); status != 200 {
			t.Fatalf("%d", status)
		}
		if last := seen[len(seen)-1]; last.Text != "" || strings.Join(last.Files, ",") != "/tmp/a.png" {
			t.Fatalf("%+v", last)
		}
		if status, _ := post(`{"blockId":"block:1","text":"` + strings.Repeat("x", 1024*1024) + `"}`); status != 413 {
			t.Fatalf("%d", status)
		}
		status, body = call(t, sockPath, http.MethodPost, RouteMonitor, `{"on":true}`)
		if status != 200 || body != `{"delivered":["a","b","c"],"skipped":[]}` {
			t.Fatalf("%d %q", status, body)
		}
		if status, _ = call(t, sockPath, http.MethodPost, RouteMonitor, `{"on":true,"pad":"`+strings.Repeat("x", 1024*1024)+`"}`); status != 413 {
			t.Fatalf("%d", status)
		}
		if status, _ = call(t, sockPath, http.MethodPost, RouteMonitor, `{}`); status != 400 {
			t.Fatalf("%d", status)
		}
		if status, _ = call(t, sockPath, http.MethodGet, "/other", ""); status != 404 {
			t.Fatalf("%d", status)
		}
		if status, _ = call(t, sockPath, http.MethodGet, RouteSend, ""); status != 405 {
			t.Fatalf("%d", status)
		}
		if status, _ = call(t, sockPath, http.MethodPost, RouteSend, `{not json`); status != 400 {
			t.Fatalf("%d", status)
		}
		status, body = call(t, sockPath, http.MethodGet, RouteStatus, "")
		if status != 200 || sortedKeys(body) != "bindings,botName,ok,pid,startedAt" || !strings.Contains(body, `"botName":"Rex on Air"`) || !strings.Contains(body, `"bindings":2`) {
			t.Fatalf("%d %q", status, body)
		}
	})
	t.Run("Given a server without the optional handlers / When their routes are asked / Then they are 404", func(t *testing.T) {
		sockPath := tempSock(t)
		start(t, opts(sockPath))
		if status, _ := call(t, sockPath, http.MethodPost, RouteMonitor, `{"on":true}`); status != 404 {
			t.Fatalf("monitor %d", status)
		}
		if status, _ := call(t, sockPath, http.MethodGet, RouteInbound+"?chat=oc", ""); status != 404 {
			t.Fatalf("inbound %d", status)
		}
		if status, _ := call(t, sockPath, http.MethodPost, RouteUnbind, `{"chatId":"oc"}`); status != 404 {
			t.Fatalf("unbind %d", status)
		}
	})
	t.Run("Given a fresh path / When the local server starts / Then the socket file is already 0600 before the first request", func(t *testing.T) {
		sockPath := tempSock(t)
		start(t, opts(sockPath))
		info, err := os.Stat(sockPath)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode(); mode&os.ModeSocket == 0 || mode.Perm()&0o777 != 0o600 {
			t.Fatalf("socket file mode %v", mode)
		}
	})
}

func sortedKeys(body string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &m) != nil {
		return "?"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return strings.Join(keys, ",")
}

// pipeListener is a listener no bridge stands behind: the test writes its frames.
func pipeListener() (*Listener, func(InboundFrame)) {
	pr, pw := io.Pipe()
	l := &Listener{reader: pr, writer: pw, frames: make(chan []byte, listenerQueue), done: make(chan struct{})}
	go l.write()
	return l, func(f InboundFrame) { l.frames <- append(mustJSON(f), '\n') }
}

func readLine(t *testing.T, r *bufio.Reader) string {
	t.Helper()
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimRight(line, "\n")
}

// openStream starts a server whose one inbound stream is the test's to write, and reads it up to its first
// line: what is written next is the response still being written when Stop is called.
func openStream(t *testing.T) (s *LocalServer, sockPath string, pw *io.PipeWriter, reader *bufio.Reader) {
	t.Helper()
	sockPath = tempSock(t)
	pr, pipe := io.Pipe()
	l := &Listener{reader: pr, writer: pipe, frames: make(chan []byte, listenerQueue), done: make(chan struct{})}
	s, err := StartLocalServer(ServerOptions{
		SockPath: sockPath,
		Status:   func(context.Context) StatusResponse { return StatusResponse{StartedAt: "2026-11-26T00:00:00.000Z"} },
		Send:     func(context.Context, SendRequest) SendResponse { return SendResponse{OK: true, ChatID: "oc"} },
		Inbound:  func(context.Context, string, []string) (int, string, *Listener) { return 200, "", l },
	})
	if err != nil {
		t.Fatal(err)
	}
	status, body, _, err := NewClient(sockPath, 0).Inbound(context.Background(), profiles.DefaultProfile, []string{"oc_a"})
	if err != nil || status != 200 {
		t.Fatalf("%d %v", status, err)
	}
	t.Cleanup(func() { body.Close() })
	reader = bufio.NewReader(body)
	go pipe.Write([]byte("first\n")) // io.Pipe: the write ends once the handler has taken it
	if line := readLine(t, reader); line != "first" {
		t.Fatalf("%q", line)
	}
	return s, sockPath, pipe, reader
}

type lineRead struct {
	text string
	err  error
}

// nextLine reads one line in the background: a stream that is still open leaves it waiting.
func nextLine(reader *bufio.Reader) <-chan lineRead {
	out := make(chan lineRead, 1)
	go func() {
		text, err := reader.ReadString('\n')
		out <- lineRead{text, err}
	}()
	return out
}

func TestLocalServerStop(t *testing.T) {
	t.Run("Given a stream response still being written / When the server stops / Then the response finishes first, before the connection is dropped", func(t *testing.T) {
		s, sockPath, pw, reader := openStream(t)
		stopped := make(chan struct{})
		go func() {
			s.Stop()
			close(stopped)
		}()
		for deadline := time.Now().Add(5 * time.Second); ; {
			if c, err := net.Dial("unix", sockPath); err != nil {
				break // the listener is gone: Stop is under way
			} else {
				c.Close()
			}
			if time.Now().After(deadline) {
				t.Fatal("the server still takes connections")
			}
			time.Sleep(time.Millisecond)
		}
		lines := nextLine(reader)
		select {
		case got := <-lines:
			t.Fatalf("the stream ended while its response was still being written: %q %v", got.text, got.err)
		case <-time.After(300 * time.Millisecond):
		}
		go func() {
			pw.Write([]byte("last\n"))
			pw.Close()
		}()
		select {
		case got := <-lines:
			if got.text != "last\n" || got.err != nil {
				t.Fatalf("%q %v", got.text, got.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the stream never got the last line")
		}
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("Stop did not return once the response finished")
		}
	})
	t.Run("Given a stream whose writer never finishes / When the server stops / Then the connection is dropped once the grace is up, not held for good", func(t *testing.T) {
		if testing.Short() {
			t.Skip("Stop holds the stalled stream for the real 2 s shutdownGrace")
		}
		s, _, _, reader := openStream(t)
		lines := nextLine(reader)
		started := time.Now()
		stopped := make(chan struct{})
		go func() {
			s.Stop()
			close(stopped)
		}()
		select {
		case got := <-lines:
			if got.err == nil {
				t.Fatalf("%q", got.text)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the stalled stream was never dropped")
		}
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Fatal("Stop never returned")
		}
		if took := time.Since(started); took < shutdownGrace || took > shutdownGrace+3*time.Second {
			t.Fatalf("Stop took %v", took)
		}
	})
}

func TestStreamRoutes(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a listener left idle / When the next frame comes 13 s later / Then it still gets it", func(t *testing.T) {
		if os.Getenv("REX_LARK_SLOW") == "" {
			t.Skip("set REX_LARK_SLOW=1: the idle check takes 13 s")
		}
		sockPath := tempSock(t)
		l, write := pipeListener()
		start := func() *LocalServer {
			s, err := StartLocalServer(ServerOptions{
				SockPath: sockPath,
				Status:   func(context.Context) StatusResponse { return StatusResponse{StartedAt: "2026-11-26T00:00:00.000Z"} },
				Send:     func(context.Context, SendRequest) SendResponse { return SendResponse{OK: true, ChatID: "oc"} },
				Inbound:  func(context.Context, string, []string) (int, string, *Listener) { return 200, "", l },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(s.Stop)
			return s
		}
		start()
		write(InboundFrame{Type: "hello", ChatID: "oc_a", Profile: "rex"})
		status, body, _, err := NewClient(sockPath, 0).Inbound(ctx, profiles.DefaultProfile, []string{"oc_a"})
		if err != nil || status != 200 {
			t.Fatalf("%d %v", status, err)
		}
		defer body.Close()
		reader := bufio.NewReader(body)
		if line := readLine(t, reader); line != `{"type":"hello","chatId":"oc_a","profile":"rex","buffered":0}` {
			t.Fatalf("%q", line)
		}
		time.Sleep(13 * time.Second)
		write(InboundFrame{Type: "message", ChatID: "oc_a", Profile: "rex", MessageID: "om_late", Text: "late", At: 13000})
		if line := readLine(t, reader); line != `{"type":"message","chatId":"oc_a","profile":"rex","messageId":"om_late","text":"late","resources":[],"at":13000}` {
			t.Fatalf("%q", line)
		}
	})
	t.Run("Given the bridge's stream routes / When the CLI uses them / Then send takes exactly one of blockId or chatId; listen answers 200 / 404 / 409 and streams ndjson; unbind reaches the bridge", func(t *testing.T) {
		sockPath := tempSock(t)
		var write func(InboundFrame)
		var unbound []string
		s, err := StartLocalServer(ServerOptions{
			SockPath: sockPath,
			Status:   func(context.Context) StatusResponse { return StatusResponse{StartedAt: "2026-11-26T00:00:00.000Z"} },
			Send: func(_ context.Context, b SendRequest) SendResponse {
				if b.ChatID != "" {
					return SendResponse{OK: true, ChatID: b.ChatID}
				}
				return SendResponse{OK: true, ChatID: "oc"}
			},
			Inbound: func(_ context.Context, profile string, chats []string) (int, string, *Listener) {
				for _, c := range chats {
					if c == "oc_missing" {
						return 404, fmt.Sprintf("profile %s 下没有 chat oc_missing 的绑定", profile), nil
					}
					if c == "oc_busy" {
						return 409, "chat oc_busy 已有监听者", nil
					}
				}
				var l *Listener
				// like the bridge: the first frame goes out at once, which is also what flushes the headers
				l, write = pipeListener()
				write(InboundFrame{Type: "hello", ChatID: "oc_a", Profile: "alt", Buffered: 0})
				return 200, "", l
			},
			Unbind: func(_ context.Context, profile, chatID string) SendResponse {
				unbound = append(unbound, profile+":"+chatID)
				return SendResponse{OK: true, ChatID: chatID}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Stop()
		client := NewClient(sockPath, 2*time.Second)
		if r, err := client.Send(ctx, SendRequest{BlockID: "block:1", Kind: "reply", Text: "hi"}); err != nil || !r.OK {
			t.Fatalf("%+v %v", r, err)
		}
		if r, err := client.Send(ctx, SendRequest{ChatID: "oc", Profile: "alt", Kind: "reply", Text: "hi"}); err != nil || !r.OK || r.ChatID != "oc" {
			t.Fatalf("%+v %v", r, err)
		}
		for _, body := range []string{`{"blockId":"block:1","chatId":"oc","text":"x"}`, `{"text":"x"}`, `{"chatId":"oc","text":"x","to":"oc"}`} {
			if status, _ := call(t, sockPath, http.MethodPost, RouteSend, body); status != 400 {
				t.Fatalf("%s: %d", body, status)
			}
		}
		status, _, message, err := client.Inbound(ctx, profiles.DefaultProfile, []string{"oc_busy"})
		if err != nil || status != 409 || !strings.Contains(message, "已有监听者") {
			t.Fatalf("%d %q %v", status, message, err)
		}
		if status, _, _, err := client.Inbound(ctx, profiles.DefaultProfile, []string{"oc_missing"}); err != nil || status != 404 {
			t.Fatalf("%d %v", status, err)
		}
		if status, _ := call(t, sockPath, http.MethodGet, RouteInbound+"?profile=rex", ""); status != 400 {
			t.Fatalf("%d", status)
		}
		status, body, _, err := client.Inbound(ctx, altName, []string{"oc_a", "oc_b"})
		if err != nil || status != 200 {
			t.Fatalf("%d %v", status, err)
		}
		reader := bufio.NewReader(body)
		if line := readLine(t, reader); line != `{"type":"hello","chatId":"oc_a","profile":"alt","buffered":0}` {
			t.Fatalf("%q", line)
		}
		write(InboundFrame{Type: "end", ChatID: "oc_a", Profile: altName, Reason: "unbind"})
		if line := readLine(t, reader); line != `{"type":"end","chatId":"oc_a","profile":"alt","reason":"unbind"}` {
			t.Fatalf("%q", line)
		}
		if r := client.Unbind(ctx, altName, "oc_a"); !r.OK || r.ChatID != "oc_a" {
			t.Fatalf("%+v", r)
		}
		if strings.Join(unbound, ",") != "alt:oc_a" {
			t.Fatalf("%v", unbound)
		}
		if status, _ := call(t, sockPath, http.MethodPost, RouteUnbind, `{}`); status != 400 {
			t.Fatalf("%d", status)
		}
		body.Close()
	})
	t.Run("Given a bridge that answers nothing on unbind / When the CLI unbinds / Then the CLI says the bridge did not answer rather than failing silently", func(t *testing.T) {
		client := NewClient(tempSockPath(), 300*time.Millisecond)
		if r := client.Unbind(ctx, "rex", "oc_a"); r.OK || r.Reason != "bridge 没有应答" {
			t.Fatalf("%+v", r)
		}
	})
}

func TestParseSendRequest(t *testing.T) {
	t.Run("Given the shapes a send can take / When parsed / Then a tab (with or without a channel) or a chat (with its profile) is accepted, and every other shape is refused with the reason", func(t *testing.T) {
		req, reason := ParseSendRequest([]byte(`{"blockId":"b","text":"hi","kind":"reply"}`))
		if reason != "" || req.BlockID != "b" || req.To != "" || req.Text != "hi" || req.Kind != "reply" || req.Files == nil || len(req.Files) != 0 {
			t.Fatalf("%+v %q", req, reason)
		}
		req, reason = ParseSendRequest([]byte(`{"blockId":"b","text":"hi","kind":"notify","to":"home","files":["a.png"]}`))
		if reason != "" || req.To != "home" || req.Kind != "notify" || strings.Join(req.Files, ",") != "a.png" {
			t.Fatalf("%+v %q", req, reason)
		}
		req, reason = ParseSendRequest([]byte(`{"chatId":"oc","profile":"alt","text":"hi","kind":"reply"}`))
		if reason != "" || req.ChatID != "oc" || req.Profile != "alt" || req.BlockID != "" {
			t.Fatalf("%+v %q", req, reason)
		}
		refusals := map[string]string{
			`{"blockId":"b","chatId":"oc","text":"hi"}`: "exactly one of blockId or chatId required",
			`{"text":"hi"}`: "exactly one of blockId or chatId required",
			`{"chatId":"oc","text":"hi","to":"home"}`:                                 "to is for a tab with several channels; a stream binding has one",
			`{"blockId":"b","text":""}`:                                               "text or files required",
			`{"blockId":"b","text":"hi","files":["1","2","3","4","5"]}`:               "files: at most 4 paths",
			`{"blockId":"b"}`:                                                         "text required",
			`{"blockId":"b","text":5}`:                                                "text required",
			`{"blockId":"b","text":"hi","files":["a",5]}`:                             "files: at most 4 paths",
			`{"chatId":"oc","text":"hi","profile":"` + strings.Repeat("p", 65) + `"}`: "profile: at most 64 characters",
			`{"blockId":"b","text":"hi","to":7}`:                                      "to: a chat id or home, at most 128 characters",
			`{"blockId":"b","text":"hi","to":"` + strings.Repeat("c", 129) + `"}`:     "to: a chat id or home, at most 128 characters",
			`null`: "text required",
			`[]`:   "text required",
			`{`:    "text required",
		}
		for body, want := range refusals {
			if _, reason := ParseSendRequest([]byte(body)); reason != want {
				t.Fatalf("%s: refused with %q, not %q", body, reason, want)
			}
		}
	})
	t.Run("Given a chat id at its length limits / When parsed / Then 128 characters is an address and 129 is not; an unknown kind means reply", func(t *testing.T) {
		req, reason := ParseSendRequest([]byte(`{"chatId":"` + strings.Repeat("c", 128) + `","text":"hi","kind":"shout"}`))
		if reason != "" || len(req.ChatID) != 128 || req.Kind != "reply" {
			t.Fatalf("%+v %q", req, reason)
		}
		if _, reason := ParseSendRequest([]byte(`{"chatId":"` + strings.Repeat("c", 129) + `","text":"hi"}`)); reason != "exactly one of blockId or chatId required" {
			t.Fatalf("%q", reason)
		}
	})
}

var _ = signal.Notify

func TestAPIBase(t *testing.T) {
	t.Run("Given nothing in REX_LARK_API_BASE / When the bridge picks whose Feishu to talk to / Then it is the config's", func(t *testing.T) {
		t.Setenv("REX_LARK_API_BASE", "")
		cfg := config.Defaults()
		cfg.Domain = config.Lark
		var logs []string
		if got := apiBase(cfg, func(m string) { logs = append(logs, m) }); got != "lark" || len(logs) != 0 {
			t.Fatalf("%q %q", got, logs)
		}
	})
	t.Run("Given a stand-in on this machine / When REX_LARK_API_BASE names it / Then the bridge talks to it, and says nothing", func(t *testing.T) {
		for _, base := range []string{"http://127.0.0.1:57660", "http://127.0.0.1:57660/", "http://localhost", "http://localhost:8080/", "http://127.0.0.1"} {
			t.Setenv("REX_LARK_API_BASE", base)
			var logs []string
			if got := apiBase(config.Defaults(), func(m string) { logs = append(logs, m) }); got != strings.TrimRight(base, "/") || len(logs) != 0 {
				t.Fatalf("%s: %q %q", base, got, logs)
			}
		}
	})
	t.Run("Given anything but a stand-in on this machine / When REX_LARK_API_BASE names it / Then it is ignored with a log line and the config's is used: the bridge's credentials never follow an environment variable off this machine", func(t *testing.T) {
		for _, base := range []string{
			"https://127.0.0.1",
			"http://127.0.0.1.evil.example",
			"http://localhost.evil.example",
			"http://127.0.0.1:8080@evil.example",
			"http://evil.example/#http://127.0.0.1",
			"http://[::1]:8080",
			"http://0.0.0.0:8080",
			"127.0.0.1:8080",
			"feishu",
			"http://127.0.0.1:8080/open-apis",
			"http://127.0.0.1:8080?x=1",
			"http://127.0.0.1:8080#x",
		} {
			t.Setenv("REX_LARK_API_BASE", base)
			cfg := config.Defaults()
			cfg.Domain = config.Lark
			var logs []string
			if got := apiBase(cfg, func(m string) { logs = append(logs, m) }); got != "lark" || len(logs) != 1 || !strings.Contains(logs[0], "只接受 http://127.0.0.1 或 http://localhost") || !strings.HasSuffix(logs[0], base) {
				t.Fatalf("%s: %q %q", base, got, logs)
			}
		}
	})
}
