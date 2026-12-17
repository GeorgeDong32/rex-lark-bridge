package bridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

const (
	T10     = "2026-11-25T10:00:00.000000+08:00"
	altName = "alt"
)

func timeOf(iso string) string { return FormatTime(iso, "") }

// ---- outbound: bound tabs only, blocked by default ----

func TestBridgeOutbound(t *testing.T) {
	t.Run("Given a pending Done / When its binding disappears during debounce / Then the bridge stays silent", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("done", T10)
		if removed, err := f.store.RemoveBinding(context.Background(), "rex", testChat); err != nil || !removed {
			t.Fatalf("removed %v, %v", removed, err)
		}
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 || hasLog(f.h.logLines(), "跳过 done") {
			t.Fatalf("cards %v, logs %v", f.h.cardsOf("rex"), f.h.logLines())
		}
	})
	t.Run("Given a disconnected profile / When Done comes due / Then the log says the profile is disconnected", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: []string{altName}})
		f.handle("done", T10)
		f.tick(90)
		if logs := f.h.logLines(); !hasLog(logs, "profile rex 未连接，done 未发送") || hasLog(logs, "跳过 done") {
			t.Fatalf("logs %v", logs)
		}
	})
	t.Run("Given a failed monitor broadcast / When the next local turn finishes / Then its Done is not suppressed", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.cli.processErr = func(string) error { return errors.New("busy") }
		r, err := f.bridge.SetMonitor(context.Background(), true)
		if err != nil || r == nil || len(r.Skipped) != 1 {
			t.Fatalf("broadcast: %+v, %v", r, err)
		}
		f.handle("working", T10)
		f.handle("done", "2026-11-25T10:00:01Z")
		f.tick(90)
		if got := f.h.cardTitles(); strings.Join(got, ",") != "✅ Done" {
			t.Fatalf("local turn: %v, %v", got, f.h.logLines())
		}
	})
	t.Run("Given a remote turn / When working arrives during Enter / Then Done is sent and the next local turn stays silent", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.cli.sendKey = func(_, _ string) { f.handle("working", T10) }
		f.emit("hello", nil)
		f.handle("done", "2026-11-25T10:00:01Z")
		f.tick(90)
		if got := f.h.cardTitles(); strings.Join(got, ",") != "✅ Done" {
			t.Fatalf("remote turn: %v, %v", got, f.h.logLines())
		}
		f.handle("working", "2026-11-25T10:00:02Z")
		f.handle("done", "2026-11-25T10:00:03Z")
		f.tick(90)
		if got := f.h.cardTitles(); len(got) != 1 {
			t.Fatalf("local turn: %v", got)
		}
	})
	t.Run("Given a failed submission / When a local turn starts immediately / Then Done stays silent", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.cli.capture = func(string) (string, error) { return "", errors.New("gone") }
		r, err := f.bridge.InjectText(context.Background(), testBlock, testSession, "hello")
		if err != nil || !r.Gone {
			t.Fatalf("%+v %v", r, err)
		}
		f.handle("working", T10)
		f.handle("done", "2026-11-25T10:00:01Z")
		f.tick(90)
		if got := f.h.cardTitles(); len(got) != 0 {
			t.Fatalf("local turn: %v", got)
		}
	})
	t.Run("Given a bound tab that reports blocked / When the hold passes / Then one card goes to the bound chat, with the screen's tail fenced", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("blocked", T10)
		f.tick(90)
		cards := f.h.cardsOf("rex")
		if len(cards) != 1 || cards[0].chatID != testChat {
			t.Fatalf("%+v", cards)
		}
		c := cards[0].spec
		if c.Title != "⛔ blocked · permission" || c.Footer != "> rlb-bridge-test · shell-dd86d2 on rlb-test-host · "+timeOf(T10) {
			t.Fatalf("%q %q", c.Title, c.Footer)
		}
		if len(c.Paragraphs) != 1 || c.Paragraphs[0] != "**probe**：m-blocked" || c.Code == nil || strings.Contains(*c.Code, "╭────╮") || !strings.Contains(*c.Code, "> approve?") {
			t.Fatalf("%q %q", c.Paragraphs, *c.Code)
		}
	})
	t.Run("Given monitor on and a tab that reports done / When the debounce passes / Then a one-line card goes out and the screen is never read", func(t *testing.T) {
		f := setup(t, setupOptions{monitored: true})
		f.cli.capture = func(string) (string, error) { return "", errors.New("must not capture for done") }
		f.handle("done", T10)
		f.tick(90)
		cards := f.h.cardsOf("rex")
		if len(cards) != 1 || cards[0].spec.Title != "✅ Done" || cards[0].spec.Code != nil || cards[0].spec.Footer != "> rlb-bridge-test · shell-dd86d2 on rlb-test-host · "+timeOf(T10) {
			t.Fatalf("%+v", cards)
		}
	})
	t.Run("Given a live bind code still on the terminal screen / When the card is made / Then the code never reaches the card", func(t *testing.T) {
		f := setup(t, setupOptions{})
		screen := "❯ working"
		f.cli.capture = func(string) (string, error) { return screen, nil }
		ctx := context.Background()
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, profiles.DefaultProfile, 0, false, f.now)
		if err != nil {
			t.Fatal(err)
		}
		screen = fmt.Sprintf("待确认的 bind id：\n  %s → repo（终端 dd86d2，10 分钟后过期）\n❯ approve?", req.Code)
		f.handle("blocked", T10)
		f.tick(90)
		code := f.h.lastCard().spec.Code
		if code == nil || strings.Contains(*code, req.Code) || !strings.Contains(*code, "▪▪▪▪▪▪ → repo") || !strings.Contains(*code, "❯ approve?") {
			t.Fatalf("%q", *code)
		}
	})
	t.Run("Given a Done right behind an agent reply / When it is due / Then it is suppressed so cards do not stack", func(t *testing.T) {
		f := setup(t, setupOptions{monitored: true, configOver: func(c *config.Config) { c.DoneSuppressAfterReplyMS = 1000 }})
		f.bridge.SendFromAgent(context.Background(), SendTarget{BlockID: testBlock}, "改好了", "reply", nil)
		f.handle("done", T10)
		f.tick(90)
		if n := len(f.h.cardsOf("rex")); n != 1 { // only the reply
			t.Fatalf("%d cards", n)
		}
	})
	t.Run("Given a Done long after an agent reply / When it is due / Then it still goes out", func(t *testing.T) {
		f := setup(t, setupOptions{monitored: true, configOver: func(c *config.Config) { c.DoneSuppressAfterReplyMS = 20 }})
		f.bridge.SendFromAgent(context.Background(), SendTarget{BlockID: testBlock}, "改好了", "reply", nil)
		f.now += 40
		f.handle("done", T10)
		f.tick(90)
		if title := f.h.lastCard().spec.Title; title != "✅ Done" {
			t.Fatalf("%q", title)
		}
	})
	t.Run("Given a turn typed at the keyboard / When it ends / Then it is silent by default; a Feishu-started turn gets its Done", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("working", T10)
		f.handle("done", "2026-11-25T10:00:05.000000+08:00")
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("a local turn was announced")
		}
		f.emit("跑一下测试", nil)
		f.handle("done", "2026-11-25T10:00:06.000000+08:00")
		f.handle("working", "2026-11-25T10:00:07.000000+08:00")
		f.handle("done", "2026-11-25T10:00:20.000000+08:00")
		f.tick(90)
		if titles := f.h.cardTitles(); len(titles) != 1 || titles[0] != "✅ Done" {
			t.Fatalf("%v", titles)
		}
	})
	t.Run("Given monitor on / When local turns end / Then Done goes out too; blocked is never gated", func(t *testing.T) {
		f := setup(t, setupOptions{configOver: func(c *config.Config) { c.RemoteTurnWindowMS = 40 }})
		ctx := context.Background()
		f.emit("monitor on", nil)
		if on, _ := f.store.MonitorGet(ctx); !on || !textsInclude(f.h.textsOf("rex"), "monitor on") || len(f.h.sentLines()) != 1 {
			t.Fatalf("monitor %v, texts %v, sent %v", on, f.h.textsOf("rex"), f.h.sentLines())
		}
		f.handle("working", T10)
		f.handle("done", "2026-11-25T10:00:05.000000+08:00") // ack of the broadcast: muted
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("the acknowledgement got a Done")
		}
		f.handle("working", "2026-11-25T10:00:06.000000+08:00")
		f.handle("done", "2026-11-25T10:00:09.000000+08:00") // a real local turn: Done
		f.tick(90)
		if f.h.lastCard().spec.Title != "✅ Done" {
			t.Fatalf("%q", f.h.lastCard().spec.Title)
		}
		f.emit("monitor off", nil)
		f.now += 60 // past the remote window: what follows is typed at the keyboard
		f.handle("working", "2026-11-25T10:05:00.000000+08:00")
		f.handle("blocked", "2026-11-25T10:05:05.000000+08:00")
		f.tick(90)
		if f.h.lastCard().spec.Title != "⛔ blocked · permission" { // blocked always goes out
			t.Fatalf("%q", f.h.lastCard().spec.Title)
		}
		f.handle("done", "2026-11-25T10:05:06.000000+08:00")
		f.tick(90)
		if title := f.h.lastCard().spec.Title; title != "⛔ blocked · permission" { // local done stays silent
			t.Fatalf("%q", title)
		}
	})
	t.Run("Given monitor on / When said in a chat / Then one line goes to the bound terminal and the Done of that acknowledgement is muted", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("monitor on", nil)
		want := []string{"【rex-lark 系统提示】用户已离开（monitor on），无需回复这条。之后每轮结束用 rex-lark reply 把结果摘要发到本群；需要用户决定的事也发飞书。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要。"}
		if got := f.h.sentLines(); len(got) != 1 || got[0] != want[0] {
			t.Fatalf("%q", got)
		}
		if texts := f.h.textsOf("rex"); len(texts) == 0 || !strings.HasSuffix(texts[len(texts)-1], "已通知 1 个终端。") {
			t.Fatalf("%q", texts)
		}
		f.handle("working", T10)
		f.handle("done", "2026-11-25T10:00:05.000000+08:00") // the agent acknowledging
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("the acknowledgement got a card")
		}
		f.handle("working", "2026-11-25T10:01:00.000000+08:00")
		f.handle("done", "2026-11-25T10:02:00.000000+08:00") // a real local turn afterwards
		f.tick(90)
		if f.h.lastCard().spec.Title != "✅ Done" {
			t.Fatalf("%q", f.h.lastCard().spec.Title)
		}
		f.emit("monitor off", nil)
		if on, _ := f.store.MonitorGet(context.Background()); on || len(f.h.sentLines()) != 1 { // coming back is silent
			t.Fatalf("monitor %v, sent %v", on, f.h.sentLines())
		}
	})
	t.Run("Given a config that turns the broadcast off / When monitor on is said in a chat / Then only the switch moves: no line goes to the terminal, and a local turn's Done is sent", func(t *testing.T) {
		f := setup(t, setupOptions{configOver: func(c *config.Config) { c.MonitorBroadcast = false }})
		f.emit("monitor on", nil)
		if on, _ := f.store.MonitorGet(context.Background()); !on || len(f.h.sentLines()) != 0 {
			t.Fatalf("monitor %v, sent %v", on, f.h.sentLines())
		}
		if texts := f.h.textsOf("rex"); len(texts) != 1 || !strings.HasSuffix(texts[0], "本地发起的轮次结束也会发 ✅ Done。") {
			t.Fatalf("%q", texts)
		}
		f.handle("working", T10)
		f.handle("done", "2026-11-25T10:00:05.000000+08:00") // a local turn
		f.tick(90)
		if f.h.lastCard().spec.Title != "✅ Done" {
			t.Fatalf("%q", f.h.lastCard().spec.Title)
		}
	})
	t.Run("Given a closed bound terminal / When monitor on is broadcast / Then it is skipped", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.cli.inspect = func(string) *rex.InspectResult { return nil }
		r, err := f.bridge.BroadcastMonitor(context.Background())
		if err != nil || len(r.Delivered) != 0 || !strings.Contains(r.Skipped[0], "已关闭") || len(f.h.sentLines()) != 0 {
			t.Fatalf("%+v %v %v", r, err, f.h.sentLines())
		}
	})
	t.Run("Given the default config / When a tab reports error / Then nothing is sent", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("error", T10)
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("error was announced")
		}
	})
	t.Run("Given a pending blocked / When working arrives inside the hold / Then the card is cancelled; a blocked that lasts is announced", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("blocked", T10)
		f.handle("working", "2026-11-25T10:00:00.300000+08:00")
		f.tick(90)
		logs := f.h.logLines()
		if len(f.h.cardsOf("rex")) != 0 || logs[len(logs)-1] != "[dd86d2] blocked 已解除（未满 0s），不通知" {
			t.Fatalf("%v %v", f.h.cardsOf("rex"), logs)
		}
		f.handle("blocked", "2026-11-25T10:00:02.000000+08:00")
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 1 {
			t.Fatal("the lasting blocked was not announced")
		}
	})
	t.Run("Given a pending blocked / When a resync says done / Then it is cancelled, and a resync's done is never sent", func(t *testing.T) {
		f := setup(t, setupOptions{monitored: true, configOver: func(c *config.Config) { c.BlockedHoldMS = 300 }})
		f.handle("blocked", T10)
		f.tick(100)
		f.handle("done", "2026-11-25T10:00:00.100000+08:00", "resync")
		f.tick(600)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("the resync's done was sent, or the blocked survived")
		}
		f.handle("done", "2026-11-25T10:00:01.000000+08:00")
		f.tick(90)
		if titles := f.h.cardTitles(); len(titles) != 1 || titles[0] != "✅ Done" {
			t.Fatalf("%v", titles)
		}
	})
	t.Run("Given a picker the user opens and closes / When it clears within the hold / Then it is not announced; a real wait is", func(t *testing.T) {
		f := setup(t, setupOptions{configOver: func(c *config.Config) { c.BlockedHoldMS = 400 }})
		picker := rex.Event{Type: "status", SessionID: testSession, BlockID: testBlock, Reason: "report", Record: rex.StatusRecord{State: "blocked", Kind: "question", App: "pi", Msg: "Select model profile:", UpdatedAt: T10}}
		f.bridge.Handle(context.Background(), picker)
		f.tick(150)
		f.handle("working", "2026-11-25T10:00:00.150000+08:00")
		f.tick(400)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("the picker was announced")
		}
		real := rex.Event{Type: "status", SessionID: testSession, BlockID: testBlock, Reason: "report", Record: rex.StatusRecord{State: "blocked", Kind: "question", App: "pi", Msg: "Fix the failing test?", UpdatedAt: "2026-11-25T10:00:01.000000+08:00"}}
		f.bridge.Handle(context.Background(), real)
		f.tick(150)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("announced before the hold")
		}
		f.tick(400)
		cards := f.h.cardsOf("rex")
		if len(cards) != 1 || !strings.Contains(strings.Join(cards[0].spec.Paragraphs, " "), "Fix the failing test?") {
			t.Fatalf("%+v", cards)
		}
	})
	t.Run("Given a pending done / When the record is removed / Then the done survives; the same status is not sent twice on resync", func(t *testing.T) {
		f := setup(t, setupOptions{monitored: true})
		f.handle("done", T10)
		f.bridge.Handle(context.Background(), rex.Event{Type: "removed", SessionID: testSession, BlockID: testBlock})
		f.tick(90)
		if titles := f.h.cardTitles(); len(titles) != 1 || titles[0] != "✅ Done" {
			t.Fatalf("%v", titles)
		}
		f.handle("done", T10, "resync")
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 1 {
			t.Fatal("sent twice")
		}
	})
	t.Run("Given a pending blocked / When the record is removed / Then it is cancelled: the agent exited before the card went out", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("blocked", T10)
		f.bridge.Handle(context.Background(), rex.Event{Type: "removed", SessionID: testSession, BlockID: testBlock})
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("the blocked was announced")
		}
	})
	t.Run("Given an unbound tab / When it reports / Then nothing is produced", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		f.handle("blocked", T10)
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("an unbound tab produced a card")
		}
	})
	t.Run("Given notifyBlockClosed / When a bound terminal exits / Then every channel is told and the binding is released", func(t *testing.T) {
		f := setup(t, setupOptions{configOver: func(c *config.Config) { c.NotifyBlockClosed = true }})
		ctx := context.Background()
		seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: "oc_two", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rlb-bridge-test")})
		f.bridge.Handle(ctx, rex.Event{Type: "closed", SessionID: testSession, BlockID: testBlock})
		left, _ := f.store.ListBindingsByBlock(ctx, testBlock)
		var chats []string
		for _, c := range f.h.cardsOf("rex") {
			chats = append(chats, c.chatID)
		}
		if len(left) != 0 || strings.Join(chats, ",") != "oc_test,oc_two" && strings.Join(chats, ",") != "oc_two,oc_test" {
			t.Fatalf("%v %v", left, chats)
		}
		if card := f.h.cardsOf("rex")[0]; card.spec.Title != "👋 终端已退出，绑定已解除" {
			t.Fatalf("%+v", card.spec)
		}
	})
}

// ---- inbound ----

func TestBridgeInbound(t *testing.T) {
	t.Run("Given a stream binding / When monitor on or off arrives / Then the switch and terminals are untouched", func(t *testing.T) {
		f := setup(t, setupOptions{})
		ctx := context.Background()
		seed(t, ctx, f.store, db.BindInput{Mode: "stream", Profile: "rex", ChatID: "oc_stream"})
		for _, on := range []bool{false, true} {
			if err := f.store.MonitorSet(ctx, on); err != nil {
				t.Fatal(err)
			}
			cmd := "monitor on"
			if on {
				cmd = "monitor off"
			}
			f.emit(cmd, func(m *lark.InboundMessage) { m.ChatID = "oc_stream" })
			if got, err := f.store.MonitorGet(ctx); err != nil || got != on || len(f.h.sentLines()) != 0 {
				t.Fatalf("monitor %v, sent %q: %v", got, f.h.sentLines(), err)
			}
		}
		want := "stream 绑定不连终端，没法在这里开关 monitor（去绑定了终端的群发，或在本机跑 rex-lark monitor on/off）。"
		if texts := f.h.textsOf("rex"); len(texts) != 2 || !strings.HasSuffix(texts[0], want) || !strings.HasSuffix(texts[1], want) {
			t.Fatalf("refusals: %v", texts)
		}
	})
	t.Run("Given a closed tab in another profile / When a chat enables monitor / Then only counts leave the machine", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: []string{"rex", altName}})
		seed(t, context.Background(), f.store, db.BindInput{Profile: altName, ChatID: "oc_other", BlockID: testBlock2, SessionID: testSession, Label: strPtr("other-tab")})
		inspect := f.cli.inspect
		f.cli.inspect = func(id string) *rex.InspectResult {
			if id == testBlock2 {
				return nil
			}
			return inspect(id)
		}
		f.emit("monitor on", nil)
		texts := f.h.textsOf("rex")
		if !textsInclude(texts, "已通知 1 个终端，跳过 1 个（详情见本机日志）。") || textsInclude(texts, "other-tab") || textsInclude(texts, rex.ShortID(testBlock2)) || !hasLog(f.h.logLines(), "other-tab") {
			t.Fatalf("replies %q, logs %q", texts, f.h.logLines())
		}
	})
	t.Run("Given any message in the bound group / When it arrives / Then it is injected with the Feishu prefix and acknowledged", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("@rex-mini 进展如何？", nil)
		if sent := f.h.sentLines(); len(sent) != 1 || !strings.HasPrefix(sent[0], "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）进展如何？") {
			t.Fatalf("%q", sent)
		}
		if r := f.h.reactionsOf("rex"); len(r) != 1 || r[0] != testChat+" om_user_1 OK" {
			t.Fatalf("%v", r)
		}
	})
	t.Run("Given a message with an image / When it arrives / Then the image is downloaded and its local path injected instead of the placeholder", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("看看这个", func(m *lark.InboundMessage) {
			m.MessageID = "om_img"
			m.Resources = []lark.Resource{{Type: "image", FileKey: "img_k"}}
		})
		if fetched := f.h.fetches(); len(fetched) != 1 || fetched[0].messageID != "om_img" || strings.Join(fetched[0].keys, ",") != "img_k" {
			t.Fatalf("%v", fetched)
		}
		if sent := f.h.sentLines(); len(sent) != 1 || !strings.HasPrefix(sent[0], "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）看看这个（附件 1 个：/tmp/inbox/om_img-1.png，用 read 查看）") {
			t.Fatalf("%q", sent)
		}
	})
	t.Run("Given a message that is only an image / When it arrives / Then what is injected still carries text", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("", func(m *lark.InboundMessage) {
			m.MessageID = "om_img2"
			m.Resources = []lark.Resource{{Type: "image", FileKey: "img_k"}}
		})
		if sent := f.h.sentLines(); len(sent) != 1 || !strings.HasPrefix(sent[0], "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）发了 1 个附件（附件 1 个：/tmp/inbox/om_img2-1.png，用 read 查看）") {
			t.Fatalf("%q", sent)
		}
	})
	t.Run("Given text with a mention, newlines and control characters / When it arrives / Then the terminal gets one clean line", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("@rex-mini  run the tests\n\nthen   report\x03", nil)
		if sent := f.h.sentLines(); sent[0] != "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）run the tests then report" {
			t.Fatalf("%q", sent)
		}
	})
	t.Run("Given an author's name / When the message arrives / Then it is part of the prefix, and a tab in it is typed as a space", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("hi", func(m *lark.InboundMessage) { m.AuthorName = "George" })
		f.emit("hello", func(m *lark.InboundMessage) { m.AuthorName = "George\tX" })
		sent := f.h.sentLines()
		if !strings.HasPrefix(sent[0], "【rex-lark 飞书投递·George】") || !strings.HasPrefix(sent[1], "【rex-lark 飞书投递·George X】（默认用 rex-lark reply 回复）hello") {
			t.Fatalf("%q", sent)
		}
	})
	t.Run("Given a chat that is not bound / When monitor, status or unbind are said / Then only bind and help are honoured, without side effects", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		f.emit("monitor on", nil)
		f.emit("status", nil)
		f.emit("unbind", nil)
		if on, _ := f.store.MonitorGet(context.Background()); on || len(f.h.sentLines()) != 0 {
			t.Fatalf("monitor %v sent %v", on, f.h.sentLines())
		}
		texts := f.h.textsOf("rex")
		if len(texts) != 3 || !strings.Contains(texts[0], "本群未绑定") {
			t.Fatalf("%q", texts)
		}
		f.emit("help", nil)
		if texts := f.h.textsOf("rex"); len(texts) != 4 || !strings.Contains(texts[3], "用法") {
			t.Fatalf("%q", texts)
		}
	})
	t.Run("Given messages from another chat or from the bot itself / When they arrive / Then they are ignored", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("hi", func(m *lark.InboundMessage) { m.ChatID = "oc_other" })
		f.emit("hi", func(m *lark.InboundMessage) { m.AuthorIsMe = true })
		if len(f.h.sentLines()) != 0 || len(f.h.reactionsOf("rex")) != 0 || !hasLog(f.h.logLines(), "来自未绑定的会话 oc_other") {
			t.Fatalf("%v %v", f.h.sentLines(), f.h.logLines())
		}
	})
	t.Run("Given a 7501 owner that is no longer the foreground process / When a message arrives / Then injection is refused and the chat is told", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.cli.process = func(string) *rex.ProcessInfo {
			return &rex.ProcessInfo{Foreground: &rex.ProcInfo{PID: 999, Name: "zsh", Cwd: testCWD}}
		}
		f.emit("rm -rf /", nil)
		texts := f.h.textsOf("rex")
		if len(f.h.sentLines()) != 0 || len(texts) != 1 || !strings.Contains(texts[0], "注入失败：agent 已退出，未注入") {
			t.Fatalf("%q %q", f.h.sentLines(), texts)
		}
	})
	t.Run("Given a terminal that has closed / When a message arrives for it / Then the chat is told and the binding forgotten", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.cli.inspect = func(string) *rex.InspectResult { return nil }
		f.emit("hi", nil)
		texts := f.h.textsOf("rex")
		if len(texts) != 1 || !strings.Contains(texts[0], "注入失败：终端已退出") {
			t.Fatalf("%q", texts)
		}
		if b, _ := f.store.BindingByChat(context.Background(), "rex", testChat); b != nil {
			t.Fatalf("the binding survived: %+v", b)
		}
	})
}

// ---- bind id flow ----

func TestBridgeBindFlow(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a home code / When another chat redeems it during inspection / Then only the first redemption commits", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, "rex", 0, true, f.now)
		if err != nil {
			t.Fatal(err)
		}
		inspect := f.cli.inspect
		f.cli.inspect = func(id string) *rex.InspectResult {
			f.cli.inspect = inspect
			f.emit("bind "+req.Code, func(m *lark.InboundMessage) { m.ChatID = "oc_first" })
			return inspect(id)
		}
		f.emit("bind "+req.Code, nil)
		rows, err := f.store.ListBindings(ctx)
		if err != nil || len(rows) != 1 || rows[0].ChatID != "oc_first" {
			t.Fatalf("bindings %+v, %v", rows, err)
		}
		if home, err := f.store.HomeGet(ctx, "rex", testBlock); err != nil || home != "oc_first" || !textsInclude(f.h.textsOf("rex"), "无效或已过期") {
			t.Fatalf("home %q, %v, replies %q", home, err, f.h.textsOf("rex"))
		}
	})
	t.Run("Given a live code / When it expires during inspection / Then it cannot bind", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, "rex", 100, false, f.now)
		if err != nil {
			t.Fatal(err)
		}
		inspect := f.cli.inspect
		f.cli.inspect = func(id string) *rex.InspectResult {
			f.now = req.ExpiresAt + 1
			return inspect(id)
		}
		f.emit("bind "+req.Code, nil)
		if rows, err := f.store.ListBindings(ctx); err != nil || len(rows) != 0 || !textsInclude(f.h.textsOf("rex"), "无效或已过期") {
			t.Fatalf("bindings %+v, %v, replies %q", rows, err, f.h.textsOf("rex"))
		}
	})
	t.Run("Given a home code / When writing home fails / Then both binding and code consumption roll back", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, "rex", 0, true, f.now)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.ExecContext(ctx, "CREATE TRIGGER refuse_home BEFORE INSERT ON settings WHEN NEW.key LIKE 'home:%' BEGIN SELECT RAISE(ABORT, 'busy'); END"); err != nil {
			t.Fatal(err)
		}
		f.emit("bind "+req.Code, nil)
		if rows, err := f.store.ListBindings(ctx); err != nil || len(rows) != 0 {
			t.Fatalf("bindings %+v, %v", rows, err)
		}
		if _, err := f.store.ExecContext(ctx, "DROP TRIGGER refuse_home"); err != nil {
			t.Fatal(err)
		}
		f.emit("bind "+req.Code, nil)
		if home, err := f.store.HomeGet(ctx, "rex", testBlock); err != nil || home != testChat {
			t.Fatalf("retry: %q, %v", home, err)
		}
	})
	t.Run("Given a code minted for the tab / When the chat says bind <code> / Then the chat is bound to that tab", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, profiles.DefaultProfile, 0, false, f.now)
		if err != nil || len(req.Code) != 6 || req.Path != testCWD || req.Label != "repo" {
			t.Fatalf("%+v %v", req, err)
		}
		f.emit("bind "+strings.ToLower(req.Code), nil)
		b, _ := f.store.BindingByChat(ctx, profiles.DefaultProfile, testChat)
		if b == nil || *b.BlockID != testBlock {
			t.Fatalf("%+v", b)
		}
		if texts := f.h.textsOf("rex"); len(texts) != 1 || !strings.Contains(texts[0], "✅ 已绑定 repo（终端 dd86d2）→ 本群。") {
			t.Fatalf("%q", texts)
		}
		if pending, _ := f.store.PendingBinds(ctx); len(pending) != 0 {
			t.Fatalf("%v", pending)
		}
	})
	t.Run("Given an unknown or expired code / When bind is said / Then it is rejected and nothing is bound", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		if err := f.store.PendingBindAdd(ctx, db.PendingBind{Code: "OLDSIX", Profile: "rex", Mode: "inject", BlockID: strPtr(testBlock), SessionID: strPtr(testSession), Path: testCWD, CreatedAt: f.now - 700_000, ExpiresAt: f.now - 60_000}); err != nil {
			t.Fatal(err)
		}
		f.emit("bind nope", nil)
		f.emit("bind OLDSIX", nil)
		if b, _ := f.store.BindingByChat(ctx, profiles.DefaultProfile, testChat); b != nil {
			t.Fatalf("bound: %+v", b)
		}
		if pending, _ := f.store.PendingBinds(ctx); len(pending) != 0 {
			t.Fatalf("the expired code survived: %v", pending)
		}
		texts := f.h.textsOf("rex")
		if len(texts) != 2 || !strings.Contains(texts[0], "无效或已过期") || !strings.Contains(texts[1], "无效或已过期") {
			t.Fatalf("%q", texts)
		}
	})
	t.Run("Given a card already queued for a terminal / When its chat says unbind / Then the card is dropped and the binding removed", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.handle("blocked", T10)
		f.emit("unbind", nil)
		f.tick(90)
		texts := f.h.textsOf("rex")
		if len(f.h.cardsOf("rex")) != 0 || len(texts) != 1 || !strings.Contains(texts[0], "已解除 rlb-bridge-test（终端 dd86d2）在 profile rex 的绑定") {
			t.Fatalf("%v %q", f.h.cardsOf("rex"), texts)
		}
		if b, _ := f.store.BindingByChat(ctx, "rex", testChat); b != nil {
			t.Fatalf("the binding survived: %+v", b)
		}
	})
	t.Run("Given a code whose tab has already exited / When it is redeemed / Then the chat's binding and home on the other tab stay", func(t *testing.T) {
		f := setup(t, setupOptions{})
		gone := false
		alive := f.cli.inspect
		f.cli.inspect = func(blockID string) *rex.InspectResult {
			if gone && blockID == testBlock2 {
				return nil
			}
			return alive(blockID)
		}
		f.store.HomeSet(ctx, "rex", testBlock, testChat)
		req, err := RequestBind(ctx, f.store, f.term, testBlock2, testSession, profiles.DefaultProfile, 0, false, f.now)
		if err != nil {
			t.Fatal(err)
		}
		gone = true
		f.emit("@rex-mini bind "+req.Code, nil)
		texts := f.h.textsOf("rex")
		if !strings.Contains(texts[len(texts)-1], "发起 bind 的终端已经退出") {
			t.Fatalf("%q", texts)
		}
		if b, _ := f.store.BindingByChat(ctx, "rex", testChat); b == nil || *b.BlockID != testBlock {
			t.Fatalf("%+v", b)
		}
		if home, _ := f.store.HomeGet(ctx, "rex", testBlock); home != testChat {
			t.Fatalf("home %q", home)
		}
		if p, _ := f.store.PendingBindGet(ctx, req.Code); p != nil {
			t.Fatalf("the code survived: %+v", p)
		}
	})
	t.Run("Given a label with markdown characters / When the bind reply is written / Then it is escaped, as it is everywhere else", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		if err := f.store.PendingBindAdd(ctx, db.PendingBind{Code: "AB2345", Profile: "rex", Mode: "inject", BlockID: strPtr(testBlock), SessionID: strPtr(testSession), Path: testCWD, Label: strPtr("a*b_c"), CreatedAt: f.now, ExpiresAt: f.now + 60_000}); err != nil {
			t.Fatal(err)
		}
		f.emit("@rex-mini bind AB2345", nil)
		if texts := f.h.textsOf("rex"); len(texts) != 1 || !strings.Contains(texts[0], "已绑定 a&#42;b&#95;c（终端 dd86d2）→ 本群") {
			t.Fatalf("%q", texts)
		}
	})
}

// ---- agent -> Feishu ----

func TestBridgeAgentSend(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a bound tab / When the agent replies / Then the text goes out as a top-level card in the bound group", func(t *testing.T) {
		f := setup(t, setupOptions{})
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "改好了 * sir", "reply", nil)
		if !r.OK || r.ChatID != testChat || r.Channel != testChat || r.Files == nil {
			t.Fatalf("%+v", r)
		}
		cards := f.h.cardsOf("rex")
		if len(cards) != 1 || cards[0].replyTo != "" || cards[0].spec.Title != "" || cards[0].spec.Paragraphs[0] != "改好了 * sir" || !strings.Contains(cards[0].spec.Footer, "rlb-bridge-test · shell-dd86d2 on rlb-test-host") {
			t.Fatalf("%+v", cards[0])
		}
	})
	t.Run("Given --file / When the agent replies / Then the card goes top-level and each file follows; bad paths are reported per file", func(t *testing.T) {
		f := setup(t, setupOptions{})
		dir := t.TempDir()
		png := writeTemp(t, dir, "shot.png", "png")
		pdf := writeTemp(t, dir, "paper.pdf", "pdf")
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "看图", "reply", []string{png, pdf})
		if !r.OK || len(r.Files.Sent) != 2 || len(r.Files.Failed) != 0 {
			t.Fatalf("%+v", r)
		}
		if cards := f.h.cardsOf("rex"); cards[0].replyTo != "" { // top-level, so the files stay adjacent
			t.Fatalf("%+v", cards[0])
		}
		files := f.h.filesOf("rex")
		if len(files) != 2 || files[0].path != png || files[1].path != pdf {
			t.Fatalf("%+v", files)
		}
		if r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "", "reply", []string{"/nope"}); r.OK {
			t.Fatalf("%+v", r)
		}
		r = f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "x", "reply", []string{png, png, png, png, png})
		if !r.OK || len(r.Files.Sent) != 4 || len(r.Files.Failed) != 1 || !strings.Contains(r.Files.Failed[0], "最多 4 个") {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a reply after an inbound message / When the agent answers / Then it nests under that message and the OK reaction goes; notify stays top-level", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("@rex-mini 进展如何？", nil)
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "快好了", "reply", nil)
		if !r.OK {
			t.Fatal(r.Reason)
		}
		cards := f.h.cardsOf("rex")
		if cards[len(cards)-1].replyTo != "om_user_1" {
			t.Fatalf("%+v", cards)
		}
		if u := f.h.unreactsOf("rex"); len(u) != 1 || u[0] != testChat+" om_user_1 OK" {
			t.Fatalf("%v", u)
		}
		f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "顺便说一句", "notify", nil)
		cards = f.h.cardsOf("rex")
		if cards[len(cards)-1].replyTo != "" || cards[len(cards)-1].spec.Title != "📢 通知" || len(f.h.unreactsOf("rex")) != 1 {
			t.Fatalf("%+v", cards[len(cards)-1])
		}
	})
	t.Run("Given a tab that is not bound / When the agent sends / Then it is refused", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		if r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "hello", "notify", nil); r.OK {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a released binding / When the agent replies later / Then the message a reply would have nested under is forgotten", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("hello", func(m *lark.InboundMessage) { m.MessageID = "om_old" })
		f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "unanswered so far", "notify", nil) // a notice does not consume the reply target
		f.bridge.ReleaseChat(ctx, profiles.DefaultProfile, testChat)
		seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: testChat, BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "later", "reply", nil)
		cards := f.h.cardsOf("rex")
		if cards[len(cards)-1].replyTo != "" {
			t.Fatalf("%+v", cards[len(cards)-1])
		}
	})
}

// ---- profiles: identity is a property of the binding ----

func TestBridgeProfiles(t *testing.T) {
	ctx := context.Background()
	both := []string{"rex", altName}
	t.Run("Given one chat bound under two identities / When a message arrives on one / Then it routes only to that identity's binding", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: both})
		seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: testChat, BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rex-tab")})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, BlockID: testBlock2, SessionID: testSession, Path: testCWD, Label: strPtr("alt-tab")})
		f.emitAs(altName, "给 alt 的话", func(m *lark.InboundMessage) { m.MessageID = "om_alt" })
		f.emit("给 rex 的话", func(m *lark.InboundMessage) { m.MessageID = "om_rex" })
		if inj := f.h.injectedBlocks(); len(inj) != 2 || inj[0] != testBlock2 || inj[1] != testBlock {
			t.Fatalf("%v", inj)
		}
		sent := f.h.sentLines()
		if len(sent) != 2 || !strings.Contains(sent[0], "给 alt 的话") || !strings.Contains(sent[1], "给 rex 的话") {
			t.Fatalf("%q", sent)
		}
		if r := f.h.reactionsOf(altName); len(r) != 1 || r[0] != testChat+" om_alt OK" {
			t.Fatalf("%v", r)
		}
		if r := f.h.reactionsOf("rex"); len(r) != 1 || r[0] != testChat+" om_rex OK" {
			t.Fatalf("%v", r)
		}
	})
	t.Run("Given a binding under alt / When the agent replies from its tab / Then it leaves through alt, under the question", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: both})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, BlockID: testBlock2, SessionID: testSession, Path: testCWD, Label: strPtr("alt-tab")})
		f.emitAs(altName, "问题", func(m *lark.InboundMessage) { m.MessageID = "om_alt_q" })
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock2}, "回答", "reply", nil)
		if !r.OK || len(f.h.cardsOf(altName)) != 1 || f.h.cardsOf(altName)[0].replyTo != "om_alt_q" || len(f.h.cardsOf("rex")) != 0 {
			t.Fatalf("%+v %v", r, f.h.cardsOf(altName))
		}
		if u := f.h.unreactsOf(altName); len(u) != 1 || u[0] != testChat+" om_alt_q OK" {
			t.Fatalf("%v", u)
		}
	})
	t.Run("Given a code minted for alt / When said to the rex bot / Then it is refused; said to the alt bot, it binds", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: both})
		req, err := RequestBind(ctx, f.store, f.term, testBlock2, testSession, altName, 0, false, f.now)
		if err != nil || req.Profile != altName {
			t.Fatalf("%+v %v", req, err)
		}
		f.emit("bind "+req.Code, nil)
		if b, _ := f.store.BindingByChat(ctx, "rex", testChat); b != nil {
			t.Fatalf("%+v", b)
		}
		if texts := f.h.textsOf("rex"); len(texts) != 1 || !strings.Contains(texts[0], "这个 bind id 属于 profile alt") {
			t.Fatalf("%q", texts)
		}
		f.emitAs(altName, "bind "+req.Code, nil)
		if b, _ := f.store.BindingByChat(ctx, altName, testChat); b == nil || *b.BlockID != testBlock2 {
			t.Fatalf("%+v", b)
		}
		if p, _ := f.store.PendingBindGet(ctx, req.Code); p != nil {
			t.Fatalf("the code survived: %+v", p)
		}
		if texts := f.h.textsOf(altName); !strings.Contains(texts[len(texts)-1], "已绑定 repo（终端 d86d2e）→ 本群") {
			t.Fatalf("%q", texts)
		}
	})
	t.Run("Given a tab already bound under another profile / When a code for it is redeemed / Then it is refused: one tab, one identity", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: both})
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, altName, 0, false, f.now)
		if err != nil {
			t.Fatal(err)
		}
		f.emitAs(altName, "bind "+req.Code, nil)
		if texts := f.h.textsOf(altName); len(texts) != 1 || !strings.Contains(texts[0], "已绑定为 profile rex") {
			t.Fatalf("%q", texts)
		}
		if b, _ := f.store.BindingByChat(ctx, altName, testChat); b != nil {
			t.Fatalf("%+v", b)
		}
		if p, _ := f.store.PendingBindGet(ctx, req.Code); p == nil {
			t.Fatal("the code was consumed by a refused bind")
		}
	})
	t.Run("Given one chat bound under two identities / When unbind is said to one / Then the other's binding stays", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: both})
		seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: testChat, BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rex-tab")})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, BlockID: testBlock2, SessionID: testSession, Path: testCWD, Label: strPtr("alt-tab")})
		f.emitAs(altName, "unbind", nil)
		if b, _ := f.store.BindingByChat(ctx, altName, testChat); b != nil {
			t.Fatalf("%+v", b)
		}
		if b, _ := f.store.BindingByChat(ctx, "rex", testChat); b == nil || *b.BlockID != testBlock {
			t.Fatalf("%+v", b)
		}
		if texts := f.h.textsOf(altName); !strings.Contains(texts[0], "在 profile alt 的绑定") {
			t.Fatalf("%q", texts)
		}
		f.emit("status", nil)
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[0], "本群绑定（rex）：") || !strings.Contains(texts[0], "rex-tab") {
			t.Fatalf("%q", texts)
		}
	})
	t.Run("Given a profile with no binding in this chat / When a message arrives on it / Then it is logged and nothing else happens", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: both})
		seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: testChat, BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rex-tab")})
		f.emitAs(altName, "有人对 alt 说话", nil)
		if len(f.h.injectedBlocks()) != 0 || len(f.h.cardsOf(altName)) != 0 || len(f.h.reactionsOf(altName)) != 0 || len(f.h.textsOf(altName)) != 0 {
			t.Fatalf("something happened")
		}
		if !hasLog(f.h.logLines(), "profile alt") || !hasLog(f.h.logLines(), "已忽略") {
			t.Fatalf("%q", f.h.logLines())
		}
	})
	t.Run("Given a profile with no binding in this chat / When status is said to it / Then the reply names that profile", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: both})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, BlockID: testBlock2, SessionID: testSession, Path: testCWD, Label: strPtr("alt-tab")})
		f.emit("monitor on", nil)
		if texts := f.h.textsOf("rex"); len(texts) != 1 || !strings.Contains(texts[0], "本群未绑定") {
			t.Fatalf("%q", texts)
		}
		f.emitAs(altName, "status", nil)
		if texts := f.h.textsOf(altName); len(texts) != 1 || !strings.Contains(texts[0], "本群绑定（alt）：") || !strings.Contains(texts[0], "alt-tab") {
			t.Fatalf("%q", texts)
		}
	})
	t.Run("Given a binding whose profile is not connected / When its tab reports or the agent replies / Then replies fail with a reason and cards are logged, not sent", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("alt-tab")})
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "回答", "reply", nil)
		if r.OK || !strings.Contains(r.Reason, "profile alt 未连接") {
			t.Fatalf("%+v", r)
		}
		f.handle("blocked", T10)
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 || !hasLog(f.h.logLines(), "profile alt 未连接") {
			t.Fatalf("%v %q", f.h.cardsOf("rex"), f.h.logLines())
		}
	})
}

func (f *fixture) emitAs(profile, text string, over func(*lark.InboundMessage)) {
	f.t.Helper()
	msg := &lark.InboundMessage{ChatID: testChat, MessageID: "om_user_1", ReplyTo: "om_user_1", Text: text}
	if over != nil {
		over(msg)
	}
	if err := f.h.emit(profile, msg); err != nil {
		f.t.Fatal(err)
	}
}
