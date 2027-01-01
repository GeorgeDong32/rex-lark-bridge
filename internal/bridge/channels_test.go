package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

func mustOK(t *testing.T, r SendResponse) SendResponse {
	t.Helper()
	if !r.OK {
		t.Fatalf("send refused: %s", r.Reason)
	}
	return r
}

func twoChannels(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	seed(t, ctx, store, db.BindInput{Profile: altName, ChatID: "oc_group", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
	seed(t, ctx, store, db.BindInput{Profile: altName, ChatID: "oc_dm", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
	if err := store.HomeSet(ctx, altName, testBlock, "oc_dm"); err != nil {
		t.Fatal(err)
	}
}

// ---- channels: one tab, several chats ----

func TestBridgeChannels(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a tab with two channels / When --chat names one / Then neither receives the stream send", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		file := writeTemp(t, t.TempDir(), "test.txt", "test")
		want := "chat oc_group 是终端绑定，不是 stream 绑定；在终端里直接 rex-lark reply 就行（多渠道加 --to）。"
		for _, kind := range []string{"reply", "notify"} {
			r := f.bridge.SendFromAgent(ctx, SendTarget{Profile: altName, ChatID: "oc_group"}, "test", kind, []string{file})
			if r.OK || r.Reason != want || len(f.h.cardsOf(altName)) != 0 || len(f.h.filesOf(altName)) != 0 {
				t.Fatalf("%s: %+v", kind, r)
			}
		}
	})
	t.Run("Given two channels / When sending to one and suppressing Done / Then only the destination name is fetched", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "oc_group"}, "test", "reply", nil))
		if r.Channel != "Group" || strings.Join(f.h.lookups(), ",") != "oc_group" {
			t.Fatalf("reply: %+v, lookups %v", r, f.h.lookups())
		}
		f.handle("done", T10)
		f.tick(90)
		if len(f.h.cardsOf(altName)) != 1 || len(f.h.lookups()) != 1 {
			t.Fatalf("suppressed Done: %v", f.h.lookups())
		}
	})
	t.Run("Given a tab with a home channel / When the agent sends / Then reply, notify and status cards go home by default; --to takes a chat id or home", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "a", "reply", nil)); r.ChatID != "oc_dm" {
			t.Fatalf("%+v", r)
		}
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "oc_group"}, "b", "reply", nil)); r.Channel != "Group" {
			t.Fatalf("%+v", r)
		}
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "home"}, "e", "notify", nil)); r.ChatID != "oc_dm" {
			t.Fatalf("%+v", r)
		}
		f.handle("blocked", T10)
		f.tick(90)
		cards := f.h.cardsOf(altName)
		if cards[len(cards)-1].chatID != "oc_dm" || !hasLog(f.h.logLines(), "alt/私聊") {
			t.Fatalf("%+v %q", cards, f.h.logLines())
		}
	})
	t.Run("Given two channels / When the agent replies without --to / Then it answers in the channel the latest message came from; notify goes home; a stale message falls back to home", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		f.emitAs(altName, "群里问", func(m *lark.InboundMessage) { m.ChatID, m.MessageID = "oc_group", "om_g1" })
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "答群里", "reply", nil)); r.ChatID != "oc_group" {
			t.Fatalf("%+v", r)
		}
		if cards := f.h.cardsOf(altName); cards[len(cards)-1].replyTo != "om_g1" {
			t.Fatalf("%+v", cards)
		}
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "公告", "notify", nil)); r.ChatID != "oc_dm" {
			t.Fatalf("%+v", r)
		}
		f.emitAs(altName, "私聊又问", func(m *lark.InboundMessage) { m.ChatID, m.MessageID = "oc_dm", "om_d1" })
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "答私聊", "reply", nil)); r.ChatID != "oc_dm" {
			t.Fatalf("%+v", r)
		}
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "oc_group"}, "群里问", "reply", nil)); r.ChatID != "oc_group" {
			t.Fatalf("%+v", r)
		}
		f.now += 31 * 60_000
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "太久没动静", "reply", nil)); r.ChatID != "oc_dm" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a --to that is not a chat id of this tab / When the agent sends / Then it is refused with the id list and nothing is sent", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "Group"}, "x", "reply", nil)
		if r.OK || !strings.Contains(r.Reason, "Group（oc_group）、私聊（主渠道）（oc_dm）") || len(f.h.cardsOf(altName)) != 0 {
			t.Fatalf("%+v %v", r, f.h.cardsOf(altName))
		}
	})
	t.Run("Given several channels and no home / When the agent replies / Then it is refused with the fix; cards go to the newest channel with a log line", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: "oc_group", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: "oc_dm", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "x", "reply", nil)
		if r.OK || !strings.Contains(r.Reason, "还没设主渠道") {
			t.Fatalf("%+v", r)
		}
		f.handle("blocked", T10)
		f.tick(90)
		var chats []string
		for _, c := range f.h.cardsOf(altName) {
			chats = append(chats, c.chatID)
		}
		if strings.Join(chats, ",") != "oc_dm" || !hasLog(f.h.logLines(), "发到最新绑定的渠道 私聊") {
			t.Fatalf("%v %q", chats, f.h.logLines())
		}
	})
	t.Run("Given a tab bound to several channels / When a message arrives in one of them / Then the injected line names the channel and the --to hint; a single-channel prefix is unchanged", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		f.emitAs(altName, "从群里来", func(m *lark.InboundMessage) { m.ChatID, m.AuthorName = "oc_group", "Ada" })
		f.emitAs(altName, "从私聊来", func(m *lark.InboundMessage) { m.ChatID = "oc_dm" })
		sent := f.h.sentLines()
		want := "【rex-lark 飞书投递·Ada·Group】（本终端绑了多个渠道：不带 --to 的 reply 回到最近一条消息的渠道，notify 发主渠道；--to <chat_id> 指定）（默认用 rex-lark reply 回复）从群里来"
		if len(sent) != 2 || sent[0] != want || !strings.HasPrefix(sent[1], "【rex-lark 飞书投递·私聊】（本终端绑了多个渠道") {
			t.Fatalf("%q", sent)
		}
		single := setup(t, setupOptions{})
		single.emit("只有一个渠道", nil)
		if sent := single.h.sentLines(); sent[0] != "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）只有一个渠道" {
			t.Fatalf("%q", sent)
		}
	})
	t.Run("Given `home` said in a chat / When said / Then it becomes the default; `bind --home` does the same on redemption", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		f.emitAs(altName, "home", func(m *lark.InboundMessage) { m.ChatID = "oc_group" })
		if home, _ := f.store.HomeGet(ctx, altName, testBlock); home != "oc_group" {
			t.Fatalf("home %q", home)
		}
		if texts := f.h.textsOf(altName); !strings.Contains(texts[len(texts)-1], "已把本群设为 tab（终端 dd86d2）的主渠道") {
			t.Fatalf("%q", texts)
		}
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "x", "reply", nil)); r.ChatID != "oc_group" {
			t.Fatalf("%+v", r)
		}
		f.emitAs(altName, "unbind", func(m *lark.InboundMessage) { m.ChatID = "oc_group" })
		req, err := RequestBind(ctx, f.store, f.term, testBlock2, testSession, altName, 60_000, true, f.now)
		if err != nil {
			t.Fatal(err)
		}
		f.emitAs(altName, "bind "+req.Code, func(m *lark.InboundMessage) { m.ChatID = "oc_group" })
		if home, _ := f.store.HomeGet(ctx, altName, testBlock2); home != "oc_group" {
			t.Fatalf("home %q", home)
		}
		if texts := f.h.textsOf(altName); !strings.Contains(texts[len(texts)-1], "并设为该终端的主渠道") {
			t.Fatalf("%q", texts)
		}
		if pending, _ := f.store.PendingBinds(ctx); len(pending) != 0 {
			t.Fatalf("%v", pending)
		}
	})
	t.Run("Given a home channel / When it is unbound / Then home is cleared and the remaining single channel becomes the default", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		twoChannels(t, ctx, f.store)
		f.emitAs(altName, "unbind", func(m *lark.InboundMessage) { m.ChatID = "oc_dm" })
		if home, _ := f.store.HomeGet(ctx, altName, testBlock); home != "" {
			t.Fatalf("home %q", home)
		}
		if left, _ := f.store.ListBindingsByBlock(ctx, testBlock); len(left) != 1 || left[0].ChatID != "oc_group" {
			t.Fatalf("%+v", left)
		}
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "x", "reply", nil)); r.ChatID != "oc_group" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a tab with several channels / When it closes / Then every channel is released and told", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}, configOver: func(c *config.Config) { c.NotifyBlockClosed = true }})
		twoChannels(t, ctx, f.store)
		f.bridge.Handle(ctx, rex.Event{Type: "closed", SessionID: testSession, BlockID: testBlock})
		if left, _ := f.store.ListBindingsByBlock(ctx, testBlock); len(left) != 0 {
			t.Fatalf("%+v", left)
		}
		if home, _ := f.store.HomeGet(ctx, altName, testBlock); home != "" {
			t.Fatalf("home %q", home)
		}
		var chats []string
		for _, c := range f.h.cardsOf(altName) {
			chats = append(chats, c.chatID)
		}
		if strings.Join(chats, ",") != "oc_group,oc_dm" && strings.Join(chats, ",") != "oc_dm,oc_group" {
			t.Fatalf("%v", chats)
		}
	})
	t.Run("Given a tab with one channel / When it is used / Then no label is looked up and the prefix stays plain", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.emit("hello", nil)
		r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "answer", "reply", nil))
		if r.ChatID != testChat || r.Channel != testChat {
			t.Fatalf("%+v", r)
		}
		f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock}, "notice", "notify", nil)
		f.handle("blocked", T10)
		f.tick(90)
		if sent := f.h.sentLines(); sent[0] != "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）hello" {
			t.Fatalf("%q", sent)
		}
		if lookups := f.h.lookups(); len(lookups) != 0 {
			t.Fatalf("labels looked up: %v", lookups)
		}
		if titles := f.h.cardTitles(); strings.Join(titles, "|") != "|📢 通知|⛔ blocked · permission" {
			t.Fatalf("%v", titles)
		}
	})
	t.Run("Given bound chats / When the bridge warms their names / Then it learns only theirs: an id is not a name, an unbound chat is forgotten", func(t *testing.T) {
		f := setup(t, setupOptions{})
		ctx := context.Background()
		f.bridge.WarmChatLabels(ctx)
		if labels := f.bridge.ChatLabels(); len(labels) != 0 { // this harness's chat has no name: the id is not remembered as one
			t.Fatalf("%v", labels)
		}
		f.h.setChatLabel(testChat, "Group")
		f.bridge.WarmChatLabels(ctx)
		eventually(t, "the name is learned", func() bool {
			labels := f.bridge.ChatLabels()
			return len(labels) == 1 && labels["rex:"+testChat] == "Group"
		})
		f.bridge.ReleaseChat(ctx, profiles.DefaultProfile, testChat)
		f.bridge.WarmChatLabels(ctx)
		eventually(t, "the unbound chat is forgotten", func() bool { return len(f.bridge.ChatLabels()) == 0 })
	})
	t.Run("Given several channels and a label lookup that fails / When addressing / Then the chat id stands in and addressing still works", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		f.h.mu.Lock()
		delete(f.h.chatLabels, "oc_group")
		f.h.mu.Unlock()
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: "oc_group", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		if r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "oc_group"}, "x", "reply", nil)); r.Channel != "oc_group" {
			t.Fatalf("%+v", r)
		}
		if r := f.bridge.SendFromAgent(ctx, SendTarget{BlockID: testBlock, To: "Group"}, "x", "reply", nil); r.OK {
			t.Fatalf("%+v", r)
		}
	})
}

// ---- a shared chat: a message that @-names one bot is that bot's alone ----

func TestBridgeSharedChat(t *testing.T) {
	ctx := context.Background()
	t.Run("Given one group with two of our bots / When a message @-names the other identity's bot / Then this side leaves it alone; naming a user or nobody reaches both", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: []string{"rex", altName}})
		f.h.botIDs["rex"], f.h.botIDs[altName] = "ou_rex", "ou_alt"
		f.bridge.BindInbound(ctx)
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, BlockID: testBlock2, SessionID: testSession, Path: testCWD, Label: strPtr("alt-tab")})
		mentions := []any{lark.NewObj("openId", "ou_alt", "name", "alt")}
		f.emit("@alt 查一下", func(m *lark.InboundMessage) { m.Mentions = mentions })
		f.emitAs(altName, "@alt 查一下", func(m *lark.InboundMessage) { m.Mentions, m.MessageID = mentions, "om_2" })
		f.emit("@alt bind 7BNSN2", func(m *lark.InboundMessage) { m.Mentions, m.MessageID = mentions, "om_3" })
		if inj := f.h.injectedBlocks(); len(inj) != 1 || inj[0] != testBlock2 {
			t.Fatalf("%v", inj)
		}
		if n := countLogs(f.h.logLines(), "@ 的是 alt"); n != 2 {
			t.Fatalf("%d logs about alt, %q", n, f.h.logLines())
		}
		users := []any{lark.NewObj("openId", "ou_user", "name", "someone")}
		f.emit("@someone 看看这个", func(m *lark.InboundMessage) { m.Mentions, m.MessageID = users, "om_4" })
		f.emitAs(altName, "@someone 看看这个", func(m *lark.InboundMessage) { m.Mentions, m.MessageID = users, "om_4" })
		if inj := f.h.injectedBlocks(); len(inj) != 3 || inj[1] != testBlock || inj[2] != testBlock2 {
			t.Fatalf("%v", inj)
		}
		if n := countLogs(f.h.logLines(), "已忽略"); n != 2 {
			t.Fatalf("%d ignored, %q", n, f.h.logLines())
		}
	})
}

func countLogs(logs []string, part string) int {
	n := 0
	for _, l := range logs {
		if strings.Contains(l, part) {
			n++
		}
	}
	return n
}

// ---- stream bindings: a process outside any tab serves a chat ----

// pump reads a listener's frames in the background until the listener closes.
func pump(t *testing.T, l *Listener) func() []InboundFrame {
	t.Helper()
	var mu sync.Mutex
	var frames []InboundFrame
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(l)
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024)
		for sc.Scan() {
			var f InboundFrame
			if json.Unmarshal(sc.Bytes(), &f) == nil {
				mu.Lock()
				frames = append(frames, f)
				mu.Unlock()
			}
		}
	}()
	t.Cleanup(func() { l.Close(); <-done })
	return func() []InboundFrame {
		mu.Lock()
		defer mu.Unlock()
		return append([]InboundFrame(nil), frames...)
	}
}

func frameIDs(frames []InboundFrame) string {
	out := make([]string, len(frames))
	for i, f := range frames {
		out[i] = f.Type + ":" + f.MessageID
	}
	return strings.Join(out, ",")
}

func TestBridgeStreams(t *testing.T) {
	ctx := context.Background()
	streamSeed := func(t *testing.T, ctx context.Context, store *Store) {
		seed(t, ctx, store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: testChat, Mode: "stream", Label: strPtr("daemon")})
	}
	t.Run("Given a stream binding and no listener / When a message arrives / Then it waits, reaches a late listener as frames, reacts only when delivered live, and never types into a tab", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		streamSeed(t, ctx, f.store)
		f.emit("第一行\n第二行", func(m *lark.InboundMessage) { m.MessageID = "om_s1" })
		if len(f.h.injectedBlocks()) != 0 || len(f.h.reactionsOf("rex")) != 0 {
			t.Fatalf("typed or reacted without a listener")
		}
		if st := f.bridge.StreamStatuses(); len(st) != 1 || st[0].ChatID != testChat || st[0].Label == nil || *st[0].Label != "daemon" || st[0].Listening || st[0].Buffered != 1 {
			t.Fatalf("%+v", st)
		}
		status, _, l := f.bridge.AttachListener(ctx, profiles.DefaultProfile, []string{testChat})
		if status != 200 {
			t.Fatalf("status %d", status)
		}
		frames := pump(t, l)
		eventually(t, "hello and the backlog", func() bool { return len(frames()) >= 2 })
		got := frames()
		if got[0].Type != "hello" || got[0].ChatID != testChat || got[0].Buffered != 1 || got[1].Type != "message" || got[1].MessageID != "om_s1" || got[1].Text != "第一行\n第二行" || len(got[1].Resources) != 0 {
			t.Fatalf("%+v", got)
		}
		eventually(t, "the buffered message's reaction", func() bool { return len(f.h.reactionsOf("rex")) == 1 })
		f.emit("live", func(m *lark.InboundMessage) { m.MessageID = "om_s2" })
		eventually(t, "the live frame", func() bool { return len(frames()) >= 3 })
		if got = frames(); got[2].Type != "message" || got[2].MessageID != "om_s2" || got[2].Text != "live" {
			t.Fatalf("%+v", got)
		}
		eventually(t, "both reactions", func() bool { return len(f.h.reactionsOf("rex")) == 2 })
		if r := f.h.reactionsOf("rex"); r[0] != testChat+" om_s1 OK" || r[1] != testChat+" om_s2 OK" {
			t.Fatalf("%v", r)
		}
		if len(f.h.injectedBlocks()) != 0 || len(f.h.lookups()) != 0 {
			t.Fatalf("typed into a tab or looked a label up")
		}
		if status, _, _ := f.bridge.AttachListener(ctx, profiles.DefaultProfile, []string{testChat}); status != 409 {
			t.Fatalf("a second listener got %d", status)
		}
		if status, _, _ := f.bridge.AttachListener(ctx, profiles.DefaultProfile, []string{"oc_none"}); status != 404 {
			t.Fatalf("an unknown chat got %d", status)
		}
		seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: "oc_tab", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		if status, message, _ := f.bridge.AttachListener(ctx, profiles.DefaultProfile, []string{testChat, "oc_tab"}); status != 400 || !strings.Contains(message, "oc_tab") {
			t.Fatalf("%d %q", status, message)
		}
	})
	t.Run("Given a message with two attachments, one of which fails to download / When it reaches a listener / Then that one is marked failed; the other keeps its key, name and path", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		streamSeed(t, ctx, f.store)
		f.h.fetchResources = func(_ string, refs []lark.ResourceRef) []lark.FetchedResource {
			return []lark.FetchedResource{{Path: "/tmp/inbox/om_s3-2-b.pdf", Kind: "file", FileKey: refs[1].FileKey, FileName: refs[1].FileName}}
		}
		a, b := "a.png", "b.pdf"
		f.emit("两个附件", func(m *lark.InboundMessage) {
			m.MessageID = "om_s3"
			m.Resources = []lark.Resource{{Type: "image", FileKey: "img_a", FileName: &a}, {Type: "file", FileKey: "file_b", FileName: &b}}
		})
		status, _, l := f.bridge.AttachListener(ctx, profiles.DefaultProfile, []string{testChat})
		if status != 200 {
			t.Fatalf("status %d", status)
		}
		frames := pump(t, l)
		eventually(t, "the message frame", func() bool { return len(frames()) >= 2 })
		res := frames()[1].Resources
		if len(res) != 2 || res[0].Error != "下载失败" || res[0].FileKey != "img_a" || res[0].FileName == nil || res[0].Path != "" ||
			res[1].FileKey != "file_b" || res[1].Path != "/tmp/inbox/om_s3-2-b.pdf" || res[1].FileName == nil || *res[1].FileName != "b.pdf" || res[1].Error != "" {
			t.Fatalf("%+v", res)
		}
	})
	t.Run("Given a stream binding under alt / When the agent replies --chat / Then it goes as alt, nested under the latest frame, with a stream footer; unbind ends the listener", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
		seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, Mode: "stream", Label: strPtr("daemon")})
		status, _, l := f.bridge.AttachListener(ctx, altName, []string{testChat})
		if status != 200 {
			t.Fatalf("status %d", status)
		}
		frames := pump(t, l)
		f.emitAs(altName, "问", func(m *lark.InboundMessage) { m.MessageID = "om_q" })
		eventually(t, "the question", func() bool { return len(frames()) >= 2 })
		r := mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{Profile: altName, ChatID: testChat}, "答", "reply", nil))
		if r.ChatID != testChat || r.Channel != "daemon" {
			t.Fatalf("%+v", r)
		}
		cards := f.h.cardsOf(altName)
		card := cards[len(cards)-1]
		if card.chatID != testChat || card.replyTo != "om_q" || !strings.Contains(card.spec.Footer, "daemon") || !strings.Contains(card.spec.Footer, "stream-") {
			t.Fatalf("%+v", card)
		}
		if u := f.h.unreactsOf(altName); len(u) != 1 || u[0] != testChat+" om_q OK" {
			t.Fatalf("%v", u)
		}
		if r := f.bridge.SendFromAgent(ctx, SendTarget{ChatID: "oc_none", Profile: altName}, "x", "reply", nil); r.OK {
			t.Fatalf("%+v", r)
		}
		if r := f.bridge.SendFromAgent(ctx, SendTarget{ChatID: testChat, Profile: profiles.DefaultProfile}, "x", "reply", nil); r.OK || !strings.Contains(r.Reason, "没有 chat") {
			t.Fatalf("%+v", r)
		}
		if r := f.bridge.ReleaseChat(ctx, altName, testChat); !r.OK || r.ChatID != testChat {
			t.Fatalf("%+v", r)
		}
		eventually(t, "the end frame", func() bool {
			fr := frames()
			return len(fr) > 0 && fr[len(fr)-1].Type == "end"
		})
		fr := frames()
		if last := fr[len(fr)-1]; last.ChatID != testChat || last.Reason != "unbind" {
			t.Fatalf("%+v", last)
		}
		if b, _ := f.store.BindingByChat(ctx, altName, testChat); b != nil {
			t.Fatalf("%+v", b)
		}
	})
	t.Run("Given a chat bound to a terminal / When a stream code is redeemed / Then it is refused; where the binding is a stream, home means nothing and the code redeems with the listen instructions", func(t *testing.T) {
		f := setup(t, setupOptions{})
		if err := f.store.PendingBindAdd(ctx, db.PendingBind{Code: "STRM01", Profile: profiles.DefaultProfile, Mode: "stream", Path: "", Label: strPtr("daemon"), CreatedAt: f.now, ExpiresAt: f.now + 60_000}); err != nil {
			t.Fatal(err)
		}
		f.emit("bind STRM01", func(m *lark.InboundMessage) { m.MessageID = "om_c1" })
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[len(texts)-1], "本群已绑定为终端绑定") {
			t.Fatalf("%q", texts)
		}
		if p, _ := f.store.PendingBindGet(ctx, "STRM01"); p == nil {
			t.Fatal("the refused code was consumed")
		}
		req, err := RequestBind(ctx, f.store, f.term, testBlock, testSession, profiles.DefaultProfile, 0, false, f.now)
		if err != nil {
			t.Fatal(err)
		}
		f.store.RemoveBinding(ctx, profiles.DefaultProfile, testChat)
		seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: testChat, Mode: "stream", Label: strPtr("daemon")})
		f.emit("bind "+req.Code, func(m *lark.InboundMessage) { m.MessageID = "om_c2" })
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[len(texts)-1], "本群已绑定为 stream 绑定") {
			t.Fatalf("%q", texts)
		}
		f.emit("home", func(m *lark.InboundMessage) { m.MessageID = "om_c3" })
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[len(texts)-1], "stream 绑定只有一个渠道") {
			t.Fatalf("%q", texts)
		}
		f.emit("status", func(m *lark.InboundMessage) { m.MessageID = "om_c4" })
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[len(texts)-1], "→ daemon：stream · 无监听者") {
			t.Fatalf("%q", texts)
		}
		f.emit("bind STRM01", func(m *lark.InboundMessage) { m.MessageID = "om_c5" })
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[len(texts)-1], "listen --chat "+testChat) {
			t.Fatalf("%q", texts)
		}
		if b, _ := f.store.BindingByChat(ctx, profiles.DefaultProfile, testChat); b == nil || !b.IsStream() || *b.Label != "daemon" {
			t.Fatalf("%+v", b)
		}
		if len(f.h.injectedBlocks()) != 0 {
			t.Fatal("a stream binding typed into a tab")
		}
	})
	t.Run("Given a stream binding / When status is printed / Then it lists the binding with its listener state", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		streamSeed(t, ctx, f.store)
		statusOf := func() string {
			return LocalStatus(ctx, f.store, LocalStatusExtra{Streams: f.bridge.StreamStatuses()}, f.now)
		}
		if s := statusOf(); !strings.Contains(s, testChat+" → daemon：stream · 无监听者") {
			t.Fatalf("%q", s)
		}
		_, _, l := f.bridge.AttachListener(ctx, profiles.DefaultProfile, []string{testChat})
		defer l.Close()
		if s := statusOf(); !strings.Contains(s, testChat+" → daemon：stream · 监听中") {
			t.Fatalf("%q", s)
		}
	})
}

// ---- one tab, several chats ----

func TestBridgeSharedTab(t *testing.T) {
	ctx := context.Background()
	t.Run("Given no attachments / When text arrives by either mode / Then no inbox scan is requested", func(t *testing.T) {
		inbox := &inboxRecorder{}
		f := setup(t, setupOptions{inbox: inbox})
		seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: "oc_stream", Mode: "stream"})
		f.emit("hello", nil)
		f.emit("hello", func(m *lark.InboundMessage) { m.ChatID = "oc_stream" })
		if len(inbox.calls) != 0 {
			t.Fatalf("sweeper calls: %v", inbox.calls)
		}
	})
	t.Run("Given one tab bound to two chats / When monitor on is said and the stream connects / Then the line goes in once and the tab is resynced once", func(t *testing.T) {
		f := setup(t, setupOptions{})
		seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: "oc_two", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rlb-bridge-test")})
		f.bridge.Handle(ctx, rex.Event{Type: "connected"})
		if n := f.cli.statusesOf(testBlock); n != 1 {
			t.Fatalf("asked %d times", n)
		}
		f.emit("monitor on", nil)
		if sent := f.h.sentLines(); len(sent) != 1 {
			t.Fatalf("%q", sent)
		}
		if texts := f.h.textsOf("rex"); !strings.Contains(texts[len(texts)-1], "已通知 1 个终端") {
			t.Fatalf("%q", texts)
		}
	})
	t.Run("Given a card in flight / When a new status lands while it is posted / Then it is not overwritten by the card's own state; the log names the channel", func(t *testing.T) {
		f := setup(t, setupOptions{})
		seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: "oc_two", BlockID: testBlock, SessionID: testSession, Path: testCWD, Label: strPtr("rlb-bridge-test")})
		if _, err := f.store.ExecContext(ctx, "UPDATE bindings SET bound_at = bound_at + 1000 WHERE chat_id = 'oc_two'"); err != nil { // the newest binding: what byBlock returns
			t.Fatal(err)
		}
		f.store.HomeSet(ctx, profiles.DefaultProfile, testBlock, testChat)
		var once sync.Once
		f.h.wrapPostCard = func(post func() error) error {
			once.Do(func() { f.handle("working", "2026-11-25T10:00:03.000000+08:00") }) // the user answers the dialog while the blocked card is being posted
			return post()
		}
		f.handle("blocked", T10)
		f.tick(120)
		cards := f.h.cardsOf("rex")
		if len(cards) != 1 || cards[0].chatID != testChat {
			t.Fatalf("%+v", cards)
		}
		st, _ := f.store.BlockStateGet(ctx, testBlock)
		if st == nil || st.LastState == nil || *st.LastState != "working" || st.LastStatusAt == nil || *st.LastStatusAt != "2026-11-25T10:00:03.000000+08:00" || st.LastNotifiedAt == nil || *st.LastNotifiedAt != T10 {
			t.Fatalf("%+v", st)
		}
		if !hasLog(f.h.logLines(), "已发送 blocked → "+testChat) {
			t.Fatalf("%q", f.h.logLines())
		}
	})
	t.Run("Given a download that finished / When the bridge runs and stops / Then the sweeper is asked for a sweep, and stopped with the bridge", func(t *testing.T) {
		inbox := &inboxRecorder{}
		f := setup(t, setupOptions{inbox: inbox})
		f.h.fetchResources = func(string, []lark.ResourceRef) []lark.FetchedResource {
			return []lark.FetchedResource{{Path: "/tmp/inbox/om_a-1-a.png", Kind: "image", FileKey: "img_a"}}
		}
		f.emit("see the picture", func(m *lark.InboundMessage) {
			m.MessageID = "om_a"
			m.Resources = []lark.Resource{{Type: "image", FileKey: "img_a"}}
		})
		if calls := inbox.calls; strings.Join(calls, ",") != "trigger" {
			t.Fatalf("%v", calls)
		}
		f.bridge.Stop()
		if calls := inbox.calls; strings.Join(calls, ",") != "trigger,stop" {
			t.Fatalf("%v", calls)
		}
	})
	t.Run("Given an injection waiting for its Enter to land / When the tab's status event arrives / Then that is the answer: no second Enter", func(t *testing.T) {
		f := setup(t, setupOptions{})
		var typed []string
		f.cli.send = func(_, text string) {
			typed = append(typed, text)
			f.h.mu.Lock()
			f.h.sent = append(f.h.sent, text)
			f.h.mu.Unlock()
		}
		f.cli.capture = func(string) (string, error) { // as far as the screen is concerned the draft never leaves
			last := ""
			if len(typed) > 0 {
				last = typed[len(typed)-1]
			}
			return "❯ " + last, nil
		}
		f.cli.sendKey = func(_, key string) {
			f.h.mu.Lock()
			f.h.keys = append(f.h.keys, key)
			f.h.mu.Unlock()
			f.handle("working", "2026-11-25T10:02:00.000000+08:00")
		}
		f.emit("hello", nil)
		if sent := f.h.sentLines(); len(sent) != 1 || sent[0] != "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）hello" {
			t.Fatalf("%q", sent)
		}
		if keys := f.h.keysPressed(); strings.Join(keys, ",") != "enter" {
			t.Fatalf("%v", keys)
		}
	})
}

// ---- watchdog ----

func TestBridgeWatchdog(t *testing.T) {
	t.Run("Given three looks in a row without the default identity's connection / When the watchdog looks / Then the bridge is told to stop; a secondary identity alone never does; a good look starts the count over", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: []string{"rex", altName, "plain"}, reportHealth: []string{"rex", altName}})
		down := map[string]bool{}
		f.h.health = map[string]lark.TransportHealth{}
		health := func() {
			f.h.mu.Lock()
			for _, p := range []string{"rex", altName} {
				f.h.health[p] = lark.TransportHealth{Connected: !down[p]}
			}
			f.h.mu.Unlock()
		}
		health()
		if armed := f.timers.armed(); len(armed) != 1 {
			t.Fatalf("%v", armed)
		}
		look := func() { health(); f.timers.fire(0, 0) }
		look()
		if len(f.fatal) != 0 {
			t.Fatalf("%v", f.fatal)
		}
		down[altName] = true
		for i := 0; i < 5; i++ {
			look()
		}
		if len(f.fatal) != 0 { // rex is up: the bridge stays
			t.Fatalf("%v", f.fatal)
		}
		if n := countLogs(f.h.logLines(), "飞书连接（alt）"); n != 3 { // said on each of the first three looks, then not on every one
			t.Fatalf("%d lines about alt: %q", n, f.h.logLines())
		}
		down[altName] = false
		look() // a good look starts the count over
		down["rex"] = true
		look()
		look()
		logs := f.h.logLines()
		if len(f.fatal) != 0 || logs[len(logs)-1] != "飞书连接（rex）未就绪，第 2 次检查" {
			t.Fatalf("%v %q", f.fatal, logs)
		}
		look()
		if strings.Join(f.fatal, "|") != "飞书连接（rex）连续 3 次检查未就绪，退出交由 launchd 拉起" {
			t.Fatalf("%v", f.fatal)
		}
		look()
		if len(f.fatal) != 1 { // said once, not on every look after
			t.Fatalf("%v", f.fatal)
		}
		h := f.bridge.TransportHealth()
		if len(h) != 2 || h["rex"].Connected || !h[altName].Connected { // plain has no connection of its own
			t.Fatalf("%+v", h)
		}
		if hasLog(f.h.logLines(), "看门狗检查失败") {
			t.Fatalf("%q", f.h.logLines())
		}
		f.bridge.Stop()
		if armed := f.timers.armed(); len(armed) != 0 {
			t.Fatalf("%v", armed)
		}
	})
	t.Run("Given a connection still missing / When the looks go on / Then it is spoken of every quarter of an hour after the third look", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: []string{"rex", altName}, reportHealth: []string{altName}})
		f.h.health = map[string]lark.TransportHealth{altName: {}}
		for i := 0; i < 17; i++ {
			f.timers.fire(0, 0)
		}
		if n := countLogs(f.h.logLines(), "飞书连接（alt）"); n != 3 { // said on each of the first three looks
			t.Fatalf("%d lines: %q", n, f.h.logLines())
		}
	})
	t.Run("Given no default identity to vouch for the bridge / When every reported connection is missing for three looks / Then that is the bridge's end", func(t *testing.T) {
		f := setup(t, setupOptions{profiles: []string{altName}, reportHealth: []string{altName}})
		f.h.health = map[string]lark.TransportHealth{altName: {}}
		for i := 0; i < 3; i++ {
			f.timers.fire(0, 0)
		}
		if len(f.fatal) != 1 || !strings.Contains(f.fatal[0], "飞书连接（alt）") {
			t.Fatalf("%v", f.fatal)
		}
	})
	t.Run("Given a look that comes back more than two minutes late / When the watchdog notices / Then the Mac slept: the bound tabs are reconciled", func(t *testing.T) {
		f := setup(t, setupOptions{})
		reconciled := map[string]int{}
		status := f.cli.status
		f.cli.status = func(blockID string) *rex.ProgramStatus {
			f.cli.mu.Lock()
			reconciled[blockID]++
			f.cli.mu.Unlock()
			return status(blockID)
		}
		f.timers.fire(0, 0)
		if len(reconciled) != 0 { // the watchdog itself does not reconcile on its first look
			t.Fatalf("%v", reconciled)
		}
		f.timers.fire(0, 11*60_000) // the laptop's lid was closed across twelve looks
		if !hasLog(f.h.logLines(), "时钟跳了 720 秒，按休眠唤醒处理：对账绑定终端") {
			t.Fatalf("%q", f.h.logLines())
		}
		eventually(t, "the resync", func() bool {
			f.cli.mu.Lock()
			defer f.cli.mu.Unlock()
			return reconciled[testBlock] == 1
		})
	})
	t.Run("Given the Rex event stream / When it comes and goes / Then that is on record for status", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		ctx := context.Background()
		if f.bridge.RexEventsConnected() {
			t.Fatal("up before anything was heard")
		}
		f.bridge.Handle(ctx, rex.Event{Type: "connected"})
		if !f.bridge.RexEventsConnected() {
			t.Fatal("not up after connected")
		}
		f.bridge.Handle(ctx, rex.Event{Type: "disconnected"})
		if f.bridge.RexEventsConnected() {
			t.Fatal("still up after disconnected")
		}
	})
}

// ---- outbox ----

func TestBridgeOutbox(t *testing.T) {
	ctx := context.Background()
	t.Run("Given two due cards / When the same chat rebinds during the first retry in the same millisecond / Then the second is discarded", func(t *testing.T) {
		f := setup(t, setupOptions{})
		for range 2 {
			if _, err := f.store.OutboxAdd(ctx, db.OutboxItem{Profile: "rex", ChatID: testChat, BlockID: strPtr(testBlock), Spec: json.RawMessage("{}")}, f.now); err != nil {
				t.Fatal(err)
			}
		}
		f.h.postCardErr = func(_ string, n int) error {
			if n == 1 {
				mustOK(t, f.bridge.ReleaseChat(ctx, "rex", testChat))
				seed(t, ctx, f.store, db.BindInput{Profile: "rex", ChatID: testChat, BlockID: testBlock, SessionID: testSession})
				if _, err := f.store.ExecContext(ctx, "UPDATE bindings SET bound_at = ?", f.now); err != nil {
					t.Fatal(err)
				}
			}
			return nil
		}
		f.bridge.flushOutbox()
		if n := len(f.h.cardsOf("rex")); n != 1 {
			t.Fatalf("sent %d cards", n)
		}
	})
	t.Run("Given a card in flight / When its chat is released before the post fails / Then the old card is not queued again", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.h.postCardErr = func(string, int) error {
			mustOK(t, f.bridge.ReleaseChat(ctx, "rex", testChat))
			return errors.New("offline")
		}
		f.handle("blocked", T10)
		f.tick(90)
		if n, err := f.store.OutboxPending(ctx); err != nil || n != 0 {
			t.Fatalf("pending %d, %v", n, err)
		}
	})
	t.Run("Given an in-flight retry / When its binding is released and the row ID reused / Then the new card stays queued", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.h.postCardErr = func(string, int) error { return errors.New("offline") }
		f.handle("blocked", T10)
		f.tick(90)
		f.h.postCardErr = func(string, int) error {
			mustOK(t, f.bridge.ReleaseChat(ctx, "rex", testChat))
			if _, err := f.store.OutboxAdd(ctx, db.OutboxItem{Profile: "rex", ChatID: "oc_other", Spec: json.RawMessage("{}")}, f.now); err != nil {
				t.Fatal(err)
			}
			return nil
		}
		f.tick(OutboxRetryMS)
		if due, err := f.store.OutboxDue(ctx, f.now); err != nil || len(due) != 1 || due[0].ChatID != "oc_other" {
			t.Fatalf("due %+v, %v", due, err)
		}
	})
	for _, action := range []string{"unbind", "rebind"} {
		t.Run("Given a failed status card / When the chat changes via "+action+" / Then only its pending cards are discarded", func(t *testing.T) {
			f := setup(t, setupOptions{})
			f.h.postCardErr = func(string, int) error { return errors.New("offline") }
			f.handle("blocked", T10)
			f.tick(90)
			if n, err := f.store.OutboxPending(ctx); err != nil || n != 1 {
				t.Fatalf("before: %d, %v", n, err)
			}
			if _, err := f.store.OutboxAdd(ctx, db.OutboxItem{Profile: altName, ChatID: testChat, Spec: json.RawMessage("{}")}, f.now); err != nil {
				t.Fatal(err)
			}
			if action == "unbind" {
				mustOK(t, f.bridge.ReleaseChat(ctx, "rex", testChat))
			} else if r, err := f.store.Bind(ctx, db.BindInput{Profile: "rex", ChatID: testChat, BlockID: testBlock2, SessionID: testSession}); err != nil || !r.OK {
				t.Fatalf("%+v %v", r, err)
			}
			due, err := f.store.OutboxDue(ctx, f.now)
			if err != nil || len(due) != 1 || due[0].Profile != altName {
				t.Errorf("after: %+v, %v", due, err)
			}
			f.h.postCardErr = nil
			f.tick(OutboxRetryMS)
			if cards := f.h.cardsOf("rex"); len(cards) != 0 {
				t.Fatalf("sent after %s: %+v", action, cards)
			}
		})
	}
	t.Run("Given stale cards from an earlier run / When retrying / Then the chat, block and binding age must still match", func(t *testing.T) {
		f := setup(t, setupOptions{})
		if _, err := f.store.ExecContext(ctx, "UPDATE bindings SET bound_at = ?", f.now); err != nil {
			t.Fatal(err)
		}
		for _, item := range []db.OutboxItem{
			{ChatID: "oc_gone", BlockID: strPtr(testBlock), CreatedAt: f.now},
			{ChatID: testChat, BlockID: strPtr(testBlock2), CreatedAt: f.now},
			{ChatID: testChat, BlockID: strPtr(testBlock), CreatedAt: f.now - 1},
		} {
			item.Profile, item.Spec = "rex", json.RawMessage("{}")
			if _, err := f.store.OutboxAdd(ctx, item, item.CreatedAt); err != nil {
				t.Fatal(err)
			}
		}
		f.bridge.flushOutbox()
		if n, err := f.store.OutboxPending(ctx); err != nil || n != 0 || len(f.h.cardsOf("rex")) != 0 {
			t.Fatalf("pending %d, %v, sent %+v", n, err, f.h.cardsOf("rex"))
		}
	})
	t.Run("Given a blocked card Feishu could not take / When the next round comes / Then it is kept and sent then, and the state is marked notified only then", func(t *testing.T) {
		f := setup(t, setupOptions{})
		refuse := true
		f.h.postCardErr = func(string, int) error {
			if refuse {
				refuse = false
				return errors.New("boom")
			}
			return nil
		}
		f.handle("blocked", T10)
		f.tick(90)
		if len(f.h.cardsOf("rex")) != 0 {
			t.Fatal("the card went out")
		}
		if st, _ := f.store.BlockStateGet(ctx, testBlock); st == nil || st.LastNotifiedAt != nil {
			t.Fatalf("marked notified too early: %+v", st)
		}
		if !hasLog(f.h.logLines(), "卡片未发出，已排队补发：boom") {
			t.Fatalf("%q", f.h.logLines())
		}
		if pending, _ := f.store.OutboxPending(ctx); pending != 1 {
			t.Fatalf("%d pending", pending)
		}
		if armed := f.timers.armed(); len(armed) != 2 { // the watchdog and the round
			t.Fatalf("%v", armed)
		}
		f.tick(OutboxRetryMS)
		cards := f.h.cardsOf("rex")
		if len(cards) != 1 || cards[0].spec.Title != "⛔ blocked · permission" {
			t.Fatalf("%+v", cards)
		}
		if st, _ := f.store.BlockStateGet(ctx, testBlock); st.LastNotifiedAt == nil || *st.LastNotifiedAt != T10 {
			t.Fatalf("%+v", st)
		}
		if pending, _ := f.store.OutboxPending(ctx); pending != 0 {
			t.Fatalf("%d still pending", pending)
		}
		if armed := f.timers.armed(); len(armed) != 1 { // only the watchdog is left
			t.Fatalf("%v", armed)
		}
		if !hasLog(f.h.logLines(), "（补发）") {
			t.Fatalf("%q", f.h.logLines())
		}
	})
	t.Run("Given cards kept by an earlier run / When the bridge starts / Then they get their round: one Feishu refuses again waits for the round after, one that outlived its half hour is given up with a log line", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.bridge.Stop()
		f.timers.queue = nil
		kept := []struct {
			chatID string
			para   string
			ageMS  int64
		}{{"oc_test", "kept first", 20 * 60_000}, {"oc_test", "kept second", 25 * 60_000}, {"oc_old", "kept too long", 31 * 60_000}}
		for _, k := range kept {
			spec, _ := json.Marshal(lark.CardSpec{Paragraphs: []string{k.para}})
			f.store.OutboxAdd(ctx, db.OutboxItem{Profile: "rex", ChatID: k.chatID, Spec: spec, Log: "已发送 blocked → " + k.chatID, UpdatedAt: strPtr(T10)}, f.now-k.ageMS)
		}
		refuseNext := true
		f.h.postCardErr = func(string, int) error {
			if refuseNext {
				refuseNext = false
				return errors.New("still down")
			}
			return nil
		}
		bridge2 := New(Deps{DB: f.store, Config: f.cfg, CLI: f.cli, Transports: map[string]Transport{"rex": &fakeTransport{h: f.h, profile: "rex"}}, Log: f.h.log, Now: func() int64 { return f.now }, Timers: f.timers.timers()})
		defer bridge2.Stop()
		if armed := f.timers.armed(); len(armed) != 2 { // the watchdog and the round
			t.Fatalf("%v", armed)
		}
		f.tick(OutboxRetryMS)
		var paras []string
		for _, c := range f.h.cardsOf("rex") {
			paras = append(paras, c.spec.Paragraphs[0])
		}
		if strings.Join(paras, "|") != "kept second" { // the round's very first try is the one Feishu refuses
			t.Fatalf("%v", paras)
		}
		if !hasLog(f.h.logLines(), "已放弃补发：超过 30 分钟的卡片 1 张") || !hasLog(f.h.logLines(), "补发未成功（第 1 次）：still down") || !hasLog(f.h.logLines(), "（补发）") {
			t.Fatalf("%q", f.h.logLines())
		}
		f.tick(OutboxRetryMS)
		paras = nil
		for _, c := range f.h.cardsOf("rex") {
			paras = append(paras, c.spec.Paragraphs[0])
		}
		if strings.Join(paras, "|") != "kept second|kept first" {
			t.Fatalf("%v", paras)
		}
		if pending, _ := f.store.OutboxPending(ctx); pending != 0 {
			t.Fatalf("%d still pending", pending)
		}
	})
	t.Run("Given a Done card Feishu could not take / When it fails / Then it is not kept: a Done arriving an hour late is noise", func(t *testing.T) {
		f := setup(t, setupOptions{monitored: true})
		f.h.postCardErr = func(string, int) error { return errors.New("boom") }
		f.handle("done", T10)
		f.tick(90)
		if pending, _ := f.store.OutboxPending(ctx); pending != 0 || len(f.timers.armed()) != 1 {
			t.Fatalf("%d pending, %v", pending, f.timers.armed())
		}
	})
	t.Run("Given a round waiting / When the bridge stops / Then the round is cancelled and the cards stay for the next start", func(t *testing.T) {
		f := setup(t, setupOptions{})
		f.h.postCardErr = func(string, int) error { return errors.New("boom") }
		f.handle("blocked", T10)
		f.tick(90)
		f.bridge.Stop()
		if armed := f.timers.armed(); len(armed) != 0 {
			t.Fatalf("%v", armed)
		}
		if pending, _ := f.store.OutboxPending(ctx); pending != 1 {
			t.Fatalf("%d pending", pending)
		}
	})
}

// ---- asking Rex five things at a time, and remembering a tab's name ----

func TestBridgeConcurrency(t *testing.T) {
	ctx := context.Background()
	t.Run("Given ten bound terminals / When monitor on is broadcast / Then every tab is told, five at a time, and reported in the order they are bound", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		var (
			mu       sync.Mutex
			inflight int
			peak     int
		)
		inspect := f.cli.inspect
		f.cli.inspect = func(blockID string) *rex.InspectResult {
			mu.Lock()
			inflight++
			if inflight > peak {
				peak = inflight
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			inflight--
			mu.Unlock()
			return inspect(blockID)
		}
		for i := 0; i < 10; i++ {
			seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: "oc_" + string(rune('a'+i)), BlockID: "block:r" + string(rune('a'+i)), SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		}
		r, err := f.bridge.BroadcastMonitor(ctx)
		if err != nil || len(r.Delivered) != 10 || len(r.Skipped) != 0 {
			t.Fatalf("%+v %v", r, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if peak < 2 || peak > 5 {
			t.Fatalf("peak %d", peak)
		}
		for i, name := range r.Delivered { // in the order they are bound, whatever order the answers came in
			if want := "tab（r" + string(rune('a'+i)) + "）"; name != want {
				t.Fatalf("delivered %v: %q is not %q", r.Delivered, name, want)
			}
		}
	})
	t.Run("Given a tab's label / When cards are made / Then Rex is asked for it once for ten minutes of cards; a closed tab's exit card still has it", func(t *testing.T) {
		f := setup(t, setupOptions{configOver: func(c *config.Config) { c.NotifyBlockClosed = true }})
		asked := 0
		f.cli.inspect = func(string) *rex.InspectResult {
			asked++
			return &rex.InspectResult{SessionID: testSession, Block: rex.BlockInfo{BlockID: testBlock, Label: "pi session"}}
		}
		for i := 0; i < 3; i++ {
			f.handle("blocked", "2026-11-25T10:00:0"+string(rune('0'+i))+".000000+08:00")
			f.tick(90)
		}
		if asked != 1 || len(f.h.cardsOf("rex")) != 3 {
			t.Fatalf("asked %d times for %d cards", asked, len(f.h.cardsOf("rex")))
		}
		for _, c := range f.h.cardsOf("rex") {
			if !strings.Contains(c.spec.Footer, "pi session-dd86d2") {
				t.Fatalf("%q", c.spec.Footer)
			}
		}
		f.now += TabLabelTTLMS + 1
		f.handle("blocked", "2026-11-25T10:20:00.000000+08:00")
		f.tick(90)
		if asked != 2 {
			t.Fatalf("asked %d times after the memory ran out", asked)
		}
		f.bridge.Handle(ctx, rex.Event{Type: "closed", SessionID: testSession, BlockID: testBlock})
		cards := f.h.cardsOf("rex")
		if !strings.Contains(cards[len(cards)-1].spec.Footer, "pi session-dd86d2") {
			t.Fatalf("%q", cards[len(cards)-1].spec.Footer)
		}
	})
	t.Run("Given many bound tabs / When they are reconciled / Then Rex is asked five of them at a time", func(t *testing.T) {
		f := setup(t, setupOptions{unbound: true})
		var (
			mu       sync.Mutex
			inflight int
			peak     int
		)
		status := f.cli.status
		f.cli.status = func(blockID string) *rex.ProgramStatus {
			mu.Lock()
			inflight++
			if inflight > peak {
				peak = inflight
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			mu.Lock()
			inflight--
			mu.Unlock()
			return status(blockID)
		}
		for i := 0; i < 10; i++ {
			seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: "oc_" + string(rune('a'+i)), BlockID: "block:r" + string(rune('a'+i)), SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
		}
		if err := f.bridge.Resync(ctx); err != nil {
			t.Fatal(err)
		}
		if peak < 2 || peak > 5 {
			t.Fatalf("peak %d", peak)
		}
	})
}

func TestGivenPendingStreamMessagesWhenRepliesRaceThenEachTargetsItsOwnMessageOnce(t *testing.T) {
	ctx := t.Context()
	f := setup(t, setupOptions{unbound: true, profiles: []string{altName}})
	seed(t, ctx, f.store, db.BindInput{Profile: altName, ChatID: testChat, Mode: "stream", Label: strPtr("daemon")})
	_, _, l := f.bridge.AttachListener(ctx, altName, []string{testChat})
	frames := pump(t, l)
	for i, id := range []string{"om_a", "om_b"} {
		f.emitAs(altName, "问", func(m *lark.InboundMessage) { m.MessageID = id })
		eventually(t, "stream question", func() bool { return len(frames()) >= i+2 })
	}
	send := func(id string) bool {
		data, _ := json.Marshal(map[string]string{"chatId": testChat, "profile": altName, "text": "答", "kind": "reply", "pendingId": id})
		req, why := ParseSendRequest(data)
		if why != "" {
			return false
		}
		return f.bridge.SendFromAgent(ctx, req.target(), req.Text, req.Kind, nil).OK
	}
	if send("om_foreign") {
		t.Fatal("sent an unrelated reply")
	}
	results := make(chan bool, 2)
	for range 2 {
		go func() { results <- send("om_a") }()
	}
	if (<-results) == (<-results) {
		t.Fatal("expected one successful reply")
	}
	mustOK(t, f.bridge.SendFromAgent(ctx, SendTarget{ChatID: testChat, Profile: altName}, "答", "reply", nil))
	if send("om_b") {
		t.Fatal("duplicated manual reply")
	}
	cards := f.h.cardsOf(altName)
	if len(cards) != 2 || cards[0].replyTo != "om_a" || cards[1].replyTo != "om_b" {
		t.Fatalf("cards %+v", cards)
	}
}
