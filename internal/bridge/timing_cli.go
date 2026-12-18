package bridge

import (
	"context"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// tracedCLI records every `rex` call made under a trace carried in the context, so a path's log line says
// how many calls it made and how much wall time they covered. Without a trace in the context it is the
// bare CLI: nothing is allocated, timed or locked.
type tracedCLI struct{ RexCLI }

type traceKey struct{}

func withTrace(ctx context.Context, t *trace) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, traceKey{}, t)
}

// recordCall times `fn` under the trace in `ctx`, when there is one.
func recordCall[T any](ctx context.Context, name string, fn func() (T, error)) (T, error) {
	t, _ := ctx.Value(traceKey{}).(*trace)
	if t == nil {
		return fn()
	}
	started := time.Now()
	v, err := fn()
	t.add(name, time.Since(started))
	return v, err
}

func (c tracedCLI) InspectBlock(ctx context.Context, blockID, sessionID string) (*rex.InspectResult, error) {
	return recordCall(ctx, "inspect", func() (*rex.InspectResult, error) { return c.RexCLI.InspectBlock(ctx, blockID, sessionID) })
}

func (c tracedCLI) ProgramStatus(ctx context.Context, blockID, sessionID string) (*rex.ProgramStatus, error) {
	return recordCall(ctx, "status", func() (*rex.ProgramStatus, error) { return c.RexCLI.ProgramStatus(ctx, blockID, sessionID) })
}

func (c tracedCLI) BlockProcess(ctx context.Context, blockID, sessionID string) (*rex.ProcessInfo, error) {
	return recordCall(ctx, "process", func() (*rex.ProcessInfo, error) { return c.RexCLI.BlockProcess(ctx, blockID, sessionID) })
}

func (c tracedCLI) Capture(ctx context.Context, blockID, sessionID string) (string, error) {
	return recordCall(ctx, "capture", func() (string, error) { return c.RexCLI.Capture(ctx, blockID, sessionID) })
}

func (c tracedCLI) Send(ctx context.Context, blockID, sessionID, text string) error {
	_, err := recordCall(ctx, "send", func() (struct{}, error) { return struct{}{}, c.RexCLI.Send(ctx, blockID, sessionID, text) })
	return err
}

func (c tracedCLI) SendKey(ctx context.Context, blockID, sessionID, key string) error {
	_, err := recordCall(ctx, "send-key", func() (struct{}, error) { return struct{}{}, c.RexCLI.SendKey(ctx, blockID, sessionID, key) })
	return err
}

// tracedSubmitCLI wraps a CLI that also implements rex.Submitter without exposing Submitter on CLIs that do not.
type tracedSubmitCLI struct {
	tracedCLI
	sub rex.Submitter
}

func (c tracedSubmitCLI) SendSubmit(ctx context.Context, blockID, sessionID, text string) error {
	_, err := recordCall(ctx, "send-submit", func() (struct{}, error) { return struct{}{}, c.sub.SendSubmit(ctx, blockID, sessionID, text) })
	return err
}
