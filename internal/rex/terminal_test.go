package rex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	fakeSession = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d"
	fakeBlock   = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2"
	fakeBlock2  = "block:01a1976e-0ddc-0ddc-8396-019bd8dd86d2"
	fakeCWD     = "/tmp/rlb-rex-terminal/repo"
)

// Three behaviours matter to injection: is the tab there, who owns the prompt, what is on screen.
type fakeRexAPI struct {
	mu       sync.Mutex
	alive    bool
	ownerPID *int
	screen   func() string
	sent     []string
	keys     []string
	onSend   func(string)
	onKey    func(blockID, key string)
	status   func(blockID string) *ProgramStatus
	// statusErr, processErr: what a tab that is gone makes the other two calls answer; inspectErr: `rex`
	// itself failing to say whether the tab is there.
	statusErr, processErr error
	inspectErr            error
	// onRead: called at the start of InspectBlock, ProgramStatus and BlockProcess.
	onRead  func()
	capture func(blockID string) (string, error)
	process func() *ProcessInfo
}

func newFakeRexAPI() *fakeRexAPI {
	owner := 4242
	return &fakeRexAPI{alive: true, ownerPID: &owner, screen: func() string { return "" }, process: func() *ProcessInfo {
		return &ProcessInfo{Foreground: &ProcInfo{PID: 4242, Name: "node", Argv0: "pi", Cwd: fakeCWD}}
	}}
}

func (f *fakeRexAPI) InspectBlock(context.Context, string, string) (*InspectResult, error) {
	if f.onRead != nil {
		f.onRead()
	}
	if f.inspectErr != nil {
		return nil, f.inspectErr
	}
	if !f.alive {
		return nil, nil
	}
	return &InspectResult{SessionID: fakeSession, Block: BlockInfo{BlockID: fakeBlock, Label: "shell", Flavor: "t", WindowID: "w"}}, nil
}

func (f *fakeRexAPI) ProgramStatus(_ context.Context, blockID, _ string) (*ProgramStatus, error) {
	if f.onRead != nil {
		f.onRead()
	}
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if f.status != nil {
		return f.status(blockID), nil
	}
	var owner *struct {
		PID  int    `json:"pid"`
		Name string `json:"name"`
	}
	if f.ownerPID != nil {
		owner = &struct {
			PID  int    `json:"pid"`
			Name string `json:"name"`
		}{PID: *f.ownerPID}
	}
	return &ProgramStatus{Records: []StatusRecord{{State: "idle", UpdatedAt: "2026-11-25T10:00:00.000000+08:00", Owner: owner}}}, nil
}

func (f *fakeRexAPI) BlockProcess(context.Context, string, string) (*ProcessInfo, error) {
	if f.onRead != nil {
		f.onRead()
	}
	if f.processErr != nil {
		return nil, f.processErr
	}
	return f.process(), nil
}

func (f *fakeRexAPI) Capture(_ context.Context, blockID, _ string) (string, error) {
	if f.capture != nil {
		return f.capture(blockID)
	}
	return f.screen(), nil
}

func (f *fakeRexAPI) Send(_ context.Context, _, _, text string) error {
	f.mu.Lock()
	f.sent = append(f.sent, text)
	f.mu.Unlock()
	if f.onSend != nil {
		f.onSend(text)
	}
	return nil
}

func (f *fakeRexAPI) SendKey(_ context.Context, blockID, _, key string) error {
	f.mu.Lock()
	f.keys = append(f.keys, key)
	f.mu.Unlock()
	if f.onKey != nil {
		f.onKey(blockID, key)
	}
	return nil
}

func (f *fakeRexAPI) sentTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

func (f *fakeRexAPI) pressed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.keys...)
}

// plain: the idle record with the tab's owner, without going through the stub that counts.
func plain(f *fakeRexAPI) *ProgramStatus {
	s, _ := (&fakeRexAPI{ownerPID: f.ownerPID}).ProgramStatus(context.Background(), "", "")
	return s
}

func newTestTerminal(api RexAPI, verifyMS int64) *Terminal {
	return NewTerminal(api, TerminalOptions{SubmitDelayMS: 1, SubmitVerifyMS: verifyMS, Log: func(string) {}})
}

func joinItems(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ", "
		}
		out += s
	}
	return out
}

func TestTerminalInject(t *testing.T) {
	t.Run("Given text with newlines, tabs, control characters / When injected / Then one line of printable text is typed: the rest never lands", func(t *testing.T) {
		f := newFakeRexAPI()
		f.screen = func() string { return "❯ " }
		term := newTestTerminal(f, 30)
		ctx := context.Background()
		if r, _ := term.Inject(ctx, fakeBlock, fakeSession, "a\nb"); !r.OK || joinItems(f.sentTexts()) != "a b" {
			t.Fatalf("%+v %v", r, f.sentTexts())
		}
		term.Inject(ctx, fakeBlock, fakeSession, "a\tb")
		if sent := f.sentTexts(); len(sent) != 2 || sent[1] != "a b" {
			t.Fatalf("%v", sent)
		}
		if r, _ := term.Inject(ctx, fakeBlock, fakeSession, "\x03\x1b\n\t"); r.OK || r.Reason != "没有可注入的文字" {
			t.Fatalf("%+v", r)
		}
		if len(f.sentTexts()) != 2 {
			t.Fatal("nothing printable was typed anyway")
		}
	})
	t.Run("Given a draft still in the input box after Enter / When injected / Then Enter is pressed once more", func(t *testing.T) {
		f := newFakeRexAPI()
		screen := "❯ hello stuck"
		f.screen = func() string { return screen }
		enters := 0
		f.onKey = func(_, key string) {
			if key == "enter" {
				enters++
				if enters == 2 {
					screen = "done"
				}
			}
		}
		if r, _ := newTestTerminal(f, 5000).Inject(context.Background(), fakeBlock, fakeSession, "hello stuck"); !r.OK {
			t.Fatalf("%+v", r)
		}
		if keys := f.pressed(); joinItems(keys) != "enter, enter" {
			t.Fatalf("%v", keys)
		}
	})
	t.Run("Given a draft that survives two Enters / When injected / Then it gives up with a clear reason", func(t *testing.T) {
		f := newFakeRexAPI()
		f.screen = func() string { return "❯ hello stuck" }
		r, _ := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "hello stuck")
		if r.OK || r.Reason != "按了两次回车，输入框里仍有文字（可能未提交），请到终端看一眼" {
			t.Fatalf("%+v", r)
		}
		if keys := f.pressed(); joinItems(keys) != "enter, enter" {
			t.Fatalf("%v", keys)
		}
	})
	t.Run("Given a 7501 owner that is no longer the foreground process / When injected / Then it refuses: a reply never lands in a bare shell", func(t *testing.T) {
		f := newFakeRexAPI()
		other := 999
		f.ownerPID = &other
		r, _ := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "rm -rf /")
		if r.OK || r.Reason != "agent 已退出，未注入" || len(f.sentTexts()) != 0 {
			t.Fatalf("%+v %v", r, f.sentTexts())
		}
	})
	t.Run("Given a record with no owner / When injected / Then it refuses the same way", func(t *testing.T) {
		f := newFakeRexAPI()
		f.ownerPID = nil
		if r, _ := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "hi"); r.OK || r.Reason != "agent 已退出，未注入" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a tab that is gone / When injected / Then it is reported as such", func(t *testing.T) {
		f := newFakeRexAPI()
		f.alive = false
		r, _ := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "hi")
		if r.OK || !r.Gone || r.Reason != "终端已退出" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a tab that is gone, so that its status and process cannot be read either / When injected / Then it is still reported gone, not failed", func(t *testing.T) {
		f := newFakeRexAPI()
		f.alive = false
		f.statusErr = errors.New("block not found")
		f.processErr = errors.New("block not found")
		r, err := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "hi")
		if err != nil || r.OK || !r.Gone || r.Reason != "终端已退出" {
			t.Fatalf("%+v %v", r, err)
		}
	})
	t.Run("Given a `rex` that cannot say whether the tab is there / When injected / Then it fails, and the tab is not reported gone", func(t *testing.T) {
		f := newFakeRexAPI()
		f.inspectErr = errors.New("rex 挂了")
		r, err := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "hi")
		if err == nil || err.Error() != "rex 挂了" || r.Gone || r.OK {
			t.Fatalf("%+v %v", r, err)
		}
	})
	t.Run("Given an injection / When the pre-send checks run / Then all three reads are in flight at once", func(t *testing.T) {
		f := newFakeRexAPI()
		var entered atomic.Int32
		allIn := make(chan struct{})
		f.onRead = func() {
			if entered.Add(1) == 3 {
				close(allIn)
			}
			select {
			case <-allIn:
			case <-time.After(500 * time.Millisecond):
				t.Errorf("only %d of the three reads were in flight at once", entered.Load())
			}
		}
		term := newTestTerminal(f, 5000)
		f.onKey = func(blockID, _ string) { term.NotifyState(blockID, "working") }
		if r, err := term.Inject(context.Background(), fakeBlock, fakeSession, "hello"); err != nil || !r.OK {
			t.Fatalf("%+v %v", r, err)
		}
		if got := entered.Load(); got != 3 {
			t.Fatalf("expected 3 reads, got %d", got)
		}
	})
	t.Run("Given two injections into one tab at once / When they run / Then the second is typed only after the first was submitted", func(t *testing.T) {
		f := newFakeRexAPI()
		var mu sync.Mutex
		var order []string
		f.onSend = func(text string) { mu.Lock(); order = append(order, "send "+text); mu.Unlock() }
		f.onKey = func(_, _ string) { mu.Lock(); order = append(order, "enter"); mu.Unlock() }
		term := newTestTerminal(f, 30)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if r, _ := term.Inject(context.Background(), fakeBlock, fakeSession, "first"); !r.OK {
				t.Errorf("%+v", r)
			}
		}()
		deadline := time.Now().Add(2 * time.Second)
		for term.Queued() != 1 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		go func() {
			defer wg.Done()
			if r, _ := term.Inject(context.Background(), fakeBlock, fakeSession, "second"); !r.OK {
				t.Errorf("%+v", r)
			}
		}()
		wg.Wait()
		if joinItems(order) != "send first, enter, send second, enter" {
			t.Fatalf("%v", order)
		}
		if term.Queued() != 0 {
			t.Fatalf("%d tabs still queued", term.Queued())
		}
	})
	t.Run("Given a tab whose screen cannot be read after Enter / When injected / Then the tab is reported gone", func(t *testing.T) {
		f := newFakeRexAPI()
		f.capture = func(string) (string, error) { return "", errors.New("block not found") }
		r, _ := newTestTerminal(f, 30).Inject(context.Background(), fakeBlock, fakeSession, "hi")
		if r.OK || !r.Gone {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given sixteen injections into one tab at once / While each sits inside `rex send` until released / Then never two are inside rex together, and every Enter follows its own send", func(t *testing.T) {
		const total = 16
		f := newFakeRexAPI()
		term := newTestTerminal(f, 5000)
		gates := make(chan chan struct{}, total)
		var mu sync.Mutex
		var order []string
		var spans [][2]int64
		var clock, inside, peak int64
		f.onSend = func(text string) {
			mu.Lock()
			clock++
			spans = append(spans, [2]int64{clock, 0})
			inside++
			if inside > peak {
				peak = inside
			}
			order = append(order, "send")
			mu.Unlock()
			gate := make(chan struct{})
			gates <- gate
			<-gate
			mu.Lock()
			clock++
			spans[len(spans)-1][1] = clock
			inside--
			mu.Unlock()
		}
		f.onKey = func(blockID, _ string) {
			mu.Lock()
			order = append(order, "enter")
			mu.Unlock()
			term.NotifyState(blockID, "working")
		}
		var wg sync.WaitGroup
		texts := make([]string, total)
		for i := range texts {
			texts[i] = fmt.Sprintf("message %d", i)
		}
		for _, text := range texts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if r, _ := term.Inject(context.Background(), fakeBlock, fakeSession, text); !r.OK {
					t.Errorf("%s: %+v", text, r)
				}
			}()
		}
		for released := 0; released < total; released++ {
			var gate chan struct{}
			select {
			case gate = <-gates:
			case <-time.After(10 * time.Second):
				t.Fatalf("only %d of %d injections reached rex", released, total)
			}
			mu.Lock()
			insideNow := inside
			mu.Unlock()
			if insideNow != 1 {
				t.Fatalf("with injection %d inside rex, %d are inside: %v", released+1, insideNow, spans)
			}
			close(gate)
		}
		wg.Wait()
		slices.SortFunc(spans, func(a, b [2]int64) int { return int(a[0] - b[0]) })
		for i, span := range spans {
			if span[1] <= span[0] {
				t.Fatalf("injection %d never left rex: %v", i, spans)
			}
			if i > 0 && span[0] < spans[i-1][1] {
				t.Fatalf("injections %d and %d were inside rex together: %v", i-1, i, spans)
			}
		}
		if peak != 1 {
			t.Fatalf("%d injections inside rex at once", peak)
		}
		if len(order) != 2*total {
			t.Fatalf("%d steps for %d injections: %v", len(order), total, order)
		}
		for i, step := range order {
			want := "send"
			if i%2 == 1 {
				want = "enter"
			}
			if step != want {
				t.Fatalf("step %d is %s, not %s: %v", i, step, want, order)
			}
		}
		if term.Queued() != 0 || len(f.sentTexts()) != total || len(f.pressed()) != total {
			t.Fatalf("queued %d, sent %d, pressed %d", term.Queued(), len(f.sentTexts()), len(f.pressed()))
		}
	})
	t.Run("Given a tab whose foreground is now a shell / When injected / Then nothing is typed or submitted, and the tab is not reported gone", func(t *testing.T) {
		f := newFakeRexAPI()
		f.process = func() *ProcessInfo { return &ProcessInfo{Foreground: &ProcInfo{PID: 1, Name: "zsh"}} }
		var drafts int
		term := NewTerminal(f, TerminalOptions{BeforeSubmit: func(string) func(bool) { drafts++; return func(bool) {} }, Log: func(string) {}})
		r, err := term.Inject(context.Background(), fakeBlock, fakeSession, "hi")
		if err != nil || r.OK || r.Gone || r.Reason != "agent 已退出，未注入" {
			t.Fatalf("%+v %v", r, err)
		}
		if len(f.sentTexts()) != 0 || len(f.pressed()) != 0 || drafts != 0 {
			t.Fatalf("sent %v, pressed %v, drafts %d", f.sentTexts(), f.pressed(), drafts)
		}
	})
}

type fakeSubmitRexAPI struct {
	*fakeRexAPI
	submitted    []string
	submitErr    error
	onSendSubmit func(blockID, text string)
}

func (f *fakeSubmitRexAPI) SendSubmit(_ context.Context, blockID, _, text string) error {
	f.mu.Lock()
	f.submitted = append(f.submitted, text)
	err := f.submitErr
	f.mu.Unlock()
	if f.onSendSubmit != nil {
		f.onSendSubmit(blockID, text)
	}
	return err
}

func (f *fakeSubmitRexAPI) submittedTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.submitted...)
}

func TestTerminalSendSubmit(t *testing.T) {
	t.Run("Given a rex that supports --submit / When injected / Then SendSubmit runs without SubmitDelayMS or SendKey and BeforeSubmit and waiter are armed before it returns", func(t *testing.T) {
		f := &fakeSubmitRexAPI{fakeRexAPI: newFakeRexAPI()}
		f.screen = func() string { return "❯ stuck" }
		var events []string
		var slept []time.Duration
		term := NewTerminal(f, TerminalOptions{
			SubmitDelayMS:  1200,
			SubmitVerifyMS: 5000,
			Log:            func(string) {},
			Sleep:          func(d time.Duration) { slept = append(slept, d) },
			BeforeSubmit: func(string) func(bool) {
				events = append(events, "before")
				return func(ok bool) {
					if ok {
						events = append(events, "finish:ok")
					} else {
						events = append(events, "finish:fail")
					}
				}
			},
		})
		f.onSendSubmit = func(blockID, _ string) {
			events = append(events, "submit")
			term.NotifyState(blockID, "working")
		}
		r, err := term.Inject(context.Background(), fakeBlock, fakeSession, "hello")
		if err != nil || !r.OK {
			t.Fatalf("%+v %v", r, err)
		}
		if len(f.submittedTexts()) != 1 || f.submittedTexts()[0] != "hello" {
			t.Fatalf("submitted = %v", f.submittedTexts())
		}
		if len(f.sentTexts()) != 0 || len(f.pressed()) != 0 || len(slept) != 0 {
			t.Fatalf("unexpected fallback: sent=%v keys=%v slept=%v", f.sentTexts(), f.pressed(), slept)
		}
		if joinItems(events) != "before, submit, finish:ok" {
			t.Fatalf("events = %v", events)
		}
	})
	t.Run("Given a rex without --submit / When injected twice / Then the first falls back to Send+Sleep+SendKey with clean BeforeSubmit and the second skips SendSubmit", func(t *testing.T) {
		f := &fakeSubmitRexAPI{fakeRexAPI: newFakeRexAPI(), submitErr: ErrSubmitUnsupported}
		var events []string
		var slept []time.Duration
		var logs []string
		term := NewTerminal(f, TerminalOptions{
			SubmitDelayMS:  1200,
			SubmitVerifyMS: 5000,
			Log:            func(m string) { logs = append(logs, m) },
			Sleep: func(d time.Duration) {
				slept = append(slept, d)
				events = append(events, "sleep")
			},
			BeforeSubmit: func(string) func(bool) {
				events = append(events, "before")
				return func(ok bool) {
					if ok {
						events = append(events, "finish:ok")
					} else {
						events = append(events, "finish:cancel")
					}
				}
			},
		})
		f.onSend = func(string) { events = append(events, "send") }
		f.onKey = func(blockID, _ string) {
			events = append(events, "key")
			term.NotifyState(blockID, "working")
		}
		for _, text := range []string{"first", "second"} {
			if r, err := term.Inject(context.Background(), fakeBlock, fakeSession, text); err != nil || !r.OK {
				t.Fatalf("%s: %+v %v", text, r, err)
			}
		}
		if len(f.submittedTexts()) != 1 {
			t.Fatalf("expected SendSubmit probed once, got %v", f.submittedTexts())
		}
		if joinItems(f.sentTexts()) != "first, second" || joinItems(f.pressed()) != "enter, enter" {
			t.Fatalf("sent=%v keys=%v", f.sentTexts(), f.pressed())
		}
		if len(slept) != 2 || slept[0] != 1200*time.Millisecond || len(logs) != 1 {
			t.Fatalf("slept=%v logs=%v", slept, logs)
		}
		if joinItems(events) != "before, finish:cancel, send, sleep, before, key, finish:ok, send, sleep, before, key, finish:ok" {
			t.Fatalf("events = %v", events)
		}
	})
	t.Run("Given a TUI that drops Enter after --submit / When injected / Then attempt two sleeps and presses SendKey without re-pasting text", func(t *testing.T) {
		f := &fakeSubmitRexAPI{fakeRexAPI: newFakeRexAPI()}
		screen := "❯ hello stuck"
		f.screen = func() string { return screen }
		var slept []time.Duration
		term := NewTerminal(f, TerminalOptions{
			SubmitDelayMS:  1200,
			SubmitVerifyMS: 30,
			Log:            func(string) {},
			Sleep:          func(d time.Duration) { slept = append(slept, d) },
		})
		f.onKey = func(_, key string) {
			if key == "enter" {
				screen = "done"
			}
		}
		if r, err := term.Inject(context.Background(), fakeBlock, fakeSession, "hello stuck"); err != nil || !r.OK {
			t.Fatalf("%+v %v", r, err)
		}
		if len(f.submittedTexts()) != 1 || len(f.sentTexts()) != 0 || joinItems(f.pressed()) != "enter" {
			t.Fatalf("submitted=%v sent=%v keys=%v", f.submittedTexts(), f.sentTexts(), f.pressed())
		}
		if len(slept) != 1 || slept[0] != 1200*time.Millisecond {
			t.Fatalf("slept=%v", slept)
		}
	})
	t.Run("Given SendSubmit failing with a real error / When injected / Then it fails without falling back to Send and keeps --submit enabled", func(t *testing.T) {
		f := &fakeSubmitRexAPI{fakeRexAPI: newFakeRexAPI(), submitErr: errors.New("rex timeout")}
		var finished []bool
		term := NewTerminal(f, TerminalOptions{
			SubmitDelayMS:  1200,
			SubmitVerifyMS: 30,
			Log:            func(string) {},
			BeforeSubmit: func(string) func(bool) {
				return func(ok bool) { finished = append(finished, ok) }
			},
		})
		if r, err := term.Inject(context.Background(), fakeBlock, fakeSession, "first"); err == nil || err.Error() != "rex timeout" || r.OK {
			t.Fatalf("%+v %v", r, err)
		}
		if len(f.sentTexts()) != 0 || len(finished) != 1 || finished[0] {
			t.Fatalf("sent=%v finished=%v", f.sentTexts(), finished)
		}
		f.submitErr = nil
		f.onSendSubmit = func(blockID, _ string) { term.NotifyState(blockID, "working") }
		if r, err := term.Inject(context.Background(), fakeBlock, fakeSession, "second"); err != nil || !r.OK {
			t.Fatalf("%+v %v", r, err)
		}
		if len(f.submittedTexts()) != 2 {
			t.Fatalf("expected second injection to still use SendSubmit, got %v", f.submittedTexts())
		}
	})
}

func TestTerminalWorkspace(t *testing.T) {
	t.Run("Given a tab / When asked for its workspace / Then the nearest directory with .git, labelled by its basename", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "repo")
		if err := os.MkdirAll(filepath.Join(root, "packages", "a"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		f := newFakeRexAPI()
		f.process = func() *ProcessInfo {
			return &ProcessInfo{Foreground: &ProcInfo{PID: 1, Name: "zsh", Cwd: filepath.Join(root, "packages", "a")}}
		}
		ws, err := newTestTerminal(f, 30).Workspace(context.Background(), fakeBlock, fakeSession)
		if err != nil || ws != (Workspace{root, "repo"}) {
			t.Fatalf("%+v %v", ws, err)
		}
		tmp := t.TempDir()
		if WorkspaceRoot(tmp, nil) != tmp { // no .git anywhere above: the cwd itself
			t.Fatal(WorkspaceRoot(tmp, nil))
		}
	})
	t.Run("Given a tab that is gone / When asked for its workspace / Then it is an error naming the tab", func(t *testing.T) {
		f := newFakeRexAPI()
		f.alive = false
		if _, err := newTestTerminal(f, 30).Workspace(context.Background(), fakeBlock, fakeSession); err == nil || err.Error() != "窗格 "+fakeBlock+" 不存在" {
			t.Fatalf("%v", err)
		}
	})
}

func TestTerminalSubmitVerification(t *testing.T) {
	t.Run("Given the state moving on the event stream / When Enter is pressed / Then that confirms the submission: nothing is spawned beyond the Enter", func(t *testing.T) {
		f := newFakeRexAPI()
		f.screen = func() string { return "❯ hello" }
		statuses, captures := 0, 0
		f.status = func(string) *ProgramStatus { statuses++; return plain(f) }
		f.capture = func(string) (string, error) { captures++; return f.screen(), nil }
		term := newTestTerminal(f, 5000)
		f.onKey = func(blockID, _ string) {
			if blockID == fakeBlock {
				go func() { time.Sleep(2 * time.Millisecond); term.NotifyState(fakeBlock, "working") }()
			}
		}
		if r, _ := term.Inject(context.Background(), fakeBlock, fakeSession, "hello"); !r.OK {
			t.Fatalf("%+v", r)
		}
		if statuses != 1 || captures != 0 { // the check before typing
			t.Fatalf("%d statuses, %d captures", statuses, captures)
		}
	})
	t.Run("Given no word from the stream / When the poll runs / Then it asks the light question first, and reads the screen only while the state stands still", func(t *testing.T) {
		f := newFakeRexAPI()
		f.screen = func() string { return "❯ hello" } // the draft never leaves the box
		statuses, captures := 0, 0
		f.status = func(string) *ProgramStatus {
			statuses++
			owner := 4242
			state := "idle"
			if statuses >= 3 {
				state = "working"
			}
			return &ProgramStatus{Records: []StatusRecord{{State: state, UpdatedAt: "2026-11-25T10:00:00.000000+08:00", Owner: &struct {
				PID  int    `json:"pid"`
				Name string `json:"name"`
			}{PID: owner}}}}
		}
		f.capture = func(string) (string, error) { captures++; return f.screen(), nil }
		if r, _ := newTestTerminal(f, 5000).Inject(context.Background(), fakeBlock, fakeSession, "hello"); !r.OK {
			t.Fatalf("%+v", r)
		}
		if statuses != 3 || captures != 1 { // before typing, on the first poll, on the second; the second poll never got as far as the screen
			t.Fatalf("%d statuses, %d captures", statuses, captures)
		}
		if keys := f.pressed(); joinItems(keys) != "enter" {
			t.Fatalf("%v", keys)
		}
	})
	t.Run("Given another tab's state, or the same state again / When reported / Then it is not the answer", func(t *testing.T) {
		f := newFakeRexAPI()
		f.screen = func() string { return "done" }
		statuses := 0
		f.status = func(string) *ProgramStatus { statuses++; return plain(f) }
		term := newTestTerminal(f, 5000)
		f.onKey = func(_, _ string) {
			term.NotifyState("block:somewhere-else", "working")
			term.NotifyState(fakeBlock, "idle")
		}
		if r, _ := term.Inject(context.Background(), fakeBlock, fakeSession, "hello"); !r.OK { // the poll found the draft gone
			t.Fatalf("%+v", r)
		}
		if statuses != 2 {
			t.Fatalf("%d statuses", statuses)
		}
	})
	t.Run("Given two tabs injected at once / When each waits for its own state / Then neither polls, whichever is answered first", func(t *testing.T) {
		f := newFakeRexAPI()
		f.screen = func() string { return "❯ hello" }
		var mu sync.Mutex
		statuses := map[string]int{}
		f.status = func(blockID string) *ProgramStatus {
			mu.Lock()
			statuses[blockID]++
			mu.Unlock()
			return plain(f)
		}
		f.capture = func(string) (string, error) {
			return "", errors.New("the screen must not be read when the stream answers")
		}
		term := newTestTerminal(f, 5000)
		f.onKey = func(blockID, _ string) {
			go func() {
				time.Sleep(5 * time.Millisecond) // both tabs are waiting by now
				if blockID == fakeBlock2 {
					term.NotifyState(fakeBlock2, "working")
					return
				}
				time.Sleep(20 * time.Millisecond)
				term.NotifyState(fakeBlock, "working")
			}()
		}
		if term.Queued() != 0 {
			t.Fatal("something is queued on a fresh terminal")
		}
		type outcome struct {
			r   InjectResult
			err error
		}
		done := make(chan outcome, 2)
		for _, block := range []string{fakeBlock, fakeBlock2} {
			go func() {
				r, err := term.Inject(context.Background(), block, fakeSession, "to "+block)
				done <- outcome{r, err}
			}()
		}
		deadline := time.Now().Add(2 * time.Second)
		for term.Queued() != 2 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if term.Queued() != 2 {
			t.Fatalf("%d tabs queued", term.Queued())
		}
		for i := 0; i < 2; i++ {
			o := <-done
			if o.err != nil || !o.r.OK {
				t.Fatalf("%+v %v", o.r, o.err)
			}
		}
		mu.Lock()
		defer mu.Unlock()
		if statuses[fakeBlock] != 1 || statuses[fakeBlock2] != 1 { // each asked once, before typing: the stream did the rest
			t.Fatalf("%v", statuses)
		}
		if term.Queued() != 0 {
			t.Fatalf("%d tabs still queued", term.Queued())
		}
	})
}
