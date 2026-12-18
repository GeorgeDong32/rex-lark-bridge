package bridge

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"sync"
	"time"
)

// Millisecond timing of the paths a person waits on, printed as one JSON line each to stderr when
// REX_LARK_TIMING=1: for measuring on this machine, never on by default. A trace names a path, counts the
// `rex` calls it made, and carries its segments with their offsets from the start, so a log line says where
// the time went and how much of it was `rex`.

var timing = os.Getenv("REX_LARK_TIMING") == "1"

var timingOut io.Writer = os.Stderr

type trace struct {
	mu       sync.Mutex
	path     string
	started  time.Time
	marks    []mark
	rexCalls int
	calls    []rexCall
	// Nested `rex` calls overlap; the wall time they cover is merged so it is not counted twice.
	busy []segment
}

// mark is where a named segment ended.
type mark struct {
	name string
	at   time.Duration
}

type rexCall struct {
	name           string
	startMS, endMS float64
}

type segment struct {
	start, end time.Duration
}

func newTrace(path string) *trace {
	if !timing {
		return nil
	}
	return &trace{path: path, started: time.Now()}
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// add records one `rex` call of `name` that took `took` and ended now.
func (t *trace) add(name string, took time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Since(t.started)
	t.calls = append(t.calls, rexCall{name: name, startMS: ms(now - took), endMS: ms(now)})
	t.rexCalls++
	t.busy = append(t.busy, segment{start: now - took, end: now})
}

// mark closes a named segment that began where the last mark (or the start) was.
func (t *trace) mark(name string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.marks = append(t.marks, mark{name: name, at: time.Since(t.started)})
}

// covered: the wall time during which at least one `rex` call was running.
func (t *trace) covered() float64 {
	if len(t.busy) == 0 {
		return 0
	}
	sorted := append([]segment(nil), t.busy...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].start < sorted[j].start })
	var total time.Duration
	cur := sorted[0]
	for _, s := range sorted[1:] {
		if s.start > cur.end {
			total += cur.end - cur.start
			cur = s
			continue
		}
		if s.end > cur.end {
			cur.end = s.end
		}
	}
	return ms(total + cur.end - cur.start)
}

// end prints the trace: path, total, `rex` calls and the wall time they covered, the marked segments in
// order, then each `rex` call. The marked segments and the calls are both offsets from the start, so the
// line reads as a timeline.
func (t *trace) end(extra map[string]any) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	spans := make([]map[string]any, 0, len(t.marks)+len(t.calls))
	var last time.Duration
	for _, m := range t.marks {
		start, end := ms(last), ms(m.at)
		spans = append(spans, map[string]any{"name": m.name, "start": round1(start), "end": round1(end), "ms": round1(end - start)})
		last = m.at
	}
	for _, c := range t.calls {
		spans = append(spans, map[string]any{"name": "rex:" + c.name, "start": round1(c.startMS), "end": round1(c.endMS), "ms": round1(c.endMS - c.startMS)})
	}
	line := map[string]any{"path": t.path, "total_ms": round1(ms(time.Since(t.started))), "rex_calls": t.rexCalls, "rex_ms": round1(t.covered()), "at": t.started.UnixMilli()}
	for k, v := range extra {
		line[k] = v
	}
	if len(spans) > 0 {
		line["spans"] = spans
	}
	data, err := json.Marshal(line)
	if err != nil {
		return
	}
	fmt.Fprintln(timingOut, "TIMING "+string(data))
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
