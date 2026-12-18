package lark

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/larksuite/oapi-sdk-go/v3/ws"
)

// A Feishu the tests own: the long-connection handshake, a WebSocket speaking the gateway's frame format, and
// the REST endpoints the bridge uses. Every request is recorded and events are pushed by hand, so the transport
// can be run against a script and compared with what the Bun version did.

type recordedRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  *Obj   `json:"query"`
	Body   any    `json:"body"`
}

type fakeResource struct {
	contentType string
	data        []byte
}

type fakeReaction struct {
	messageID, reactionID, emojiType string
}

type fakeFeishu struct {
	domain string
	pingMS int

	ln net.Listener

	mu        sync.Mutex
	requests  []recordedRequest
	chats     map[string]any
	resources map[string]fakeResource
	forwards  map[string][]any
	reactions []fakeReaction
	outID     int
	conns     map[*fakeWsConn]struct{}
	pings     int
	// closedFrom: the client addresses whose TCP connections Feishu has watched close.
	closedFrom []string
	openConns  atomic.Int64
	// answer, when set, replaces the standard answer: false falls through to the standard one.
	answer func(r *recordedRequest) (status int, body any, handled bool)
	// handle, when set, sees the raw request before anything is read or recorded: for answers that stream,
	// stall, or break the connection.
	handle func(w http.ResponseWriter, r *http.Request) bool
}

func startFakeFeishu(t *testing.T) *fakeFeishu {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFeishu{
		domain:    "http://" + ln.Addr().String(),
		ln:        ln,
		chats:     map[string]any{},
		resources: map[string]fakeResource{},
		forwards:  map[string][]any{},
		conns:     map[*fakeWsConn]struct{}{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", f.serveWs)
	mux.HandleFunc("/__push", f.servePush)
	mux.HandleFunc("/__resource", f.serveResource)
	mux.HandleFunc("/", f.serveRest)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ConnState: func(c net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			f.openConns.Add(1)
		case http.StateClosed, http.StateHijacked:
			if state == http.StateClosed {
				f.mu.Lock()
				f.closedFrom = append(f.closedFrom, c.RemoteAddr().String())
				f.mu.Unlock()
			}
			f.openConns.Add(-1)
		}
	}}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeFeishu) port() string { _, p, _ := net.SplitHostPort(f.ln.Addr().String()); return p }

// sawClose: whether Feishu has watched the connection from this client address close.
func (f *fakeFeishu) sawClose(remote string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.closedFrom {
		if r == remote {
			return true
		}
	}
	return false
}

func (f *fakeFeishu) record(r *http.Request) recordedRequest {
	u := r.URL
	q := newObj()
	for _, pair := range strings.Split(u.RawQuery, "&") {
		if pair == "" {
			continue
		}
		k, v, _ := strings.Cut(pair, "=")
		kk, _ := url.QueryUnescape(k)
		vv, _ := url.QueryUnescape(v)
		q.set(kk, vv)
	}
	var body any
	ct := r.Header.Get("content-type")
	data, _ := io.ReadAll(r.Body)
	switch {
	case strings.HasPrefix(ct, "application/json"):
		parsed, err := Parse(data)
		if err == nil {
			body = parsed
		}
	case strings.HasPrefix(ct, "multipart/form-data"):
		_, params, _ := mime.ParseMediaType(ct)
		body = readMultipart(data, params["boundary"])
	case r.Method != http.MethodGet && r.Method != http.MethodDelete:
		body = string(data)
	}
	rec := recordedRequest{Method: r.Method, Path: u.EscapedPath(), Query: q, Body: body} // as a browser's URL.pathname keeps it
	f.mu.Lock()
	f.requests = append(f.requests, rec)
	f.mu.Unlock()
	return rec
}

// readMultipart keeps the parts in the order they were sent, the way `FormData.entries()` lists them.
func readMultipart(data []byte, boundary string) *Obj {
	out := newObj()
	mr := multipart.NewReader(bytes.NewReader(data), boundary)
	for {
		part, err := mr.NextPart()
		if err != nil {
			break
		}
		content, _ := io.ReadAll(part)
		if part.FileName() == "" {
			out.set(part.FormName(), string(content))
			continue
		}
		text := "<binary>"
		if utf8.Valid(content) {
			text = string(content)
		}
		out.set(part.FormName(), newObj2("name", part.FileName(), "type", part.Header.Get("content-type"), "size", len(content), "text", text))
	}
	return out
}

func (f *fakeFeishu) take() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.requests
	f.requests = nil
	return out
}

func (f *fakeFeishu) serveRest(w http.ResponseWriter, r *http.Request) {
	if f.handle != nil && f.handle(w, r) {
		return
	}
	rec := f.record(r)
	if f.answer != nil {
		if status, body, handled := f.answer(&rec); handled {
			writeJSON(w, status, body)
			return
		}
	}
	p := rec.Path
	switch {
	case p == "/callback/ws/endpoint":
		writeJSON(w, 200, map[string]any{"code": 0, "msg": "success", "data": map[string]any{
			"URL":          "ws://127.0.0.1:" + f.port() + "/ws?device_id=fake-device&service_id=7",
			"ClientConfig": f.clientConfig(),
		}})
		return
	case p == "/open-apis/auth/v3/tenant_access_token/internal":
		writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": "t-fake", "expire": 7200})
		return
	case p == "/open-apis/bot/v3/info":
		writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "bot": map[string]any{"activate": "true", "app_name": "FakeBot", "avatar_url": "", "ip_white_list": []any{}, "open_id": "ou_bot"}})
		return
	}
	if id, ok := trimBoth(p, "/open-apis/im/v1/chats/"); ok && !strings.Contains(id, "/") {
		c, known := f.chats[id]
		if !known {
			c = map[string]any{"name": "Group " + id, "chat_mode": "group"}
		}
		if _, refused := c.(map[string]any)["code"]; refused {
			writeJSON(w, 200, c)
			return
		}
		name, _ := c.(map[string]any)["name"].(string)
		writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"name": name, "chat_mode": c.(map[string]any)["chat_mode"], "chat_id": id}})
		return
	}
	if id, ok := trimBoth(p, "/open-apis/im/v1/messages/"); ok {
		rest := strings.TrimPrefix(id, "/")
		if !strings.Contains(rest, "/") && r.Method == http.MethodGet {
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"items": f.forwards[rest]}})
			return
		}
		if a, b, ok := cutBoth(rest, "/resources/"); ok {
			res, known := f.resources[a+"/"+b]
			if !known {
				res, known = f.resources[b]
			}
			if !known {
				res = fakeResource{contentType: "text/plain", data: []byte("fake resource")}
			}
			w.Header().Set("content-type", res.contentType)
			w.Write(res.data)
			return
		}
		if a, ok := cutEnd(rest, "/reactions"); ok {
			if r.Method == http.MethodPost {
				f.mu.Lock()
				f.outID++
				id := fmt.Sprintf("reaction_%d", f.outID)
				body, _ := rec.Body.(*Obj)
				f.reactions = append(f.reactions, fakeReaction{messageID: a, reactionID: id, emojiType: str(obj(body.get("reaction_type")).get("emoji_type"))})
				f.mu.Unlock()
				writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"reaction_id": id}})
				return
			}
			want := str(rec.Query.get("reaction_type"))
			f.mu.Lock()
			items := []any{}
			for _, x := range f.reactions {
				if x.messageID == a && x.emojiType == want {
					items = append(items, map[string]any{"message_id": x.messageID, "reaction_id": x.reactionID, "emoji_type": x.emojiType, "operator": map[string]any{"operator_type": "app", "operator_id": map[string]any{"open_id": "ou_bot"}}})
				}
			}
			f.mu.Unlock()
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"items": items, "has_more": false}})
			return
		}
		if parts := strings.Split(rest, "/"); len(parts) == 3 && parts[1] == "reactions" && r.Method == http.MethodDelete {
			f.mu.Lock()
			for i, x := range f.reactions {
				if x.reactionID == parts[2] {
					f.reactions = append(f.reactions[:i], f.reactions[i+1:]...)
					break
				}
			}
			f.mu.Unlock()
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
			return
		}
	}
	if p == "/open-apis/im/v1/files" || p == "/open-apis/im/v1/images" {
		f.mu.Lock()
		f.outID++
		n := f.outID
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"file_key": fmt.Sprintf("file_key_%d", n), "image_key": fmt.Sprintf("img_key_%d", n)}})
		return
	}
	if p == "/open-apis/im/v1/messages" || strings.HasSuffix(p, "/reply") {
		if r.Method == http.MethodPost {
			f.mu.Lock()
			f.outID++
			id := fmt.Sprintf("om_out_%d", f.outID)
			f.mu.Unlock()
			root, parent := id, ""
			if replyTo, ok := cutEnd(p, "/reply"); ok {
				root, parent = replyTo, replyTo
			}
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{
				"message_id": id, "root_id": root, "parent_id": parent, "msg_type": "text",
				"create_time": "1799000001000", "update_time": "1799000001000", "deleted": false, "updated": false, "chat_id": "oc_chat",
			}})
			return
		}
	}
	writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{}})
}

func (f *fakeFeishu) clientConfig() map[string]any {
	return map[string]any{"PingInterval": f.pingMS / 1000, "ReconnectCount": -1, "ReconnectInterval": 1, "ReconnectNonce": 0}
}

// servePush: `POST /__push` with an event as JSON body pushes it over the long connection, so a process
// outside this one (a replay driving the real binary) can make Feishu deliver a message.
func (f *fakeFeishu) servePush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	var event any
	if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.push(event)
	writeJSON(w, 200, map[string]any{"pushed": f.wsConnections()})
}

// serveResource: `POST /__resource {key, data(base64)}` registers a downloadable resource, for a replay
// that needs an attachment of a given size.
func (f *fakeFeishu) serveResource(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key  string `json:"key"`
		Data string `json:"data"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	data, err := base64.StdEncoding.DecodeString(body.Data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.resources[body.Key] = fakeResource{contentType: "text/plain", data: data}
	f.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	data, _ := json.Marshal(body)
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(data)
}

func trimBoth(s, prefix string) (string, bool) {
	if strings.HasPrefix(s, prefix) {
		return strings.TrimPrefix(s, prefix), true
	}
	return "", false
}

func cutEnd(s, suffix string) (string, bool) {
	if strings.HasSuffix(s, suffix) {
		return strings.TrimSuffix(s, suffix), true
	}
	return "", false
}

func cutBoth(s, sep string) (string, string, bool) { return strings.Cut(s, sep) }

// ---- the gateway's frame format: protobuf, Frame { 1 SeqID, 2 LogID, 3 service, 4 method, 5 headers, 8 payload } ----

func (f *fakeFeishu) clientConfigJSON() []byte {
	data, _ := json.Marshal(f.clientConfig())
	return data
}

// push: one event to every connected client, as a data frame the way the gateway sends it.
func (f *fakeFeishu) push(event any) {
	payload, _ := json.Marshal(event)
	f.mu.Lock()
	f.outID++
	frame := ws.Frame{Method: 1, Headers: []ws.Header{
		{Key: "type", Value: "event"}, {Key: "message_id", Value: fmt.Sprintf("m_%d", f.outID)},
		{Key: "sum", Value: "1"}, {Key: "seq", Value: "0"}, {Key: "trace_id", Value: "trace"},
	}, Payload: payload}
	data, err := frame.Marshal()
	conns := make([]*fakeWsConn, 0, len(f.conns))
	for c := range f.conns {
		conns = append(conns, c)
	}
	f.mu.Unlock()
	if err != nil {
		return
	}
	for _, c := range conns {
		c.writeBinary(data)
	}
}

func (f *fakeFeishu) wsConnections() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conns)
}

func (f *fakeFeishu) pingsReceived() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pings
}

// dropConnections closes every long connection, as a gateway restart does; the client is expected to find its
// way back.
func (f *fakeFeishu) dropConnections() {
	f.mu.Lock()
	conns := make([]*fakeWsConn, 0, len(f.conns))
	for c := range f.conns {
		conns = append(conns, c)
	}
	f.mu.Unlock()
	for _, c := range conns {
		c.conn.Close()
	}
}

type fakeWsConn struct {
	f    *fakeFeishu
	conn net.Conn
	br   *bufio.Reader
	mu   sync.Mutex
}

func (f *fakeFeishu) serveWs(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(h[:]))
	rw.Flush()
	c := &fakeWsConn{f: f, conn: conn, br: rw.Reader}
	f.mu.Lock()
	f.conns[c] = struct{}{}
	f.mu.Unlock()
	go c.readLoop()
}

func (c *fakeWsConn) readLoop() {
	defer func() {
		c.f.mu.Lock()
		delete(c.f.conns, c)
		c.f.mu.Unlock()
		c.conn.Close()
	}()
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.br, h[:]); err != nil {
			return
		}
		opcode := h[0] & 0x0f
		length := int64(h[1] & 0x7f)
		switch length {
		case 126:
			var e [2]byte
			if _, err := io.ReadFull(c.br, e[:]); err != nil {
				return
			}
			length = int64(binary.BigEndian.Uint16(e[:]))
		case 127:
			var e [8]byte
			if _, err := io.ReadFull(c.br, e[:]); err != nil {
				return
			}
			length = int64(binary.BigEndian.Uint64(e[:]))
		}
		var mask [4]byte
		if h[1]&0x80 != 0 {
			if _, err := io.ReadFull(c.br, mask[:]); err != nil {
				return
			}
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return
		}
		if h[1]&0x80 != 0 {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		switch opcode {
		case 0x8:
			return
		case 0x9:
			c.writeFrame(0xA, payload)
		case 0x2, 0x0:
			c.onMessage(payload)
		}
	}
}

func (c *fakeWsConn) writeBinary(payload []byte) { c.writeFrame(0x2, payload) }

func (c *fakeWsConn) writeFrame(opcode byte, payload []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := []byte{0x80 | opcode}
	switch n := len(payload); {
	case n < 126:
		h = append(h, byte(n))
	case n < 65536:
		h = append(h, 126, byte(n>>8), byte(n))
	default:
		h = append(h, 127)
		var e [8]byte
		binary.BigEndian.PutUint64(e[:], uint64(n))
		h = append(h, e[:]...)
	}
	c.conn.Write(append(h, payload...))
}

// onMessage: just enough of a protobuf reader to get the headers of a frame the client sent (its pings).
func (c *fakeWsConn) onMessage(data []byte) {
	var frame ws.Frame
	if err := frame.Unmarshal(data); err != nil {
		return
	}
	for _, h := range frame.Headers {
		if h.Key == "type" && h.Value == "ping" {
			c.f.mu.Lock()
			c.f.pings++
			c.f.mu.Unlock()
			pong := ws.Frame{Method: 0, Headers: []ws.Header{{Key: "type", Value: "pong"}}, Payload: c.f.clientConfigJSON()}
			out, _ := pong.Marshal()
			c.writeBinary(out)
		}
	}
}
