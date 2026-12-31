package lark

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The direct transport against a fake Feishu: what arrives and how often, what it says about itself, and
// how long it remembers a name.

func textEvent(messageID, text string) map[string]any {
	return map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_id": "e_" + messageID, "event_type": "im.message.receive_v1", "create_time": "1700000000000", "token": "t", "app_id": "cli_test", "tenant_key": "tk"},
		"event": map[string]any{
			"sender":  map[string]any{"sender_id": map[string]any{"open_id": "ou_u1"}, "sender_type": "user"},
			"message": map[string]any{"message_id": messageID, "root_id": messageID, "chat_id": "oc_chat", "message_type": "text", "create_time": "1700000000000", "content": fmt.Sprintf(`{"text":%q}`, text)},
		},
	}
}

type collector struct {
	mu   sync.Mutex
	got  []*InboundMessage
	logs []string
}

func (c *collector) onMessage(_ context.Context, m *InboundMessage) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, m)
	return nil
}

func (c *collector) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.got)
}

func (c *collector) log(msg string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logs = append(c.logs, msg)
}

func (c *collector) lines() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.logs...)
}

func startedTransport(t *testing.T, f *fakeFeishu, c *collector) *Direct {
	t.Helper()
	d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir(), Log: c.log})
	d.OnMessage(c.onMessage)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := d.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Stop)
	return d
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDirect(t *testing.T) {
	t.Run("Given a nil handler / When passed before and after registration / Then readiness and delivery are unchanged", func(t *testing.T) {
		d := NewDirect(Options{})
		d.OnMessage(nil)
		if isReady(d.handlerReady) {
			t.Fatal("a nil handler signaled readiness")
		}
		c := &collector{}
		d.OnMessage(c.onMessage)
		d.OnMessage(nil)
		event := []byte(Stringify(textEvent("om_test", "hello")))
		if err := d.onEvent(context.Background(), event); err != nil || c.count() != 1 {
			t.Fatalf("delivered %d, %v", c.count(), err)
		}
	})
	t.Run("Given no handler yet / When 51 events arrive / Then 50 wait and the overflow can be redelivered", func(t *testing.T) {
		d := NewDirect(Options{})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		events := make([][]byte, 51)
		results := make(chan error, len(events))
		for i := range events {
			events[i] = []byte(Stringify(textEvent(fmt.Sprintf("om_%d", i), "early")))
			go func() { results <- d.onEvent(ctx, events[i]) }()
		}
		if err := <-results; err == nil || ctx.Err() != nil {
			t.Fatalf("overflow: %v", err)
		}
		c := &collector{}
		d.OnMessage(c.onMessage)
		for range 50 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if c.count() != 50 {
			t.Fatalf("delivered %d", c.count())
		}
		for _, event := range events {
			if err := d.onEvent(ctx, event); err != nil {
				t.Fatal(err)
			}
		}
		if c.count() != 51 {
			t.Fatalf("after redelivery: %d", c.count())
		}
	})
	t.Run("Given an event during startup / When the handler is installed / Then it receives the event exactly once", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.pingMS = 120_000
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, InboxDir: t.TempDir()})
		ctx := context.Background()
		if err := d.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer d.Stop()
		d.mu.Lock()
		d.health.LastActivityAt = nil
		d.mu.Unlock()
		event := textEvent("om_early", "early")
		f.push(event)
		eventually(t, "early event", func() bool { return d.Health().LastActivityAt != nil })
		c := &collector{}
		d.OnMessage(c.onMessage)
		eventually(t, "delivery after registration", func() bool { return c.count() == 1 })
		if err := d.onEvent(ctx, []byte(Stringify(event))); err != nil || c.count() != 1 {
			t.Fatalf("redelivery: %d, %v", c.count(), err)
		}
	})
	t.Run("Given no handler yet / When startup is canceled / Then the event remains eligible for redelivery", func(t *testing.T) {
		d := NewDirect(Options{})
		event := []byte(Stringify(textEvent("om_early", "early")))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := d.onEvent(ctx, event); !errors.Is(err, context.Canceled) {
			t.Fatalf("startup: %v", err)
		}
		c := &collector{}
		d.OnMessage(c.onMessage)
		if err := d.onEvent(context.Background(), event); err != nil || c.count() != 1 {
			t.Fatalf("redelivery: %d, %v", c.count(), err)
		}
	})
	t.Run("Given no handler yet / When more than the 50 events startup admits arrive / Then the 51st is refused for redelivery, and the 50 admitted are delivered once", func(t *testing.T) {
		d := NewDirect(Options{})
		d.mu.Lock()
		d.bot = botInfo{}
		d.mu.Unlock()
		ctx := context.Background()
		var refused atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				raw := []byte(Stringify(textEvent(fmt.Sprintf("om_%d", i), "early")))
				if err := d.onEvent(ctx, raw); err != nil {
					refused.Add(1)
				}
			}(i)
		}
		eventually(t, "the 50 startup admissions to fill up", func() bool {
			d.mu.Lock()
			defer d.mu.Unlock()
			return d.waiting == 50
		})
		late, cancelLate := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancelLate()
		err := d.onEvent(late, []byte(Stringify(textEvent("om_late", "late"))))
		if err == nil || !strings.Contains(err.Error(), "已满") {
			t.Fatalf("the 51st event: %v", err)
		}
		c := &collector{}
		d.OnMessage(c.onMessage)
		wg.Wait()
		if refused.Load() != 0 || c.count() != 50 {
			t.Fatalf("refused %d, delivered %d", refused.Load(), c.count())
		}
	})
	t.Run("Given a connection that is up / When asked how it is / Then it says so, and when Feishu last spoke to it", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		h := d.Health()
		if !h.Connected || h.Reconnects != 0 || h.LastActivityAt == nil || h.LastError != "" {
			t.Fatalf("%+v", h)
		}
		first := *h.LastActivityAt
		time.Sleep(5 * time.Millisecond)
		f.push(textEvent("om_h1", "hi"))
		eventually(t, "the message", func() bool { return c.count() == 1 })
		h = d.Health()
		if *h.LastActivityAt <= first {
			t.Fatalf("last activity %d did not move past %d", *h.LastActivityAt, first)
		}
	})

	t.Run("Given an event the gateway delivers twice / When it arrives twice / Then the bridge takes it once", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		startedTransport(t, f, c)
		f.push(textEvent("om_twice", "once?"))
		eventually(t, "the first delivery", func() bool { return c.count() == 1 })
		f.push(textEvent("om_twice", "once?"))
		time.Sleep(150 * time.Millisecond)
		if c.count() != 1 {
			t.Fatalf("%d deliveries", c.count())
		}
		f.push(textEvent("om_new", "twice?"))
		eventually(t, "the new message", func() bool { return c.count() == 2 })
	})

	t.Run("Given more messages than the bridge remembers / When 5001 arrive / Then it remembers the newest 5000", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		for i := 0; i <= seenMax; i++ {
			if err := d.onEvent(context.Background(), []byte(Stringify(textEvent(fmt.Sprintf("om_%d", i), "x")))); err != nil {
				t.Fatal(err)
			}
		}
		if c.count() != seenMax+1 || len(d.seen) != seenMax {
			t.Fatalf("%d taken, %d remembered", c.count(), len(d.seen))
		}
		// The oldest id is forgotten, so its redelivery is taken; the next one is still remembered.
		d.onEvent(context.Background(), []byte(Stringify(textEvent("om_0", "x"))))
		d.onEvent(context.Background(), []byte(Stringify(textEvent("om_2", "x"))))
		if c.count() != seenMax+2 {
			t.Fatalf("%d taken", c.count())
		}
	})

	t.Run("Given a connection Feishu drops / When it finds its way back / Then the bridge says how often, and what happened", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		f.push(textEvent("om_before", "before"))
		eventually(t, "the message before the drop", func() bool { return c.count() == 1 })
		f.dropConnections()
		eventually(t, "the reconnect", func() bool {
			h := d.Health()
			return h.Reconnects == 1 && h.Connected
		})
		f.push(textEvent("om_after", "after"))
		eventually(t, "the message after the reconnect", func() bool { return c.count() == 2 })
		var want = []string{"飞书长连接已建立（" + f.domain + "）", "飞书长连接断开，重连中", "飞书长连接已恢复"}
		lines := c.lines()
		var got []string
		for _, l := range lines {
			for _, w := range want {
				if l == w {
					got = append(got, l)
				}
			}
		}
		if len(got) != 3 || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
			t.Fatalf("%q", lines)
		}
	})

	t.Run("Given a gateway that expects pings / When a ping interval has passed / Then the client pings and takes the answer", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.pingMS = 1000
		c := &collector{}
		d := startedTransport(t, f, c)
		eventually(t, "a ping", func() bool { return f.pingsReceived() >= 1 })
		time.Sleep(300 * time.Millisecond)
		if h := d.Health(); h.Reconnects != 0 || !h.Connected {
			t.Fatalf("the pong was not taken: %+v", h)
		}
	})

	t.Run("Given a gateway that cannot be reached / When started / Then starting fails with the reason instead of waiting", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/callback/ws/endpoint" {
				return 200, map[string]any{"code": 0, "msg": "success", "data": map[string]any{
					"URL":          "ws://127.0.0.1:1/ws", // nothing listens on port 1
					"ClientConfig": f.clientConfig(),
				}}, true
			}
			return 0, nil, false
		}
		c := &collector{}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir(), Log: c.log})
		defer d.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		started := time.Now()
		err := d.Start(ctx)
		if err == nil {
			t.Fatal("start succeeded against nothing")
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Fatalf("start took %v to fail", took)
		}
	})

	t.Run("Given a start abandoned before the long connection is up / When Start returns / Then its ask for a connection is given up at once and not renewed, and a later Stop is harmless", func(t *testing.T) {
		if testing.Short() {
			t.Skip("the no-renewal check waits past the SDK's re-ask interval (1.3 s)")
		}
		f := startFakeFeishu(t)
		f.pingMS = 120_000
		var asks atomic.Int64
		var remoteMu sync.Mutex
		remote := ""
		release := make(chan struct{})
		defer close(release)
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/callback/ws/endpoint" {
				return false
			}
			asks.Add(1)
			remoteMu.Lock()
			remote = r.RemoteAddr
			remoteMu.Unlock()
			_, _ = io.Copy(io.Discard, r.Body)
			select { // Feishu takes its time: no connection ever comes up
			case <-release:
			case <-r.Context().Done():
			}
			return true
		}
		c := &collector{}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir(), Log: c.log})
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		if err := d.Start(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%v", err)
		}
		eventually(t, "Feishu to watch the abandoned ask's connection close", func() bool {
			remoteMu.Lock()
			defer remoteMu.Unlock()
			return f.sawClose(remote)
		})
		time.Sleep(1300 * time.Millisecond) // past the interval at which the SDK would ask again
		if asks.Load() != 1 {
			t.Fatalf("Feishu was asked %d times for the connection", asks.Load())
		}
		d.Stop()
		if h := d.Health(); h.Connected {
			t.Fatalf("%+v", h)
		}
	})

	t.Run("Given Feishu refuses the bot's identity / When started / Then starting fails with Feishu's words, before any connection is asked for", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/open-apis/bot/v3/info" {
				return 200, map[string]any{"code": 99991663, "msg": "no permission"}, true
			}
			return 0, nil, false
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		defer d.Stop()
		err := d.Start(context.Background())
		if err == nil || err.Error() != "取机器人身份：99991663 no permission" {
			t.Fatalf("%v", err)
		}
		for _, r := range f.take() {
			if r.Path == "/callback/ws/endpoint" {
				t.Fatal("a long connection was asked for")
			}
		}
	})

	t.Run("Given a message id with characters a path is made of / When reacted to / Then the id travels escaped", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		f.take()
		if err := d.React(context.Background(), "oc_chat", "om_a/b c?d", "OK"); err != nil {
			t.Fatal(err)
		}
		reqs := f.take()
		if len(reqs) != 1 || reqs[0].Path != "/open-apis/im/v1/messages/om_a%2Fb%20c%3Fd/reactions" {
			t.Fatalf("%s", describe(reqs))
		}
	})

	t.Run("Given a stopped transport / When asked how it is / Then it says it is not connected", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		d.Stop()
		if h := d.Health(); h.Connected {
			t.Fatalf("%+v", h)
		}
	})
}

func TestChatLabels(t *testing.T) {
	t.Run("Given a chat Feishu names / When asked twice / Then Feishu is asked once", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		ctx := context.Background()
		if a, b := d.ChatLabel(ctx, "oc_chat"), d.ChatLabel(ctx, "oc_chat"); a != "Group oc_chat" || b != "Group oc_chat" {
			t.Fatalf("%q %q", a, b)
		}
		if n := count(f.take(), "GET", "/open-apis/im/v1/chats/oc_chat"); n != 1 {
			t.Fatalf("%d lookups", n)
		}
	})

	t.Run("Given a name that is ten minutes old / When asked again / Then Feishu is asked again", func(t *testing.T) {
		f := startFakeFeishu(t)
		c := &collector{}
		d := startedTransport(t, f, c)
		now := time.Unix(1_000_000, 0)
		d.labels.now = func() time.Time { return now }
		ctx := context.Background()
		d.ChatLabel(ctx, "oc_chat")
		now = now.Add(10*time.Minute - time.Second)
		d.ChatLabel(ctx, "oc_chat")
		if n := count(f.take(), "GET", "/open-apis/im/v1/chats/oc_chat"); n != 1 {
			t.Fatalf("%d lookups inside the memory", n)
		}
		now = now.Add(2 * time.Second)
		d.ChatLabel(ctx, "oc_chat")
		if n := count(f.take(), "GET", "/open-apis/im/v1/chats/oc_chat"); n != 1 {
			t.Fatalf("%d lookups after the memory", n)
		}
	})

	t.Run("Given a chat Feishu refuses to name / When asked twice / Then the chat's id stands in, and Feishu is asked both times", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.chats["oc_err"] = map[string]any{"code": 99991663, "msg": "no permission"}
		c := &collector{}
		d := startedTransport(t, f, c)
		ctx := context.Background()
		if a, b := d.ChatLabel(ctx, "oc_err"), d.ChatLabel(ctx, "oc_err"); a != "oc_err" || b != "oc_err" {
			t.Fatalf("%q %q", a, b)
		}
		// Each lookup meets a dead token, replaces it, and asks again; the refusal is never remembered.
		if n := count(f.take(), "GET", "/open-apis/im/v1/chats/oc_err"); n != 4 {
			t.Fatalf("%d lookups", n)
		}
	})

	t.Run("Given a chat Feishu refuses to name once / When asked twice / Then the second call asks again", func(t *testing.T) {
		f := startFakeFeishu(t)
		var hits int
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/open-apis/im/v1/chats/oc_down" {
				hits++
				if hits == 1 {
					return 404, map[string]any{"code": 234006, "msg": "not ready"}, true // not worth asking again at once
				}
			}
			return 0, nil, false
		}
		c := &collector{}
		d := startedTransport(t, f, c)
		ctx := context.Background()
		if a, b := d.ChatLabel(ctx, "oc_down"), d.ChatLabel(ctx, "oc_down"); a != "oc_down" || b != "Group oc_down" {
			t.Fatalf("%q %q", a, b)
		}
	})

	t.Run("Given a direct message / When asked for its name / Then it is a private chat, whatever Feishu has for a name", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.chats["oc_p2p"] = map[string]any{"name": "", "chat_mode": "p2p"}
		c := &collector{}
		d := startedTransport(t, f, c)
		if got := d.ChatLabel(context.Background(), "oc_p2p"); got != "私聊" {
			t.Fatalf("%q", got)
		}
	})
}

func TestChatLabelFrom(t *testing.T) {
	name := "Name"
	for _, c := range []struct {
		body map[string]any
		want string
	}{
		{map[string]any{"code": 0.0, "data": map[string]any{"name": "Group", "chat_mode": "group"}}, "Group"},
		{map[string]any{"data": map[string]any{"name": "", "chat_mode": "group"}}, "oc_x"},
		{map[string]any{"code": 0.0, "data": map[string]any{"name": name, "chat_mode": "p2p"}}, "私聊"},
		{map[string]any{"code": 99991663.0, "data": map[string]any{"name": "Group"}}, ""},
		{map[string]any{"code": "text", "data": map[string]any{"name": "Group"}}, ""},
		{map[string]any{"msg": "no"}, ""},
		{nil, ""},
	} {
		got, ok := ChatLabelFrom(c.body, "oc_x")
		if got != c.want || ok == (c.want == "") {
			t.Errorf("%v: %q %v", c.body, got, ok)
		}
	}
}
