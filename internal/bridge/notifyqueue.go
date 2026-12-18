package bridge

import (
	"fmt"
	"sync"
	"time"
)

type StatusEvent struct {
	SessionID string
	BlockID   string
	State     string
	Kind      string
	App       string
	Msg       string
	UpdatedAt string
	Reason    string
	// Arrived is when the bridge first saw this status, as the delivery's trace starts there: the queue's
	// wait is part of what a person waits. Zero unless timing is on.
	Arrived time.Time
}

type pendingEvent struct {
	ev    *StatusEvent
	timer any
}

// The notify queue holds a status for its debounce (a `blocked` for its hold) before it is announced: a
// status that changes meanwhile replaces it, and a `blocked` that clears in time is never announced.
type NotifyQueue struct {
	debounceMS    int64
	blockedHoldMS int64
	onFlush       func(ev StatusEvent) error
	log           func(string)
	timers        Timers

	mu      sync.Mutex
	pending map[string]*pendingEvent
}

func NewNotifyQueue(debounceMS, blockedHoldMS int64, onFlush func(ev StatusEvent) error, log func(string), timers Timers) *NotifyQueue {
	return &NotifyQueue{
		debounceMS:    debounceMS,
		blockedHoldMS: blockedHoldMS,
		onFlush:       onFlush,
		log:           log,
		timers:        timers.orBackground(),
		pending:       map[string]*pendingEvent{},
	}
}

func (q *NotifyQueue) flush(key string, ev *StatusEvent) {
	q.mu.Lock()
	if p := q.pending[key]; p != nil && p.ev == ev {
		delete(q.pending, key)
	}
	q.mu.Unlock()
	if err := q.onFlush(*ev); err != nil {
		q.log(fmt.Sprintf("发送 %s %s 失败: %v", ev.BlockID, ev.State, err))
	}
}

// Push: a new notifiable root status for a block; replaces the pending one. Other states never get here
// (the caller filters). `blocked` waits its hold so a menu closed in time is never announced.
func (q *NotifyQueue) Push(ev StatusEvent) {
	wait := q.debounceMS
	if ev.State == "blocked" {
		wait = q.blockedHoldMS
	}
	e := ev
	q.mu.Lock()
	if prev := q.pending[ev.BlockID]; prev != nil {
		q.timers.Clear(prev.timer)
	}
	p := &pendingEvent{ev: &e}
	p.timer = q.timers.Set(func() { q.flush(ev.BlockID, &e) }, time.Duration(wait)*time.Millisecond)
	q.pending[ev.BlockID] = p
	q.mu.Unlock()
}

// CancelBlocked: the record vanished (process exit, new prompt, clear): only a pending `blocked` is cancelled.
func (q *NotifyQueue) CancelBlocked(blockID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if p := q.pending[blockID]; p != nil && p.ev.State == "blocked" {
		q.timers.Clear(p.timer)
		delete(q.pending, blockID)
		q.log(fmt.Sprintf("[%s] blocked 已解除（未满 %ds），不通知", lastN(blockID, 6), q.blockedHoldMS/1000))
	}
}

func (q *NotifyQueue) PendingState(blockID string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if p := q.pending[blockID]; p != nil {
		return p.ev.State
	}
	return ""
}

// Drop: the block is gone, nothing left to notify about.
func (q *NotifyQueue) Drop(blockID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if p := q.pending[blockID]; p != nil {
		q.timers.Clear(p.timer)
	}
	delete(q.pending, blockID)
}

func (q *NotifyQueue) Dispose() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, p := range q.pending {
		q.timers.Clear(p.timer)
	}
	q.pending = map[string]*pendingEvent{}
}

func lastN(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}
