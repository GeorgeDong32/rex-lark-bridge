// Package rex is the only place that runs the `rex` CLI: the calls the bridge makes, the event stream it reads.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MaxEventLine bounds one line of `rex events`: past it a line is dropped whole, whatever it said.
const MaxEventLine = 1 << 20

// REXConcurrency is how many things are asked of the `rex` CLI at once, when several could be: more does not
// answer sooner.
const REXConcurrency = 5

type StatusRecord struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Kind      string `json:"kind"`
	App       string `json:"app"`
	Msg       string `json:"msg"`
	UpdatedAt string `json:"updated_at"`
	Owner     *struct {
		PID  int    `json:"pid"`
		Name string `json:"name"`
	} `json:"owner"`
}

type ProgramStatus struct {
	Records []StatusRecord `json:"records"`
}

type SessionInfo struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

type BlockInfo struct {
	BlockID  string `json:"block_id"`
	Label    string `json:"label"`
	Flavor   string `json:"flavor"`
	WindowID string `json:"window_id"`
}

type ProcInfo struct {
	PID   int    `json:"pid"`
	Name  string `json:"name"`
	Argv0 string `json:"argv0"`
	Cwd   string `json:"cwd"`
}

type ProcessInfo struct {
	Foreground *ProcInfo   `json:"foreground"`
	Child      *ProcInfo   `json:"child"`
	Ancestors  []*ProcInfo `json:"ancestors"`
}

type InspectResult struct {
	SessionID string    `json:"session_id"`
	Block     BlockInfo `json:"block"`
}

// CliError is a `rex` call that failed: the message names the call, and stderr and the exit code come along.
type CliError struct {
	Message  string
	Args     []string
	Stderr   string
	ExitCode int
}

func (e *CliError) Error() string { return e.Message }

// Cli runs one `rex` binary. Every call is a short-lived CLI invocation.
type Cli struct {
	Bin string
}

func (c *Cli) Run(ctx context.Context, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.Stdin = nil
	cmd.Stderr = &bytes.Buffer{}
	out, err := cmd.Output()
	stderr := strings.TrimSpace(cmd.Stderr.(*bytes.Buffer).String())
	if err != nil {
		code := -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		}
		return "", &CliError{Message: fmt.Sprintf("rex %s 退出码 %d", args[0], code), Args: args, Stderr: stderr, ExitCode: code}
	}
	return string(out), nil
}

func (c *Cli) JSON(ctx context.Context, args []string, v any) error {
	out, err := c.Run(ctx, args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		return &CliError{Message: "rex " + strings.Join(args, " ") + " 输出不是 JSON", Args: args, Stderr: trunc(out, 200), ExitCode: 0}
	}
	return nil
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

type SessionList struct {
	Sessions []SessionInfo `json:"sessions"`
}

func (c *Cli) ListSessions(ctx context.Context) (SessionList, error) {
	var v SessionList
	err := c.JSON(ctx, []string{"ls", "--json"}, &v)
	return v, err
}

type BlockList struct {
	Blocks []BlockInfo `json:"blocks"`
}

func (c *Cli) ListBlocks(ctx context.Context, sessionID string) (BlockList, error) {
	var v BlockList
	err := c.JSON(ctx, []string{"block", "ls", "-s", sessionID, "--json"}, &v)
	return v, err
}

// InspectBlock answers nil for a block `rex` says it does not know, in any case it says it.
func (c *Cli) InspectBlock(ctx context.Context, blockID, sessionID string) (*InspectResult, error) {
	var v InspectResult
	if err := c.JSON(ctx, []string{"block", "inspect", blockID, "-s", sessionID, "--json"}, &v); err != nil {
		var ce *CliError
		if errors.As(err, &ce) && strings.Contains(strings.ToLower(ce.Stderr), "not found") {
			return nil, nil
		}
		return nil, err
	}
	return &v, nil
}

func (c *Cli) BlockProcess(ctx context.Context, blockID, sessionID string) (*ProcessInfo, error) {
	var v ProcessInfo
	if err := c.JSON(ctx, []string{"block", "call", "-b", blockID, "-s", sessionID, "process"}, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *Cli) ProgramStatus(ctx context.Context, blockID, sessionID string) (*ProgramStatus, error) {
	var v ProgramStatus
	if err := c.JSON(ctx, []string{"block", "call", "-b", blockID, "-s", sessionID, "program_status"}, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (c *Cli) Capture(ctx context.Context, blockID, sessionID string) (string, error) {
	return c.Run(ctx, []string{"capture", "-b", blockID, "-s", sessionID, "--trim", "--unwrap"})
}

func (c *Cli) Send(ctx context.Context, blockID, sessionID, text string) error {
	_, err := c.Run(ctx, []string{"send", "-b", blockID, "-s", sessionID, text})
	return err
}

// SendSubmit sends text and Enter in one atomic write (`rex send --submit`). Older `rex` binaries that do not
// recognise `--submit` return ErrSubmitUnsupported so the caller can fall back to Send + delay + SendKey.
func (c *Cli) SendSubmit(ctx context.Context, blockID, sessionID, text string) error {
	_, err := c.Run(ctx, []string{"send", "--submit", "-b", blockID, "-s", sessionID, "--", text})
	if err != nil && isUnknownSubmitFlag(err) {
		return ErrSubmitUnsupported
	}
	return err
}

func isUnknownSubmitFlag(err error) bool {
	var ce *CliError
	if !errors.As(err, &ce) {
		return false
	}
	s := strings.ToLower(ce.Stderr)
	if !strings.Contains(s, "--submit") {
		return false
	}
	return strings.Contains(s, "unknown flag") ||
		strings.Contains(s, "unknown option") ||
		strings.Contains(s, "unexpected argument") ||
		strings.Contains(s, "flag provided but not defined")
}

func (c *Cli) SendKey(ctx context.Context, blockID, sessionID, key string) error {
	_, err := c.Run(ctx, []string{"send-key", "-b", blockID, "-s", sessionID, key})
	return err
}

// Events yields the lines of `rex events --all --json` until the stream ends or `ctx` is done. A stream that
// could not start reports it through `errp`. Reconnecting is the caller's job.
func (c *Cli) Events(ctx context.Context, errp *error) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		cmd := exec.CommandContext(ctx, c.Bin, "events", "--all", "--json")
		cmd.Stdin = nil
		// Never pipe stderr here: nobody reads it, and a full pipe would stall the event stream silently.
		cmd.Stderr = nil
		stdout, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			if errp != nil {
				*errp = err
			}
			return
		}
		defer func() {
			cmd.Process.Kill()
			cmd.Wait()
		}()
		lines := NewLineSplitter(MaxEventLine)
		buf := make([]byte, 64*1024)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				for _, line := range lines.Push(buf[:n]) {
					if !yield(line) {
						return
					}
				}
			}
			if err != nil {
				break
			}
		}
		if rest := lines.End(); strings.TrimSpace(rest) != "" {
			yield(rest)
		}
	}
}

// LineSplitter splits a byte stream into lines with a per-line cap. A line that exceeds the cap is dropped
// whole, even when its newline arrives in the same piece or only several pieces later.
type LineSplitter struct {
	buf        []byte
	max        int
	discarding bool
}

func NewLineSplitter(max int) *LineSplitter { return &LineSplitter{max: max} }

func (s *LineSplitter) Push(chunk []byte) []string {
	s.buf = append(s.buf, chunk...)
	var out []string
	for {
		i := bytes.IndexByte(s.buf, '\n')
		if i < 0 {
			break
		}
		line := s.buf[:i:i]
		s.buf = s.buf[i+1:]
		if s.discarding {
			s.discarding = false
			continue
		}
		if len(line) <= s.max {
			out = append(out, string(line))
		}
	}
	if len(s.buf) > s.max {
		s.buf = nil
		s.discarding = true
	}
	return out
}

// End answers whatever is left after the stream ended: nothing when the stream is well-formed.
func (s *LineSplitter) End() string {
	rest := ""
	if !s.discarding {
		rest = string(s.buf)
	}
	s.buf, s.discarding = nil, false
	return rest
}

// Event is one line of the event stream the bridge acts on, or the stream coming up or going down.
type Event struct {
	Type      string // connected | disconnected | status | removed | closed
	SessionID string
	BlockID   string
	Record    StatusRecord
	Reason    string
	IDs       []string
}

func (e Event) String() string {
	if e.Type == "status" {
		return "status " + e.Record.State
	}
	return e.Type
}

// ParseEventLine answers nil for anything the bridge does not act on: client events, child records, noise.
func ParseEventLine(line string) *Event {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil
	}
	var top struct {
		Type    string `json:"type"`
		Payload *struct {
			SessionID *string `json:"session_id"`
			Event     *struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(trimmed), &top) != nil || top.Type != "session_event" || top.Payload == nil || top.Payload.SessionID == nil || top.Payload.Event == nil {
		return nil
	}
	sessionID := *top.Payload.SessionID
	event := top.Payload.Event
	var outer struct {
		BlockID *string `json:"block_id"`
	}
	if json.Unmarshal(event.Payload, &outer) != nil {
		return nil
	}
	if event.Type == "block_closed" {
		if outer.BlockID == nil {
			return nil
		}
		return &Event{Type: "closed", SessionID: sessionID, BlockID: *outer.BlockID}
	}
	if event.Type != "block_event" || outer.BlockID == nil {
		return nil
	}
	blockID := *outer.BlockID
	var named struct {
		Name    string `json:"name"`
		Payload struct {
			ID     *string         `json:"id"`
			Reason *string         `json:"reason"`
			Record json.RawMessage `json:"record"`
			IDs    []any           `json:"ids"`
		} `json:"payload"`
	}
	if json.Unmarshal(event.Payload, &named) != nil {
		return nil
	}
	switch named.Name {
	case "program_status_changed":
		// Only the root record drives notifications; pi-subagents report under "subagents/<id>".
		if named.Payload.ID == nil || *named.Payload.ID != "" || len(named.Payload.Record) == 0 {
			return nil
		}
		var record struct {
			State *string `json:"state"`
		}
		if json.Unmarshal(named.Payload.Record, &record) != nil || record.State == nil {
			return nil
		}
		ev := &Event{Type: "status", SessionID: sessionID, BlockID: blockID, Reason: "report"}
		if named.Payload.Reason != nil {
			ev.Reason = *named.Payload.Reason
		}
		if err := json.Unmarshal(named.Payload.Record, &ev.Record); err != nil {
			return nil
		}
		return ev
	case "program_status_removed":
		root := false
		var ids []string
		for _, id := range named.Payload.IDs {
			if s, ok := id.(string); ok {
				ids = append(ids, s)
				if s == "" {
					root = true
				}
			}
		}
		if !root {
			return nil
		}
		return &Event{Type: "removed", SessionID: sessionID, BlockID: blockID, IDs: ids}
	}
	return nil
}

var backoff = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second}

// stableAfter is how long a stream must last for the next wait after it to start over.
const stableAfter = 10 * time.Second

type WatchOptions struct {
	Log   func(string)
	Sleep func(time.Duration)
	Now   func() time.Time
}

// Watch yields `connected` on every (re)connect so the bridge can resync, and `disconnected` when the stream
// is lost; it reconnects for ever until `ctx` is done.
func Watch(ctx context.Context, cli EventSource, opts WatchOptions) func(yield func(Event) bool) {
	sleep := opts.Sleep
	if sleep == nil {
		sleep = func(d time.Duration) {
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
		}
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return func(yield func(Event) bool) {
		attempt := 0
		for ctx.Err() == nil {
			started := now()
			if !yield(Event{Type: "connected"}) {
				return
			}
			var err error
			for line := range cli.Events(ctx, &err) {
				if ev := ParseEventLine(line); ev != nil && !yield(*ev) {
					return
				}
			}
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				opts.Log("rex events 异常: " + err.Error())
			} else {
				opts.Log("rex events 流结束")
			}
			if ctx.Err() != nil {
				return
			}
			if !yield(Event{Type: "disconnected"}) {
				return
			}
			if now().Sub(started) > stableAfter {
				attempt = 0
			}
			wait := backoff[min(attempt, len(backoff)-1)]
			attempt++
			opts.Log(fmt.Sprintf("rex events 断开，%dms 后重连", wait.Milliseconds()))
			sleep(wait)
		}
	}
}

// Snapshot is a tab's root record as a resync found it.
type Snapshot struct {
	SessionID string
	BlockID   string
	State     string
	Kind      string
	App       string
	Msg       string
	UpdatedAt string
	Reason    string
}

type Target struct {
	BlockID   string
	SessionID string
}

// Observe lets a caller see each resync call begin and end.
type Observe struct {
	Start func()
	Done  func()
}

// ResyncBound: `rex events` is a live stream with no replay, so each bound block's root record is snapshotted
// and a blocked state that happened while the bridge was down still reaches Feishu. Dedupe happens downstream.
func ResyncBound(ctx context.Context, cli RexAPI, targets []Target, log func(string), observe Observe) ([]Snapshot, error) {
	snaps, err := MapLimit(targets, REXConcurrency, func(t Target, _ int) (*Snapshot, error) {
		if observe.Start != nil {
			observe.Start()
		}
		if observe.Done != nil {
			defer observe.Done()
		}
		status, err := cli.ProgramStatus(ctx, t.BlockID, t.SessionID)
		if err != nil {
			log("对账跳过 " + t.BlockID + ": " + err.Error())
			return nil, nil
		}
		root := RootRecord(status.Records)
		if root == nil {
			return nil, nil
		}
		return &Snapshot{SessionID: t.SessionID, BlockID: t.BlockID, State: root.State, Kind: root.Kind, App: root.App, Msg: root.Msg, UpdatedAt: root.UpdatedAt, Reason: "resync"}, nil
	})
	if err != nil {
		return nil, err
	}
	var out []Snapshot
	for _, s := range snaps {
		if s != nil {
			out = append(out, *s)
		}
	}
	return out, nil
}

// RootRecord is the record with no id; the ones under "subagents/<id>" are somebody else's.
func RootRecord(records []StatusRecord) *StatusRecord {
	for i := range records {
		if records[i].ID == "" {
			return &records[i]
		}
	}
	return nil
}

// MapLimit runs `fn` over every item, at most `limit` at a time. The answers come in the input's order; the
// first failure is the batch's, and nothing that has not started by then is started.
func MapLimit[T, R any](items []T, limit int, fn func(item T, index int) (R, error)) ([]R, error) {
	if limit < 1 {
		return nil, fmt.Errorf("mapLimit: the limit must be a whole number of at least one, not %d", limit)
	}
	out := make([]R, len(items))
	next := 0
	stopped := false
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for w := 0; w < min(limit, len(items)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if stopped || next >= len(items) {
					mu.Unlock()
					return
				}
				i := next
				next++
				mu.Unlock()
				r, err := fn(items[i], i)
				mu.Lock()
				if err != nil {
					if !stopped {
						firstErr = err
					}
					stopped = true
				} else {
					out[i] = r
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

// ShortID turns `block:01a1976e-...-019bd86d2` into `dd86d2`, matching what `rex ls` prints.
func ShortID(id string) string {
	hex := strings.TrimPrefix(id, "block:")
	if len(hex) < 6 {
		return hex
	}
	return hex[len(hex)-6:]
}

// ResolveRexBin finds `rex`: the configured path, the one a Rex terminal exports, the copy inside the app
// bundle, or whichever is on PATH.
func ResolveRexBin(configured *string, getenv func(string) string, lookPath func(string) (string, error), home string) (string, error) {
	insideBundle := filepath.Join(home, "Library", "Application Support", "com.superlogical.rex", "RexServer", "Versions", "Current", "Rex Server.app", "Contents", "MacOS", "rex")
	var candidates []*string
	candidates = append(candidates, configured)
	if dir := getenv("REX_BIN_DIR"); dir != "" {
		p := dir + "/rex"
		candidates = append(candidates, &p)
	}
	candidates = append(candidates, &insideBundle)
	if p, err := lookPath("rex"); err == nil {
		candidates = append(candidates, &p)
	}
	for _, c := range candidates {
		if c != nil && *c != "" {
			if _, err := os.Stat(*c); err == nil {
				return *c, nil
			}
		}
	}
	return "", errors.New("找不到 rex 可执行文件。请在 config.json 设置 rexBin，或从 Rex 终端里启动（会带 REX_BIN_DIR）。")
}
