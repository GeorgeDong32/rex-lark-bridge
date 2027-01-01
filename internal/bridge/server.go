package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

// Unix-socket HTTP endpoint so `rex-lark reply/notify` (run by an agent inside a tab) can hand a message to
// the running bridge, which owns the single Feishu connection.

// MaxBodyBytes bounds every JSON body the socket takes.
const MaxBodyBytes = 64 * 1024

// ProbeMS: how long whoever owns the socket gets to answer before we refuse to touch the socket file.
const ProbeMS = 3000

type ServerOptions struct {
	OrcaRoute func(OrcaRoute) OrcaRoute
	SockPath  string
	// Status is served on GET status so `rex-lark status` can tell whether a bridge owns the socket.
	Status func(ctx context.Context) StatusResponse
	// Monitor: `rex-lark monitor on` arrives here so the broadcast and its Done suppression run in-process; nil when unsupported.
	Monitor func(ctx context.Context, on bool) (*MonitorBroadcast, error)
	Send    func(ctx context.Context, req SendRequest) SendResponse
	// Inbound is `rex-lark listen --chat …`: it takes the listener slots and answers with the stream the frames go into.
	Inbound func(ctx context.Context, profile string, chats []string) (status int, message string, listener *Listener)
	// Unbind is `rex-lark bindings rm` with the bridge up: the chat's `unbind` without the chat reply.
	Unbind func(ctx context.Context, profile, chatID string) SendResponse
}

// SocketInUseError: something answers on the socket, or something is there that neither answers nor is
// clearly stale: the file is left alone.
type SocketInUseError struct{ Reason string }

func (e *SocketInUseError) Error() string { return e.Reason }

// isStaleSocketErr: "a socket file is here but nobody is listening": no file, a plain file, or a listener
// that died without cleanup. Anything else (a timeout, EACCES, …) is unknown, and unknown is a refusal: the
// only way to lose a live bridge's socket is to never touch an uncertain one.
func isStaleSocketErr(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTSOCK) || errors.Is(err, syscall.ECONNREFUSED)
}

// RefuseIfOwned: two bridges would split the Feishu event stream and double-inject, so the socket's current
// owner has the last word on who serves it, whatever flag the caller was given.
func RefuseIfOwned(sockPath string) error {
	probe, err := NewClient(sockPath, ProbeMS*time.Millisecond).probeStatus(context.Background())
	if err != nil {
		if isStaleSocketErr(err) {
			return nil
		}
		return &SocketInUseError{Reason: fmt.Sprintf("%s 存在但 %dms 内无响应（bridge 卡住？），未动它；确认没有 bridge 在跑后删掉它再启动", sockPath, ProbeMS)}
	}
	if probe != nil {
		return &SocketInUseError{Reason: "socket 已有 bridge 响应"}
	}
	return nil // something answered, but not a bridge: the file is ours to take
}

type LocalServer struct {
	srv      *http.Server
	sockPath string
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "encode failed\n", http.StatusInternalServerError)
		return
	}
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(status)
	w.Write(data)
}

// refusal: the CLI can show it as-is: the same shape as a bridge that answered `ok: false`.
func refusal(w http.ResponseWriter, status int, reason string) {
	writeJSON(w, status, SendResponse{Reason: JSTrimRightLine(reason)})
}

func JSTrimRightLine(s string) string { return strings.TrimRight(s, "\r\n") }

// BodyDrainBytes: how much of a body over the cap is still read before the refusal goes out, so the
// client gets the 413 instead of a broken pipe.
const BodyDrainBytes = 8 << 20

// readJSONBody reads a JSON body under MaxBodyBytes; the status code is the response when it fails.
func readJSONBody(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	if len(raw) > MaxBodyBytes {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, BodyDrainBytes))
	}
	if err != nil || len(raw) > MaxBodyBytes {
		refusal(w, 413, "body too large")
		return nil, false
	}
	if !json.Valid(raw) {
		refusal(w, 400, "invalid json")
		return nil, false
	}
	return raw, true
}

func StartLocalServer(o ServerOptions) (*LocalServer, error) {
	if err := RefuseIfOwned(o.SockPath); err != nil {
		return nil, err
	}
	_ = os.Remove(o.SockPath)
	ln, err := net.Listen("unix", o.SockPath)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(o.SockPath, 0o600)
	s := &LocalServer{srv: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serve(o, w, r) })}, sockPath: o.SockPath}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// shutdownGrace bounds how long Stop waits for a stream response still being written, an `end` frame on its
// way to a listener, before the connection is dropped.
const shutdownGrace = 2 * time.Second

func (s *LocalServer) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownGrace)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	_ = s.srv.Close()
	_ = os.Remove(s.sockPath)
}

func serve(o ServerOptions, w http.ResponseWriter, r *http.Request) {
	url := r.URL
	if url.Path == routeOrca && r.Method == http.MethodPost && o.OrcaRoute != nil {
		raw, ok := readJSONBody(w, r)
		if !ok {
			return
		}
		var req OrcaRoute
		if json.Unmarshal(raw, &req) != nil {
			refusal(w, 400, "invalid route")
			return
		}
		writeJSON(w, 200, o.OrcaRoute(req))
		return
	}
	if url.Path == RouteStatus && r.Method == http.MethodGet {
		status := o.Status(r.Context())
		status.OK, status.PID = true, os.Getpid()
		writeJSON(w, 200, status)
		return
	}
	if url.Path == RouteMonitor && r.Method == http.MethodPost {
		if o.Monitor == nil {
			http.Error(w, "monitor not supported\n", http.StatusNotFound)
			return
		}
		raw, ok := readJSONBody(w, r)
		if !ok {
			return
		}
		var body struct {
			On *bool `json:"on"`
		}
		if json.Unmarshal(raw, &body) != nil || body.On == nil {
			http.Error(w, "on (boolean) required\n", http.StatusBadRequest)
			return
		}
		broadcast, err := o.Monitor(r.Context(), *body.On)
		if err != nil {
			refusal(w, 500, err.Error())
			return
		}
		if broadcast != nil {
			writeJSON(w, 200, broadcast)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if url.Path == RouteInbound && r.Method == http.MethodGet {
		if o.Inbound == nil {
			http.Error(w, "not supported\n", http.StatusNotFound)
			return
		}
		profile := url.Query().Get("profile")
		if profile == "" {
			profile = "rex"
		}
		var chats []string
		for _, c := range url.Query()["chat"] {
			if len(c) > 0 {
				chats = append(chats, c)
			}
		}
		valid := len(chats) > 0 && len(chats) <= 32
		for _, c := range chats {
			if len(c) > 128 {
				valid = false
			}
		}
		if !valid {
			http.Error(w, "chat: one to 32 chat ids, at most 128 characters each\n", http.StatusBadRequest)
			return
		}
		status, message, listener := o.Inbound(r.Context(), profile, chats)
		if listener == nil {
			http.Error(w, message+"\n", status)
			return
		}
		// No write timeout anywhere: a listener that goes quiet between messages must not be cut off. The
		// socket is owner-only, so an unlimited idle connection costs nothing but a file descriptor.
		w.Header().Set("content-type", "application/x-ndjson")
		w.Header().Set("cache-control", "no-store")
		flusher, _ := w.(http.Flusher)
		if flusher != nil {
			flusher.Flush()
		}
		go func() {
			<-r.Context().Done()
			listener.Close()
		}()
		buf := make([]byte, 32*1024)
		for {
			n, err := listener.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					break
				}
				if flusher != nil {
					flusher.Flush()
				}
			}
			if err != nil {
				break
			}
		}
		listener.Close()
		return
	}
	if url.Path == RouteUnbind && r.Method == http.MethodPost {
		if o.Unbind == nil {
			http.Error(w, "not supported\n", http.StatusNotFound)
			return
		}
		raw, ok := readJSONBody(w, r)
		if !ok {
			return
		}
		var b struct {
			Profile *string `json:"profile"`
			ChatID  *string `json:"chatId"`
		}
		if json.Unmarshal(raw, &b) != nil || b.ChatID == nil || *b.ChatID == "" {
			http.Error(w, "chatId required\n", http.StatusBadRequest)
			return
		}
		profile := "rex"
		if b.Profile != nil && *b.Profile != "" {
			profile = *b.Profile
		}
		writeJSON(w, 200, o.Unbind(r.Context(), profile, *b.ChatID))
		return
	}
	if url.Path != RouteSend && url.Path != RoutePendingReply {
		http.Error(w, "not found\n", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		refusal(w, 405, "method not allowed")
		return
	}
	raw, ok := readJSONBody(w, r)
	if !ok {
		return
	}
	req, reason := ParseSendRequest(raw)
	if reason != "" {
		refusal(w, 400, reason)
		return
	}
	if (url.Path == RoutePendingReply) != (req.PendingID != "") {
		refusal(w, 400, "pendingId and route must match")
		return
	}
	result := o.Send(r.Context(), req)
	status := http.StatusConflict
	if result.OK {
		status = 200
	}
	writeJSON(w, status, result)
}
