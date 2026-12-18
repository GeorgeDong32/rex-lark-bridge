package rex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/jstext"
)

// Everything the bridge does to one Rex terminal tab: find its workspace, read its screen, and type one
// line into it safely. `Cli` is the only thing that spawns `rex`; this is the only place that decides what
// gets typed (control characters never reach a TUI) and whether an Enter landed.

const promptLineProbeChars = 20

// How long the event stream is given to answer before the first poll; polls then come this far apart.
const (
	SubmitEventGraceMS = 200
	SubmitPollMS       = 600
)

type InjectResult struct {
	OK     bool
	Reason string
	// Gone: the tab is gone, nothing left to inject into.
	Gone bool
}

// WorkspaceRoot is the nearest directory containing `.git`, else the start itself.
func WorkspaceRoot(cwd string, exists func(string) bool) string {
	start, err := filepath.Abs(cwd)
	if err != nil {
		start = filepath.Clean(cwd)
	}
	dir := start
	for {
		if exists == nil {
			if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
				return dir
			}
		} else if exists(filepath.Join(dir, ".git")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return start
		}
		dir = parent
	}
}

type Workspace struct {
	Path  string
	Label string
}

type TerminalOptions struct {
	SubmitDelayMS  int64
	SubmitVerifyMS int64
	Log            func(string)
	Sleep          func(time.Duration)
	Now            func() int64
	// The status event can arrive before SendKey returns. Register once per draft and settle it before the next injection.
	BeforeSubmit func(blockID string) func(landed bool)
}

// EventSource is the `rex events` stream, as the watcher reads it.
type EventSource interface {
	Events(ctx context.Context, errp *error) func(yield func(string) bool)
}

// RexAPI is what a terminal needs of the `rex` CLI; `*Cli` is the real one and the tests have their own.
type RexAPI interface {
	InspectBlock(ctx context.Context, blockID, sessionID string) (*InspectResult, error)
	ProgramStatus(ctx context.Context, blockID, sessionID string) (*ProgramStatus, error)
	BlockProcess(ctx context.Context, blockID, sessionID string) (*ProcessInfo, error)
	Capture(ctx context.Context, blockID, sessionID string) (string, error)
	Send(ctx context.Context, blockID, sessionID, text string) error
	SendKey(ctx context.Context, blockID, sessionID, key string) error
}

// ErrSubmitUnsupported means the installed `rex` CLI does not support `rex send --submit`.
var ErrSubmitUnsupported = errors.New("rex send 不支持 --submit")

// Submitter is an optional RexAPI capability that pastes text and presses Enter in one atomic write.
type Submitter interface {
	SendSubmit(ctx context.Context, blockID, sessionID, text string) error
}

type Terminal struct {
	api  RexAPI
	opts TerminalOptions

	submitUnsupported atomic.Bool

	mu      sync.Mutex
	chains  map[string]*chain
	waiters map[string]*waiter
}

// A tab's injections run one after another; the entry is kept only while something is queued on it.
type chain struct {
	mu   sync.Mutex
	refs int
}

// Each tab's injection waiting for the event stream's word: one per tab, injections into a tab being serialized.
type waiter struct {
	stateBefore string
	moved       chan struct{}
	once        sync.Once
}

func NewTerminal(api RexAPI, opts TerminalOptions) *Terminal {
	if opts.Log == nil {
		opts.Log = func(string) {}
	}
	if opts.Sleep == nil {
		opts.Sleep = func(d time.Duration) {
			if d > 0 {
				time.Sleep(d)
			}
		}
	}
	if opts.Now == nil {
		opts.Now = func() int64 { return time.Now().UnixMilli() }
	}
	return &Terminal{api: api, opts: opts, chains: map[string]*chain{}, waiters: map[string]*waiter{}}
}

// Run `fn` after everything already queued for this tab.
func (t *Terminal) serialize(blockID string, fn func() (InjectResult, error)) (InjectResult, error) {
	t.mu.Lock()
	c := t.chains[blockID]
	if c == nil {
		c = &chain{}
		t.chains[blockID] = c
	}
	c.refs++
	t.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	defer func() {
		t.mu.Lock()
		c.refs--
		if c.refs == 0 && t.chains[blockID] == c {
			delete(t.chains, blockID)
		}
		t.mu.Unlock()
	}()
	return fn()
}

// Queued: tabs with an injection running or waiting its turn; nothing is kept for a tab once its work is done.
func (t *Terminal) Queued() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.chains)
}

// NotifyState: the Rex event stream reported the tab's root state; an injection waiting for it to move is answered.
func (t *Terminal) NotifyState(blockID, state string) {
	t.mu.Lock()
	w := t.waiters[blockID]
	t.mu.Unlock()
	if w != nil && state != w.stateBefore {
		w.once.Do(func() { close(w.moved) })
	}
}

// Workspace is the tab's foreground process: the workspace root shown on cards and stored as a binding's label.
func (t *Terminal) Workspace(ctx context.Context, blockID, sessionID string) (Workspace, error) {
	info, err := t.api.InspectBlock(ctx, blockID, sessionID)
	if err != nil {
		return Workspace{}, err
	}
	if info == nil {
		return Workspace{}, fmt.Errorf("窗格 %s 不存在", blockID)
	}
	p, err := t.api.BlockProcess(ctx, blockID, sessionID)
	if err != nil {
		return Workspace{}, err
	}
	cwd := ""
	if p.Foreground != nil {
		cwd = p.Foreground.Cwd
	}
	if cwd == "" && p.Child != nil {
		cwd = p.Child.Cwd
	}
	if cwd == "" && len(p.Ancestors) > 0 && p.Ancestors[len(p.Ancestors)-1] != nil {
		cwd = p.Ancestors[len(p.Ancestors)-1].Cwd
	}
	if cwd == "" {
		cwd = info.Block.Label
	}
	if cwd == "" {
		cwd = "/"
	}
	path := WorkspaceRoot(cwd, nil)
	return Workspace{Path: path, Label: labelOf(path)}, nil
}

func labelOf(path string) string {
	if base := filepath.Base(path); base != "" && base != "." {
		return base
	}
	return path
}

// Label is the tab's label as Rex shows it; "" once the tab is gone.
func (t *Terminal) Label(ctx context.Context, blockID, sessionID string) string {
	info, err := t.api.InspectBlock(ctx, blockID, sessionID)
	if err != nil || info == nil {
		return ""
	}
	return info.Block.Label
}

// Screen is the screen as text; "" when it cannot be read (logged).
func (t *Terminal) Screen(ctx context.Context, blockID, sessionID string) string {
	screen, err := t.api.Capture(ctx, blockID, sessionID)
	if err != nil {
		t.opts.Log(fmt.Sprintf("[%s] capture 失败: %v", ShortID(blockID), err))
		return ""
	}
	return screen
}

// Inject types one line into the tab and presses Enter; verifies that the draft left the input box.
func (t *Terminal) Inject(ctx context.Context, blockID, sessionID, text string) (InjectResult, error) {
	// One line of printable characters only: a stray Ctrl-C, ESC or newline would be a keypress. Tabs are
	// C0 too and would be a completion keypress in a TUI: whitespace, but one line.
	safe := jstext.Trim(tabRun.ReplaceAllString(StripControlChars(text), " "))
	if safe == "" {
		return InjectResult{Reason: "没有可注入的文字"}, nil
	}
	return t.serialize(blockID, func() (result InjectResult, err error) {
		// The three reads go out together: whether the tab is there, its root record, and its foreground
		// process. A tab that is gone makes the other two fail too, and it is still reported gone, not failed.
		info, status, proc, err := t.inspectStatusAndProcess(ctx, blockID, sessionID)
		if err != nil {
			return InjectResult{}, err
		}
		if info == nil {
			return InjectResult{Reason: "终端已退出", Gone: true}, nil
		}
		root := RootRecord(status.Records)
		fg := proc.Foreground
		// Text + Enter only when the process that reported the 7501 root record is still the foreground
		// process, so a reply never lands in a bare shell after the agent has exited.
		if root == nil || root.Owner == nil || fg == nil || root.Owner.PID != fg.PID {
			return InjectResult{Reason: "agent 已退出，未注入"}, nil
		}
		stateBefore := root.State
		var finish func(bool)
		defer func() {
			if finish != nil {
				finish(result.OK)
			}
		}()

		// Prefer `rex send --submit` (paste + Enter in one write) when supported; fall back to the
		// two-step send + SubmitDelayMS + send-key recipe on older `rex` binaries.
		usedSubmit := false
		var w *waiter
		if sub, ok := t.api.(Submitter); ok && !t.submitUnsupported.Load() {
			if t.opts.BeforeSubmit != nil {
				finish = t.opts.BeforeSubmit(blockID)
			}
			w = &waiter{stateBefore: stateBefore, moved: make(chan struct{})}
			t.mu.Lock()
			t.waiters[blockID] = w
			t.mu.Unlock()
			err := sub.SendSubmit(ctx, blockID, sessionID, safe)
			if err == nil {
				usedSubmit = true
			} else {
				t.mu.Lock()
				delete(t.waiters, blockID)
				t.mu.Unlock()
				w = nil
				if !errors.Is(err, ErrSubmitUnsupported) {
					return InjectResult{}, err
				}
				if finish != nil {
					finish(false)
					finish = nil
				}
				if !t.submitUnsupported.Swap(true) {
					t.opts.Log("rex send 不支持 --submit，回退到打字+等待+回车")
				}
			}
		}
		if !usedSubmit {
			// Same recipe as rex-flow's flow-send: `rex send` only types; the Enter is separate and TUIs drop
			// it when it races the text. Then verify, and press Enter once more if the draft lingers.
			if err := t.api.Send(ctx, blockID, sessionID, safe); err != nil {
				return InjectResult{}, err
			}
			t.opts.Sleep(time.Duration(t.opts.SubmitDelayMS) * time.Millisecond)
			if t.opts.BeforeSubmit != nil {
				finish = t.opts.BeforeSubmit(blockID)
			}
		}

		for attempt := 1; ; attempt++ {
			if w == nil {
				w = &waiter{stateBefore: stateBefore, moved: make(chan struct{})}
				t.mu.Lock()
				t.waiters[blockID] = w
				t.mu.Unlock()
				if err := t.api.SendKey(ctx, blockID, sessionID, "enter"); err != nil {
					t.mu.Lock()
					delete(t.waiters, blockID)
					t.mu.Unlock()
					return InjectResult{}, err
				}
			}
			verdict, err := t.submitted(ctx, blockID, sessionID, stateBefore, safe, w)
			t.mu.Lock()
			delete(t.waiters, blockID)
			t.mu.Unlock()
			w = nil
			if err != nil {
				return InjectResult{}, err
			}
			switch verdict {
			case "yes":
				return InjectResult{OK: true}, nil
			case "gone":
				return InjectResult{Reason: "终端已退出", Gone: true}, nil
			}
			if attempt >= 2 {
				return InjectResult{Reason: "按了两次回车，输入框里仍有文字（可能未提交），请到终端看一眼"}, nil
			}
			t.opts.Log(fmt.Sprintf("[%s] 回车后输入框仍有文字，再补一次回车", ShortID(blockID)))
			t.opts.Sleep(time.Duration(t.opts.SubmitDelayMS) * time.Millisecond)
		}
	})
}

// inspectStatusAndProcess asks for the tab, its root record and its foreground process at once. A tab
// `rex` does not know makes the other two fail too; that answer is the batch's, as it was when the calls
// came one after another. Among the rest, the first call's failure is the batch's.
func (t *Terminal) inspectStatusAndProcess(ctx context.Context, blockID, sessionID string) (*InspectResult, *ProgramStatus, *ProcessInfo, error) {
	var (
		info   *InspectResult
		status *ProgramStatus
		proc   *ProcessInfo
		errs   [3]error
		wg     sync.WaitGroup
	)
	wg.Add(3)
	go func() { defer wg.Done(); info, errs[0] = t.api.InspectBlock(ctx, blockID, sessionID) }()
	go func() { defer wg.Done(); status, errs[1] = t.api.ProgramStatus(ctx, blockID, sessionID) }()
	go func() { defer wg.Done(); proc, errs[2] = t.api.BlockProcess(ctx, blockID, sessionID) }()
	wg.Wait()
	if info == nil && errs[0] == nil {
		return nil, nil, nil, nil
	}
	for _, err := range errs {
		if err != nil {
			return nil, nil, nil, err
		}
	}
	return info, status, proc, nil
}

// submitted: did the Enter submit? Either the 7501 root state moved (idle -> working is the usual answer
// to a submitted message) or the screen no longer shows the draft in its last lines. The event stream
// says so when the state moves, and that costs no spawn: it is listened to first. The poll is for when it
// stays silent, light first (`programStatus`), reading the screen only while the state stands still.
func (t *Terminal) submitted(ctx context.Context, blockID, sessionID, stateBefore, text string, w *waiter) (string, error) {
	deadline := t.opts.Now() + t.opts.SubmitVerifyMS
	draft := text
	if len(draft) > promptLineProbeChars {
		r := []rune(draft)
		if len(r) > promptLineProbeChars {
			r = r[:promptLineProbeChars]
		}
		draft = string(r)
	}
	for poll := 0; ; poll++ {
		grace := int64(SubmitPollMS)
		if poll == 0 {
			grace = SubmitEventGraceMS
		}
		remaining := deadline - t.opts.Now()
		if remaining < 0 {
			remaining = 0
		}
		if grace > remaining {
			grace = remaining
		}
		timer := time.NewTimer(time.Duration(grace) * time.Millisecond)
		moved := false
		select {
		case <-w.moved:
			moved = true
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		}
		timer.Stop()
		if moved {
			return "yes", nil
		}
		state := ""
		if status, err := t.api.ProgramStatus(ctx, blockID, sessionID); err == nil {
			if root := RootRecord(status.Records); root != nil {
				state = root.State
			}
		}
		if state != "" && state != stateBefore {
			return "yes", nil
		}
		screen, err := t.api.Capture(ctx, blockID, sessionID)
		if err != nil {
			return "gone", nil
		}
		if !DraftPending(screen, draft) {
			return "yes", nil
		}
		if t.opts.Now() >= deadline {
			return "no", nil
		}
	}
}

var tabRun = regexp.MustCompile(`[\t\r\n]+`)
