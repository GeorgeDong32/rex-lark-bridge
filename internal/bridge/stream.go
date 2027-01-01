package bridge

import (
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// Inbound messages for chats bound to a stream: queued per binding until a listener takes them. One
// listener per binding; while nobody listens, the most recent messages wait within bounds. Nothing here
// touches Feishu or Rex; the bridge decides what goes in.

type StreamResource struct {
	Type     string  `json:"type"`
	FileKey  string  `json:"fileKey"`
	FileName *string `json:"fileName,omitempty"`
	Path     string  `json:"path,omitempty"`
	Error    string  `json:"error,omitempty"`
}

// An InboundFrame is one line of `rex-lark listen`'s output, as JSON: a hello with the backlog's size, a
// message, or the end of the stream with its reason.
type InboundFrame struct {
	Type       string
	ChatID     string
	Profile    string
	Buffered   int
	MessageID  string
	ReplyTo    string
	Text       string
	AuthorName string
	Resources  []StreamResource
	At         int64
	Reason     string
}

// Each kind of frame carries only its own members, in the order the Bun version wrote them.
func (f InboundFrame) MarshalJSON() ([]byte, error) {
	frame := struct {
		Type     string `json:"type"`
		ChatID   string `json:"chatId"`
		Profile  string `json:"profile"`
		Buffered *int   `json:"buffered,omitempty"`
		*messageBody
		Reason string `json:"reason,omitempty"`
	}{Type: f.Type, ChatID: f.ChatID, Profile: f.Profile}
	if f.Type == "hello" {
		frame.Buffered = &f.Buffered
	}
	if f.Type == "message" {
		resources := f.Resources
		if resources == nil {
			resources = []StreamResource{}
		}
		frame.messageBody = &messageBody{f.MessageID, f.ReplyTo, f.Text, f.AuthorName, resources, f.At}
	}
	if f.Type == "end" {
		frame.Reason = f.Reason
	}
	return json.Marshal(frame)
}

type messageBody struct {
	MessageID  string           `json:"messageId"`
	ReplyTo    string           `json:"replyTo,omitempty"`
	Text       string           `json:"text"`
	AuthorName string           `json:"authorName,omitempty"`
	Resources  []StreamResource `json:"resources"`
	At         int64            `json:"at"`
}

const (
	StreamBufferMax   = 50
	StreamBufferTTLMS = 30 * 60_000
)

// Sink receives a listener's frames; one listener, one sink, so a sink is its listener's identity.
type Sink struct {
	orca OrcaRoute
	send func(frame InboundFrame)
}

func NewSink(send func(frame InboundFrame)) *Sink { return &Sink{send: send} }

type streamSlot struct {
	sink    *Sink
	buffer  []InboundFrame
	dropped int64
}

type StreamStats struct {
	Listening bool  `json:"listening"`
	Buffered  int   `json:"buffered"`
	Dropped   int64 `json:"dropped"`
}

type StreamRegistry struct {
	max   int
	ttlMS int64
	now   func() int64

	mu    sync.Mutex
	slots map[string]*streamSlot
}

func streamKey(profile, chatID string) string { return profile + ":" + chatID }

func NewStreamRegistry() *StreamRegistry {
	return &StreamRegistry{max: StreamBufferMax, ttlMS: StreamBufferTTLMS, now: func() int64 { return time.Now().UnixMilli() }, slots: map[string]*streamSlot{}}
}

func (r *StreamRegistry) slot(profile, chatID string) *streamSlot {
	s := r.slots[streamKey(profile, chatID)]
	if s == nil {
		s = &streamSlot{}
	}
	return s
}

func (r *StreamRegistry) trim(s *streamSlot) {
	cutoff := r.now() - r.ttlMS
	for len(s.buffer) > 0 && (s.buffer[0].At < cutoff || len(s.buffer) > r.max) {
		s.buffer = s.buffer[1:]
		s.dropped++
	}
}

// deliver: a sink that panics has lost its listener; the frame goes back into the buffer.
func deliver(s *streamSlot, frame InboundFrame) (ok bool) {
	if s.sink == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			s.sink = nil
			ok = false
		}
	}()
	s.sink.send(frame)
	return true
}

// Push queues a message; true when a listener took it live. `msg` is a message frame without type, chatId
// and profile.
func (r *StreamRegistry) Push(profile, chatID string, msg InboundFrame) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.slot(profile, chatID)
	r.trim(s)
	msg.Type, msg.ChatID, msg.Profile = "message", chatID, profile
	if !deliver(s, msg) {
		s.buffer = append(s.buffer, msg)
		r.trim(s)
	}
	r.slots[streamKey(profile, chatID)] = s
	return s.sink != nil
}

// Attach takes the binding's listener slot synchronously; the caller then replays `buffered` through the sink.
func (r *StreamRegistry) Attach(profile, chatID string, sink *Sink) (buffered []InboundFrame, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.slot(profile, chatID)
	if s.sink != nil {
		return nil, false
	}
	r.trim(s)
	s.sink = sink
	buffered, s.buffer = s.buffer, nil
	r.slots[streamKey(profile, chatID)] = s
	return buffered, true
}

func (r *StreamRegistry) Detach(profile, chatID string, sink *Sink) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.slots[streamKey(profile, chatID)]; s != nil && s.sink == sink {
		s.sink = nil
	}
}

// End tells the listener why and closes the slot; false when nobody was listening.
func (r *StreamRegistry) End(profile, chatID, reason string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := streamKey(profile, chatID)
	s := r.slots[key]
	if s == nil {
		s = &streamSlot{}
	}
	was := deliver(s, InboundFrame{Type: "end", ChatID: chatID, Profile: profile, Reason: reason})
	delete(r.slots, key)
	return was
}

func (r *StreamRegistry) Stats(profile, chatID string) StreamStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.slot(profile, chatID)
	r.trim(s)
	return StreamStats{Listening: s.sink != nil, Buffered: len(s.buffer), Dropped: s.dropped}
}

func (r *StreamRegistry) Forget(profile, chatID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.slots, streamKey(profile, chatID))
}

func (r *StreamRegistry) EndAll(reason string) {
	r.mu.Lock()
	keys := make([]string, 0, len(r.slots))
	for k := range r.slots {
		keys = append(keys, k)
	}
	r.mu.Unlock()
	for _, k := range keys {
		profile, chatID, _ := strings.Cut(k, ":")
		r.End(profile, chatID, reason)
	}
}
