package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Timers a test owns: nothing fires until the test says so, and what was asked is there to be read.
type fakeTimers struct {
	mu      sync.Mutex
	next    int
	handles map[int]*scheduled
}

type scheduled struct {
	fn      func()
	d       time.Duration
	cleared bool
	fired   int
}

func newFakeTimers() *fakeTimers { return &fakeTimers{handles: map[int]*scheduled{}} }

func (f *fakeTimers) Set(fn func(), d time.Duration) any {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.handles[f.next] = &scheduled{fn: fn, d: d}
	return f.next
}

func (f *fakeTimers) Clear(handle any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handles[handle.(int)].cleared = true
}

// live: the timers still waiting, as the host would see them (a one-shot timer is spent once it ran).
func (f *fakeTimers) live() map[int]scheduled {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[int]scheduled{}
	for id, s := range f.handles {
		if !s.cleared && s.fired == 0 {
			out[id] = *s
		}
	}
	return out
}

func (f *fakeTimers) fire(id int) {
	f.mu.Lock()
	s := f.handles[id]
	s.fired++
	f.mu.Unlock()
	if s.cleared {
		return
	}
	s.fn()
}

// fireAll runs every waiting timer once, as the host would when its time comes.
func (f *fakeTimers) fireAll() {
	for id := range f.live() {
		f.fire(id)
	}
}

// withDelay: the waiting timer asked for with this delay, or -1.
func (f *fakeTimers) withDelay(d time.Duration) int {
	for id, tm := range f.live() {
		if tm.d == d {
			return id
		}
	}
	return -1
}

// recorder: what callbacks said, safe to read while they are still running.
type recorder struct {
	mu     sync.Mutex
	lines  []string
	calls  int
	called chan string
}

func newRecorder() *recorder { return &recorder{called: make(chan string, 64)} }

func (r *recorder) add(line string) {
	r.mu.Lock()
	r.lines = append(r.lines, line)
	r.mu.Unlock()
	select {
	case r.called <- line:
	default:
	}
}

func (r *recorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *recorder) hit() {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	select {
	case r.called <- "hit":
	default:
	}
}

// waitFor blocks until the recorder has at least n lines, or two seconds pass.
func (r *recorder) waitFor(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for len(r.snapshot()) < n {
		select {
		case <-r.called:
		case <-deadline:
			t.Fatalf("only %v", r.snapshot())
		}
	}
}

// waitCalls blocks until the recorder counted n calls, or two seconds pass.
func (r *recorder) waitCalls(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for r.count() < n {
		select {
		case <-r.called:
		case <-deadline:
			t.Fatalf("only %d calls", r.count())
		}
	}
}

func (f *fakeTimers) timers() Timers { return Timers{Set: f.Set, Clear: f.Clear} }

func TestTurns(t *testing.T) {
	const b = "block:1"
	type harness struct {
		turns *Turns
		adv   func(ms int64)
	}
	setup := func() harness {
		now := int64(1_000_000)
		turns := NewTurns(TurnOptions{RemoteTurnWindowMS: 60_000, DoneSuppressAfterReplyMS: 60_000, Now: func() int64 { return now }})
		return harness{turns, func(ms int64) { now += ms }}
	}
	t.Run("Given a turn typed at the keyboard / When it ends / Then it is silent while monitor is off, and sent once it is on", func(t *testing.T) {
		h := setup()
		h.turns.Started(b)
		if v := h.turns.Finished(b, false); v.Send || v.Reason != "本地发起的轮次结束，未开 monitor，跳过 done" {
			t.Fatalf("%+v", v)
		}
		if v := h.turns.Finished(b, true); !v.Send {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("Given a working that follows an injection within the window / When it ends / Then it was a Feishu-started turn: always sent", func(t *testing.T) {
		h := setup()
		h.turns.Injected(b)
		h.adv(59_000)
		h.turns.Started(b)
		if v := h.turns.Finished(b, false); !v.Send {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("Given an injection older than the window / When a turn starts / Then it is not made remote", func(t *testing.T) {
		h := setup()
		h.turns.Injected(b)
		h.adv(61_000)
		h.turns.Started(b)
		if v := h.turns.Finished(b, false); v.Send {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("Given a Done right behind an agent reply / When it ends / Then it is suppressed; one long after goes out", func(t *testing.T) {
		h := setup()
		h.turns.Injected(b)
		h.turns.Started(b)
		h.turns.AgentPosted(b)
		h.adv(30_000)
		if v := h.turns.Finished(b, false); v.Send || v.Reason != "刚发过 reply/notify，跳过 done" {
			t.Fatalf("%+v", v)
		}
		h.adv(31_000)
		if v := h.turns.Finished(b, false); !v.Send {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("Given the acknowledgement of a monitor broadcast / When it ends / Then it is muted exactly once", func(t *testing.T) {
		h := setup()
		h.turns.Injected(b)
		h.turns.Acknowledged(b)
		h.turns.Started(b)
		if v := h.turns.Finished(b, true); v.Send || v.Reason != "广播触发的确认轮，跳过 done" {
			t.Fatalf("%+v", v)
		}
		h.turns.Started(b)
		if v := h.turns.Finished(b, true); !v.Send {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("Given a broadcast that failed to land / When the turn ends / Then it mutes nothing", func(t *testing.T) {
		h := setup()
		h.turns.Acknowledged(b)
		h.turns.NotAcknowledged(b)
		h.turns.Started(b)
		if v := h.turns.Finished(b, true); !v.Send {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("Given a dropped tab / When it starts again / Then history from before a rebind does not leak into the next turn", func(t *testing.T) {
		h := setup()
		h.turns.Injected(b)
		h.turns.Acknowledged(b)
		h.turns.Drop(b)
		h.turns.Started(b)
		if v := h.turns.Finished(b, false); v.Send {
			t.Fatalf("%+v", v)
		}
	})
}

func TestNotifyQueue(t *testing.T) {
	ev := func(state, updatedAt string) StatusEvent {
		return StatusEvent{SessionID: "s", BlockID: "b", State: state, UpdatedAt: updatedAt, Reason: "report"}
	}
	t.Run("Given a pending status / When a later notifiable status arrives / Then it replaces the pending one", func(t *testing.T) {
		rec := newRecorder()
		q := NewNotifyQueue(20, 20, func(e StatusEvent) error { rec.add(e.State); return nil }, func(string) {}, Timers{})
		q.Push(ev("blocked", "1"))
		q.Push(ev("done", "2"))
		rec.waitFor(t, 1)
		time.Sleep(30 * time.Millisecond)
		if got := strings.Join(rec.snapshot(), ","); got != "done" {
			t.Fatalf("%v", got)
		}
		q.Dispose()
	})
	t.Run("Given a record that vanished / When cancelled / Then only a pending blocked is cancelled, never done or error", func(t *testing.T) {
		var logs []string
		q := NewNotifyQueue(10, 60, func(StatusEvent) error { return nil }, func(m string) { logs = append(logs, m) }, newFakeTimers().timers())
		q.Push(ev("blocked", "1"))
		q.CancelBlocked("b")
		if q.PendingState("b") != "" || len(logs) != 1 || logs[0] != "[b] blocked 已解除（未满 0s），不通知" {
			t.Fatalf("%q %v", q.PendingState("b"), logs)
		}
		q.Push(ev("done", "2"))
		q.CancelBlocked("b")
		if q.PendingState("b") != "done" || len(logs) != 1 {
			t.Fatalf("%q %v", q.PendingState("b"), logs)
		}
	})
	t.Run("Given a blocked that clears within the hold / When the hold passes / Then it is never announced; one that lasts is, after the hold", func(t *testing.T) {
		var flushed []string
		var logs []string
		ft := newFakeTimers()
		q := NewNotifyQueue(10, 60, func(e StatusEvent) error { flushed = append(flushed, e.State); return nil }, func(m string) { logs = append(logs, m) }, ft.timers())
		q.Push(ev("blocked", "1"))
		live := ft.live()
		if len(live) != 1 {
			t.Fatalf("%d timers", len(live))
		}
		for _, s := range live {
			if s.d != 60*time.Millisecond {
				t.Fatalf("a blocked waits %v", s.d)
			}
		}
		q.CancelBlocked("b")
		q.Push(ev("done", "2"))
		for _, s := range ft.live() {
			if s.d != 10*time.Millisecond {
				t.Fatalf("other states wait %v", s.d)
			}
		}
		ft.fireAll()
		if strings.Join(flushed, ",") != "done" {
			t.Fatalf("%v", flushed)
		}
	})
	t.Run("Given a block that is gone / When dropped / Then whatever is pending is discarded", func(t *testing.T) {
		ft := newFakeTimers()
		var flushed []string
		q := NewNotifyQueue(20, 20, func(e StatusEvent) error { flushed = append(flushed, e.State); return nil }, func(string) {}, ft.timers())
		q.Push(ev("error", "1"))
		q.Drop("b")
		if len(ft.live()) != 0 {
			t.Fatal("a timer survived the drop")
		}
	})
	t.Run("Given a flush that fails / When it fails / Then the failure is logged and the queue goes on", func(t *testing.T) {
		rec := newRecorder()
		q := NewNotifyQueue(1, 1, func(StatusEvent) error { return os.ErrDeadlineExceeded }, rec.add, Timers{})
		q.Push(ev("error", "1"))
		rec.waitFor(t, 1)
		if logs := rec.snapshot(); logs[0] != "发送 b error 失败: i/o timeout" {
			t.Fatalf("%v", logs)
		}
		q.Dispose()
	})
}

func TestPickChannel(t *testing.T) {
	c := func(chatID, label string, home bool) Channel {
		return Channel{ChatID: chatID, Label: label, Home: home}
	}
	channels := []Channel{c("oc_a", "PR tracker", false), c("oc_b", "私聊", true), c("oc_c", "Weekly PR", false)}
	t.Run("Given no --to / When picked / Then one channel goes there, several go home, several without home is refused", func(t *testing.T) {
		if ch, err := PickChannel([]Channel{c("oc_a", "A", false)}, "", ""); err != "" || ch.ChatID != "oc_a" {
			t.Fatalf("%+v %q", ch, err)
		}
		if ch, err := PickChannel(channels, "", "oc_b"); err != "" || ch.ChatID != "oc_b" {
			t.Fatalf("%+v %q", ch, err)
		}
		if _, err := PickChannel(channels, "", ""); !strings.Contains(err, "还没设主渠道") {
			t.Fatalf("%q", err)
		}
		if _, err := PickChannel(channels, "", "oc_gone"); !strings.Contains(err, "3 个渠道") {
			t.Fatalf("%q", err)
		}
	})
	t.Run("Given --to / When picked / Then a chat id or home; a label, a substring or anything else is refused with the id list", func(t *testing.T) {
		if ch, err := PickChannel(channels, "oc_c", "oc_b"); err != "" || ch.ChatID != "oc_c" {
			t.Fatalf("%+v %q", ch, err)
		}
		if ch, err := PickChannel(channels, "home", "oc_b"); err != "" || ch.ChatID != "oc_b" {
			t.Fatalf("%+v %q", ch, err)
		}
		if _, err := PickChannel(channels, "PR tracker", "oc_b"); !strings.Contains(err, "PR tracker（oc_a）、私聊（主渠道）（oc_b）、Weekly PR（oc_c）") {
			t.Fatalf("%q", err)
		}
		if _, err := PickChannel(channels, "pr", "oc_b"); !strings.Contains(err, "不是这个终端的渠道 chat_id") {
			t.Fatalf("%q", err)
		}
		if _, err := PickChannel(channels, "home", ""); !strings.Contains(err, "还没设主渠道") {
			t.Fatalf("%q", err)
		}
	})
}

func TestWithinMS(t *testing.T) {
	t.Run("Given a lookup / When bounded / Then the first answer wins", func(t *testing.T) {
		if got := WithinMS(context.Background(), func(context.Context) string { return "fast" }, 60_000, "slow"); got != "fast" {
			t.Fatal(got)
		}
		release := make(chan struct{})
		defer close(release)
		if got := WithinMS(context.Background(), func(context.Context) string { <-release; return "late" }, 5, "slow"); got != "slow" {
			t.Fatal(got)
		}
	})
}

func TestStreamRegistry(t *testing.T) {
	msg := func(n int, at int64) InboundFrame {
		return InboundFrame{MessageID: "om_" + strconv.Itoa(n), Text: "m" + strconv.Itoa(n), At: at}
	}
	ids := func(frames []InboundFrame) string {
		out := make([]string, len(frames))
		for i, f := range frames {
			if f.Type == "message" {
				out[i] = f.MessageID
			} else {
				out[i] = f.Type
			}
		}
		return strings.Join(out, ",")
	}
	t.Run("Given no listener / When messages arrive / Then they wait within bounds; a late listener gets them in order, then live frames", func(t *testing.T) {
		now := int64(1_000_000)
		r := NewStreamRegistry()
		r.max, r.ttlMS, r.now = 3, 1000, func() int64 { return now }
		for i := 1; i <= 5; i++ {
			now += 100
			if r.Push("rex", "oc_a", msg(i, now)) {
				t.Fatal("delivered without a listener")
			}
		}
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{false, 3, 2}) {
			t.Fatalf("%+v", s)
		}
		now += 5000
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{false, 0, 5}) {
			t.Fatalf("%+v", s)
		}
		r.Push("rex", "oc_a", msg(6, now))
		var got []InboundFrame
		sink := NewSink(func(f InboundFrame) { got = append(got, f) })
		buffered, ok := r.Attach("rex", "oc_a", sink)
		if !ok || ids(buffered) != "om_6" {
			t.Fatalf("%v %v", ok, ids(buffered))
		}
		if _, ok := r.Attach("rex", "oc_a", NewSink(func(InboundFrame) {})); ok {
			t.Fatal("a second listener won the slot")
		}
		if !r.Push("rex", "oc_a", msg(7, now)) || ids(got) != "om_7" {
			t.Fatalf("%v", ids(got))
		}
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{true, 0, 5}) {
			t.Fatalf("%+v", s)
		}
		if !r.End("rex", "oc_a", "unbind") || ids(got) != "om_7,end" {
			t.Fatalf("%v", ids(got))
		}
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{}) {
			t.Fatalf("%+v", s)
		}
		if r.End("rex", "oc_a", "again") {
			t.Fatal("nobody was listening")
		}
	})
	t.Run("Given a sink that panics / When a frame is pushed / Then it has lost its listener: the frame is kept for the next one", func(t *testing.T) {
		r := NewStreamRegistry()
		if _, ok := r.Attach("rex", "oc_a", NewSink(func(InboundFrame) { panic("gone") })); !ok {
			t.Fatal("attach refused")
		}
		if r.Push("rex", "oc_a", msg(1, r.now())) {
			t.Fatal("delivered")
		}
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{false, 1, 0}) {
			t.Fatalf("%+v", s)
		}
		buffered, ok := r.Attach("rex", "oc_a", NewSink(func(InboundFrame) {}))
		if !ok || ids(buffered) != "om_1" {
			t.Fatalf("%v %v", ok, ids(buffered))
		}
	})
	t.Run("Given listeners / When detached, ended and forgotten / Then each releases only what it owns", func(t *testing.T) {
		r := NewStreamRegistry()
		var a, b []InboundFrame
		sinkA := NewSink(func(f InboundFrame) { a = append(a, f) })
		r.Attach("rex", "oc_a", sinkA)
		r.Attach("rex", "oc_b", NewSink(func(f InboundFrame) { b = append(b, f) }))
		r.Detach("rex", "oc_a", NewSink(func(InboundFrame) {}))
		if !r.Stats("rex", "oc_a").Listening {
			t.Fatal("another sink released the slot")
		}
		r.Detach("rex", "oc_a", sinkA)
		if r.Stats("rex", "oc_a").Listening {
			t.Fatal("its own sink did not release the slot")
		}
		r.EndAll("bridge 停止")
		if len(a) != 0 || ids(b) != "end" {
			t.Fatalf("%v %v", ids(a), ids(b))
		}
		r.Push("rex", "oc_a", msg(1, r.now()))
		r.Forget("rex", "oc_a")
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{}) {
			t.Fatalf("%+v", s)
		}
	})
	t.Run("Given frames / When written as JSON / Then each kind carries only its own members, in the Bun version's order", func(t *testing.T) {
		hello, _ := json.Marshal(InboundFrame{Type: "hello", ChatID: "oc_a", Profile: "rex", Buffered: 2})
		message, _ := json.Marshal(InboundFrame{Type: "message", ChatID: "oc_a", Profile: "rex", MessageID: "om_1", Text: "hi", At: 7})
		end, _ := json.Marshal(InboundFrame{Type: "end", ChatID: "oc_a", Profile: "rex", Reason: "unbind"})
		for got, want := range map[string]string{
			string(hello):   `{"type":"hello","chatId":"oc_a","profile":"rex","buffered":2}`,
			string(message): `{"type":"message","chatId":"oc_a","profile":"rex","messageId":"om_1","text":"hi","resources":[],"at":7}`,
			string(end):     `{"type":"end","chatId":"oc_a","profile":"rex","reason":"unbind"}`,
		} {
			if got != want {
				t.Errorf("\n got %s\nwant %s", got, want)
			}
		}
	})
	t.Run("Given the 50 messages a slot may keep / When 51 wait for a listener / Then the oldest is dropped and counted", func(t *testing.T) {
		r := NewStreamRegistry()
		for i := 0; i < 51; i++ {
			if r.Push("rex", "oc_a", msg(i, time.Now().UnixMilli())) {
				t.Fatal("delivered without a listener")
			}
		}
		if s := r.Stats("rex", "oc_a"); s != (StreamStats{false, 50, 1}) {
			t.Fatalf("%+v", s)
		}
	})
}

func TestInbox(t *testing.T) {
	t.Run("Given a time / When asked how long until the next local HH:00 / Then today's if it is ahead, else tomorrow's", func(t *testing.T) {
		now := time.Date(2026, 12, 8, 1, 30, 0, 0, time.Local)
		if got := MSUntilNextLocalHour(3, now); got != 90*60*1000 {
			t.Fatalf("%d", got)
		}
		if got := MSUntilNextLocalHour(3, now.Add(2*time.Hour)); got != 84600*1000 { // 03:30: today's has passed
			t.Fatalf("%d", got)
		}
	})
	t.Run("Given a daily task / When scheduled and stopped / Then it runs at the hour and reschedules, and stop ends it", func(t *testing.T) {
		ft := newFakeTimers()
		now := time.Date(2026, 12, 8, 1, 30, 0, 0, time.Local)
		runs := 0
		stop := ScheduleDaily(3, func() { runs++ }, ft.timers(), func() time.Time { return now })
		if len(ft.live()) != 1 {
			t.Fatal("not scheduled")
		}
		ft.fireAll()
		if runs != 1 || len(ft.live()) != 1 {
			t.Fatalf("%d runs, %d timers", runs, len(ft.live()))
		}
		stop()
		stop()
		if len(ft.live()) != 0 {
			t.Fatal("the daily sweep survived stop")
		}
	})
	t.Run("Given files of different ages and a budget / When pruned / Then the expired go and the oldest are evicted until it fits", func(t *testing.T) {
		dir := t.TempDir()
		now := int64(1_700_000_000_000)
		write := func(name string, ageMS int64, size int) string {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
				t.Fatal(err)
			}
			stamp := time.UnixMilli(now - ageMS)
			os.Chtimes(p, stamp, stamp)
			return p
		}
		write("old.txt", 7*24*3600*1000+1, 10) // eight days old: past the seven the inbox keeps
		write("mid.txt", 5000, 700)
		write("new.txt", 1000, 700)
		write("newest.txt", 500, 100)
		os.Mkdir(filepath.Join(dir, "sub"), 0o700)
		if r := PruneInbox(dir, now, 1000); r != (PruneResult{1, 1}) {
			t.Fatalf("%+v", r)
		}
		if _, err := os.Stat(filepath.Join(dir, "mid.txt")); !os.IsNotExist(err) {
			t.Fatal("the oldest was not the one evicted")
		}
		if r := PruneInbox(filepath.Join(dir, "none"), now, -1); r != (PruneResult{}) {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given downloads / When they finish together / Then one sweep follows the debounce, and a second sweeper call joins it", func(t *testing.T) {
		ft := newFakeTimers()
		rec := newRecorder()
		morning := time.Date(2026, 12, 8, 1, 30, 0, 0, time.Local)
		s := NewInboxSweeper(SweeperOptions{Dir: t.TempDir(), MaxBytes: 2 << 20, Timers: ft.timers(), OnLog: rec.add, Now: func() time.Time { return morning },
			Prune: func(string, int64, int64) PruneResult { rec.hit(); return PruneResult{Expired: 1, Evicted: 2} }})
		if id := ft.withDelay(90 * time.Minute); id < 0 { // the nightly sweep waits for three o'clock
			t.Fatalf("%d timers: no nightly sweep", len(ft.live()))
		}
		s.Trigger()
		s.Trigger()
		if id := ft.withDelay(5 * time.Second); id < 0 { // one debounce timer besides the nightly one
			t.Fatalf("%d timers: no debounce", len(ft.live()))
		} else {
			ft.fire(id)
		}
		rec.waitFor(t, 2)
		logs := rec.snapshot()
		if rec.count() != 1 || logs[0] != "inbox 清理：删除 1 个超过 7 天的附件" || logs[1] != "inbox 清理：超出 2 MiB 上限，从最旧的删了 2 个" {
			t.Fatalf("%d calls %v", rec.count(), logs)
		}
		for i := 0; i < 4; i++ {
			go s.Sweep(context.Background())
		}
		rec.waitCalls(t, 2)
		s.Stop()
		if len(ft.live()) != 0 {
			t.Fatal("a timer survived stop")
		}
	})
}
