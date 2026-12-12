package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	larkcore "github.com/larksuite/oapi-sdk-go/v3/core"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
	"github.com/larksuite/oapi-sdk-go/v3/ws"
)

// Options are what a Feishu identity needs: its app, its brand, and where the attachments it receives go.
type Options struct {
	AppID     string
	AppSecret string
	// Domain is "feishu", "lark", or a base URL (the tests' fake).
	Domain string
	// UserName labels this identity in the bridge's own text.
	UserName      string
	InboxDir      string
	InboxMaxBytes int64
	Log           func(string)
}

// TransportHealth is what the bridge's watchdog looks at: whether the long connection is up, how it has been
// going, and what it last said.
type TransportHealth struct {
	Connected      bool   `json:"connected"`
	LastActivityAt *int64 `json:"lastActivityAt,omitempty"`
	Reconnects     int    `json:"reconnects"`
	LastError      string `json:"lastError,omitempty"`
}

type botInfo struct {
	openID  string
	appName string
}

// Direct is Feishu on the official long connection for inbound events and on this bridge's own REST adapter for
// everything outbound. A chat (group or direct message) is bound 1:1 to one terminal, so every message in it
// must arrive, which a long connection gives without any mention setting.
type Direct struct {
	opts     Options
	rest     *Rest
	uploader *Uploader
	fetcher  *Fetcher
	labels   *chatLabels
	log      func(string)
	now      func() time.Time

	mu      sync.Mutex
	handler func(context.Context, *InboundMessage) error
	seen    map[string]struct{}
	seenOld []string
	bot     botInfo
	botSet  bool
	health  TransportHealth
	client  *ws.Client
	stopRun context.CancelFunc

	handlerReady chan struct{}
	waiting      int
}

// seenMax bounds the memory of message ids Feishu redelivers: the newest are kept.
const seenMax = 5000

const maxStartupEvents = 50

func NewDirect(opts Options) *Direct {
	rest := NewRest(RestOptions{AppID: opts.AppID, AppSecret: opts.AppSecret, Domain: opts.Domain})
	log := opts.Log
	if log == nil {
		log = func(string) {}
	}
	d := &Direct{
		opts:     opts,
		rest:     rest,
		uploader: NewUploader(rest),
		fetcher:  NewFetcher(rest, opts.InboxDir, func(m string) { log("附件下载失败: " + m) }),
		log:      log,
		now:      time.Now,
		seen:     map[string]struct{}{},

		handlerReady: make(chan struct{}),
	}
	d.labels = newChatLabels(d.lookupChatLabel, 10*time.Minute)
	return d
}

// accepted: the data of an answer Feishu accepted; anything else is an error with Feishu's code and words.
func accepted(res *http.Response, what string) (*Obj, error) {
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	body, _ := Parse(data)
	o := obj(body)
	if res.StatusCode >= 300 || o.get("code") != float64(0) {
		return nil, errors.New(strings.TrimSpace(fmt.Sprintf("%s：%s %s", what, codeText(o, res.StatusCode), str(o.get("msg")))))
	}
	if data := obj(obj(body).get("data")); data != nil {
		return data, nil
	}
	return newObj(), nil
}

// codeText is Feishu's code as the Bun version printed it: the body's, printed the way JavaScript prints a
// number, or the HTTP status when the body has none.
func codeText(body *Obj, status int) string {
	switch c := body.get("code").(type) {
	case float64:
		return jsNumber(c)
	case string:
		return c
	}
	return fmt.Sprint(status)
}

func messagePath(messageID string) string {
	return "/open-apis/im/v1/messages/" + EncodeURIComponent(messageID)
}

func (d *Direct) loadBot(ctx context.Context) error {
	d.mu.Lock()
	if d.botSet {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()
	res, err := d.rest.Get(ctx, "/open-apis/bot/v3/info", 0)
	if err != nil {
		return err
	}
	data, _ := io.ReadAll(res.Body)
	res.Body.Close()
	body, _ := Parse(data)
	o := obj(body)
	if res.StatusCode >= 300 || o.get("code") != float64(0) {
		return errors.New(strings.TrimSpace(fmt.Sprintf("取机器人身份：%s %s", codeText(o, res.StatusCode), str(o.get("msg")))))
	}
	bot := obj(o.get("bot"))
	d.mu.Lock()
	d.bot = botInfo{openID: str(bot.get("open_id")), appName: str(bot.get("app_name"))}
	d.botSet = true
	d.mu.Unlock()
	return nil
}

// The messages a merged forward carries, as `im.v1.message.get` lists them.
func (d *Direct) fetchSubMessages(ctx context.Context, messageID string) ([]any, error) {
	res, err := d.rest.Get(ctx, messagePath(messageID), 0)
	if err != nil {
		return nil, err
	}
	data, err := accepted(res, "读取合并转发消息")
	if err != nil {
		return nil, err
	}
	return list(data.get("items")), nil
}

func (d *Direct) send(ctx context.Context, chatID, replyTo, msgType, content string) error {
	if chatID == "" {
		return errors.New("Invalid Lark thread ID: lark::. Expected format: lark:{chatId}:{rootId}")
	}
	var res *http.Response
	var err error
	if replyTo != "" {
		res, err = d.rest.PostJSON(ctx, messagePath(replyTo)+"/reply", newObj2("content", content, "msg_type", msgType))
	} else {
		res, err = d.rest.PostJSON(ctx, "/open-apis/im/v1/messages?receive_id_type=chat_id", newObj2("receive_id", chatID, "msg_type", msgType, "content", content))
	}
	if err != nil {
		return err
	}
	_, err = accepted(res, "发消息")
	return err
}

func (d *Direct) onEvent(ctx context.Context, raw []byte) error {
	d.mu.Lock()
	at := d.now().UnixMilli()
	d.health.LastActivityAt = &at
	// The SDK acknowledges a nil return. Wait for the bridge before admitting an event to deduplication.
	if d.handler == nil {
		if d.waiting >= maxStartupEvents {
			d.mu.Unlock()
			return errors.New("bridge 尚未就绪，等待投递的事件已满")
		}
		d.waiting++
		d.mu.Unlock()
		select {
		case <-d.handlerReady:
		case <-ctx.Done():
		}
		d.mu.Lock()
		d.waiting--
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return err
		}
	}
	bot := d.bot
	handler := d.handler
	d.mu.Unlock()
	event, err := Parse(raw)
	if err != nil {
		return nil
	}
	msg, err := ToInboundMessage(event, InboundOptions{BotOpenID: bot.openID, FetchSubMessages: d.fetchSubMessages})
	if err != nil || msg == nil {
		return err
	}
	d.mu.Lock()
	if _, dup := d.seen[msg.MessageID]; dup {
		d.mu.Unlock()
		return nil
	}
	d.seen[msg.MessageID] = struct{}{}
	d.seenOld = append(d.seenOld, msg.MessageID)
	if len(d.seenOld) > seenMax {
		delete(d.seen, d.seenOld[0])
		d.seenOld = d.seenOld[1:]
	}
	d.mu.Unlock()
	return handler(ctx, msg)
}

type sdkLogger struct{ log func(string) }

func (l sdkLogger) Debug(context.Context, ...interface{}) {}
func (l sdkLogger) Info(context.Context, ...interface{})  {}
func (l sdkLogger) Warn(_ context.Context, v ...interface{}) {
	l.log("飞书长连接：" + fmt.Sprint(v...))
}
func (l sdkLogger) Error(_ context.Context, v ...interface{}) {
	l.log("飞书长连接：" + fmt.Sprint(v...))
}

// Start connects: the bot's own id first (its own messages are recognised by it), then the long connection.
// It returns once the connection is up, or when it cannot be made.
func (d *Direct) Start(ctx context.Context) error {
	if err := d.loadBot(ctx); err != nil {
		return err
	}
	runCtx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	var readyErr error
	var once sync.Once
	markReady := func(err error) { once.Do(func() { readyErr = err; close(ready) }) }
	dispatcher := dispatcher.NewEventDispatcher("", "").OnP2MessageReceiveV1(func(ctx context.Context, event *larkim.P2MessageReceiveV1) error {
		if event.EventReq == nil {
			return nil
		}
		return d.onEvent(ctx, event.EventReq.Body)
	})
	setHealth := func(mutate func(*TransportHealth), message string) {
		d.mu.Lock()
		mutate(&d.health)
		d.mu.Unlock()
		if message != "" {
			d.log(message)
		}
	}
	client := ws.NewClient(d.opts.AppID, d.opts.AppSecret,
		ws.WithDomain(domainBase(d.opts.Domain)),
		ws.WithEventHandler(dispatcher),
		ws.WithAutoReconnect(true),
		ws.WithLogLevel(larkcore.LogLevelError),
		ws.WithLogger(sdkLogger{log: d.log}),
		ws.WithOnReady(func() {
			setHealth(func(h *TransportHealth) { h.Connected, h.LastActivityAt = true, int64p(d.now().UnixMilli()) }, "飞书长连接已建立（"+d.opts.Domain+"）")
			markReady(nil)
		}),
		ws.WithOnReconnecting(func() {
			setHealth(func(h *TransportHealth) { h.Connected = false }, "飞书长连接断开，重连中")
		}),
		ws.WithOnReconnected(func() {
			setHealth(func(h *TransportHealth) {
				h.Connected, h.Reconnects, h.LastActivityAt = true, h.Reconnects+1, int64p(d.now().UnixMilli())
			}, "飞书长连接已恢复")
		}),
		ws.WithOnError(func(err error) {
			if !isReady(ready) {
				markReady(err)
				return
			}
			// The SDK reports every failed reconnect attempt here, while it goes on trying; the attempt it
			// gives up on is the error Start returns.
			setHealth(func(h *TransportHealth) { h.Connected, h.LastError = false, err.Error() }, "飞书长连接重连失败："+err.Error())
		}),
	)
	d.mu.Lock()
	d.client, d.stopRun = client, cancel
	d.mu.Unlock()
	go func() { _ = client.Start(runCtx) }()
	select {
	case <-ready:
		if readyErr != nil {
			cancel()
			client.Close()
		}
		return readyErr
	case <-ctx.Done():
		cancel()
		client.Close()
		return ctx.Err()
	}
}

func int64p(v int64) *int64 { return &v }

func isReady(ready chan struct{}) bool {
	select {
	case <-ready:
		return true
	default:
		return false
	}
}

// Stop closes the long connection.
func (d *Direct) Stop() {
	d.mu.Lock()
	client, cancel := d.client, d.stopRun
	d.health.Connected = false
	d.client, d.stopRun = nil, nil
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if client != nil {
		client.Close()
	}
}

func (d *Direct) Health() TransportHealth {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.health
}

func (d *Direct) PostCard(ctx context.Context, chatID string, spec CardSpec, replyTo string) error {
	m := CardMessage(spec)
	return d.send(ctx, chatID, replyTo, m.MsgType, m.Content)
}

func (d *Direct) PostText(ctx context.Context, chatID, text, replyTo string) error {
	return d.send(ctx, chatID, replyTo, "post", PostMessageContent(text))
}

func (d *Direct) React(ctx context.Context, _ string, messageID, emoji string) error {
	emojiType, err := ToLarkEmojiType(emoji)
	if err != nil {
		return err
	}
	res, err := d.rest.PostJSON(ctx, messagePath(messageID)+"/reactions", newObj2("reaction_type", newObj2("emoji_type", emojiType)))
	if err != nil {
		return err
	}
	_, err = accepted(res, "添加表情回执")
	return err
}

// RemoveReact takes off this bot's own reaction: the ones Feishu lists are searched for the operator "app".
func (d *Direct) RemoveReact(ctx context.Context, _ string, messageID, emoji string) error {
	emojiType, err := ToLarkEmojiType(emoji)
	if err != nil {
		return err
	}
	res, err := d.rest.Get(ctx, messagePath(messageID)+"/reactions?reaction_type="+EncodeURIComponent(emojiType)+"&page_size=50", 0)
	if err != nil {
		return err
	}
	list, err := accepted(res, "列出表情回执")
	if err != nil {
		return err
	}
	mine := ""
	for _, it := range listItems(list) {
		if str(obj(obj(it).get("operator")).get("operator_type")) == "app" {
			if id := str(obj(it).get("reaction_id")); id != "" {
				mine = id
				break
			}
		}
	}
	if mine == "" {
		return fmt.Errorf("No reaction of type %q added by this bot on message %s", emojiType, messageID)
	}
	res, err = d.rest.Delete(ctx, messagePath(messageID)+"/reactions/"+EncodeURIComponent(mine))
	if err != nil {
		return err
	}
	_, err = accepted(res, "移除表情回执")
	return err
}

func listItems(data *Obj) []any { return list(data.get("items")) }

// OnMessage takes over what arrives: every message of every bound chat, each once.
func (d *Direct) OnMessage(handler func(context.Context, *InboundMessage) error) {
	if handler == nil {
		return
	}
	d.mu.Lock()
	if d.handler == nil {
		close(d.handlerReady)
	}
	d.handler = handler
	d.mu.Unlock()
}

func (d *Direct) FetchResources(ctx context.Context, messageID string, refs []ResourceRef) []FetchedResource {
	return d.fetcher.Fetch(ctx, messageID, refs)
}

func (d *Direct) PostFile(ctx context.Context, chatID, path string, meta *UploadMeta) (UploadMeta, error) {
	return d.uploader.Send(ctx, chatID, path, meta)
}

func (d *Direct) BotName(ctx context.Context) (string, error) {
	if err := d.loadBot(ctx); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bot.appName, nil
}

func (d *Direct) BotOpenID(ctx context.Context) (string, error) {
	if err := d.loadBot(ctx); err != nil {
		return "", err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.bot.openID, nil
}

func (d *Direct) lookupChatLabel(ctx context.Context, chatID string) (string, bool, error) {
	res, err := d.rest.Get(ctx, "/open-apis/im/v1/chats/"+EncodeURIComponent(chatID), 0)
	if err != nil {
		return "", false, err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	var body map[string]any
	_ = json.Unmarshal(data, &body)
	label, ok := ChatLabelFrom(body, chatID)
	return label, ok, nil
}

// ChatLabel is what to call a chat in agent-facing text: the group's name, or 私聊 for a direct message. A
// lookup with a ten-minute memory; a lookup that fails is not remembered, so the next call asks again.
func (d *Direct) ChatLabel(ctx context.Context, chatID string) string {
	return d.labels.get(ctx, chatID)
}

// EncodeURIComponent is JavaScript's `encodeURIComponent`: everything but `A-Za-z0-9-_.!~*'()` as percent escapes.
func EncodeURIComponent(s string) string {
	const safe = "-_.!~*'()"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte(safe, c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ChatLabelFrom: what the chats API says a chat is called; false when it did not answer, so that a refusal or a
// limit is never remembered as a name.
func ChatLabelFrom(body map[string]any, chatID string) (string, bool) {
	data, _ := body["data"].(map[string]any)
	if data == nil {
		return "", false
	}
	if code, has := body["code"]; has && code != float64(0) {
		return "", false
	}
	if data["chat_mode"] == "p2p" {
		return "私聊", true
	}
	if name, ok := data["name"].(string); ok && name != "" {
		return name, true
	}
	return chatID, true
}

type chatLabels struct {
	lookup func(ctx context.Context, chatID string) (string, bool, error)
	ttl    time.Duration
	now    func() time.Time
	mu     sync.Mutex
	cache  map[string]labelEntry
}

type labelEntry struct {
	label string
	at    time.Time
}

func newChatLabels(lookup func(context.Context, string) (string, bool, error), ttl time.Duration) *chatLabels {
	return &chatLabels{lookup: lookup, ttl: ttl, now: time.Now, cache: map[string]labelEntry{}}
}

func (c *chatLabels) get(ctx context.Context, chatID string) string {
	c.mu.Lock()
	if hit, ok := c.cache[chatID]; ok && c.now().Sub(hit.at) < c.ttl {
		c.mu.Unlock()
		return hit.label
	}
	c.mu.Unlock()
	label, ok, err := c.lookup(ctx, chatID)
	if err != nil || !ok {
		return chatID
	}
	c.mu.Lock()
	c.cache[chatID] = labelEntry{label: label, at: c.now()}
	c.mu.Unlock()
	return label
}
