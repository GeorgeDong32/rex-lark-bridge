package bridge

import (
	"sync"
	"time"
)

// Timers the bridge runs on; the host's when left out. A test hands in its own and reads the schedule.
type Timers struct {
	Set   func(fn func(), d time.Duration) any
	Clear func(handle any)
}

var BackgroundTimers = Timers{
	Set: func(fn func(), d time.Duration) any {
		return time.AfterFunc(d, fn)
	},
	Clear: func(handle any) {
		if t, ok := handle.(*time.Timer); ok {
			t.Stop()
		}
	},
}

func (t Timers) orBackground() Timers {
	if t.Set == nil || t.Clear == nil {
		return BackgroundTimers
	}
	return t
}

// Who started the turn in a tab, and whether its end deserves a Done card. The Bridge reports what happened
// (a line landed, the agent posted, a broadcast was acknowledged, work started) and asks one question when
// the turn ends; the rule lives here and nowhere else.
type TurnOptions struct {
	// A `working` that starts this soon after an injection counts as a Feishu-started turn.
	RemoteTurnWindowMS int64
	// Skip the Done when the agent already posted a reply or notice this recently: no stacked cards.
	DoneSuppressAfterReplyMS int64
	Now                      func() int64
}

type DoneVerdict struct {
	Send   bool
	Reason string
}

type turnState struct {
	injectedAt    *int64
	agentPostedAt *int64
	remoteStart   *int64
	// The next Done is just the acknowledgement of a monitor broadcast.
	ack bool
}

type Turns struct {
	opts  TurnOptions
	mu    sync.Mutex
	turns map[string]*turnState
}

func NewTurns(opts TurnOptions) *Turns {
	if opts.Now == nil {
		opts.Now = func() int64 { return time.Now().UnixMilli() }
	}
	return &Turns{opts: opts, turns: map[string]*turnState{}}
}

func (t *Turns) of(blockID string) *turnState {
	s, ok := t.turns[blockID]
	if !ok {
		s = &turnState{}
		t.turns[blockID] = s
	}
	return s
}

// Injected reserves the next working transition before Enter can trigger it.
func (t *Turns) Injected(blockID string) func(bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	at := t.opts.Now()
	s := t.of(blockID)
	previous := s.injectedAt
	s.injectedAt = &at
	return func(landed bool) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if landed {
			at = t.opts.Now()
		} else if s.injectedAt == &at {
			s.injectedAt = previous
		} else if s.remoteStart == &at {
			s.remoteStart = nil
		}
	}
}

// AgentPosted: the agent posted a reply or notice into its group.
func (t *Turns) AgentPosted(blockID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	at := t.opts.Now()
	t.of(blockID).agentPostedAt = &at
}

// Acknowledged: the tab was idle when told the user left; its next Done is the acknowledgement, mute it.
func (t *Turns) Acknowledged(blockID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.of(blockID).ack = true
}

// NotAcknowledged: that line did not land after all: the next Done is a real one.
func (t *Turns) NotAcknowledged(blockID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.of(blockID).ack = false
}

// Started: the tab entered `working`; decide who started this turn.
func (t *Turns) Started(blockID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.of(blockID)
	s.remoteStart = nil
	if s.injectedAt != nil && t.opts.Now()-*s.injectedAt < t.opts.RemoteTurnWindowMS {
		s.remoteStart = s.injectedAt
	}
	s.injectedAt = nil
}

// Finished: the turn ended. `monitorOn` is the machine-wide switch that also lets locally started turns through.
func (t *Turns) Finished(blockID string, monitorOn bool) DoneVerdict {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.of(blockID)
	if s.ack {
		s.ack = false
		return DoneVerdict{Reason: "广播触发的确认轮，跳过 done"}
	}
	if s.remoteStart == nil && !monitorOn {
		return DoneVerdict{Reason: "本地发起的轮次结束，未开 monitor，跳过 done"}
	}
	if s.agentPostedAt != nil && t.opts.Now()-*s.agentPostedAt < t.opts.DoneSuppressAfterReplyMS {
		return DoneVerdict{Reason: "刚发过 reply/notify，跳过 done"}
	}
	return DoneVerdict{Send: true}
}

// Drop: the tab is gone or unbound.
func (t *Turns) Drop(blockID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.turns, blockID)
}
