// A measurement, not a check: what one real `rex` call costs against a real tab, each kind the bridge
// makes, so the paths' `rex` segments can be read against it. Run with:
//
//	REX_LARK_REX=<rex binary> REX_LARK_TAB=<session>/<block> go test -run TestRexCallCost ./internal/rex -v -count=1
package rex

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestRexCallCost(t *testing.T) {
	bin, tab := os.Getenv("REX_LARK_REX"), os.Getenv("REX_LARK_TAB")
	if bin == "" || tab == "" {
		t.Skip("a measurement, not a check: set REX_LARK_REX and REX_LARK_TAB=<session>/<block>")
	}
	session, block, _ := strings.Cut(tab, "/")
	c := &Cli{Bin: bin}
	ctx := context.Background()
	const n = 40
	type kind struct {
		name string
		run  func() error
	}
	kinds := []kind{
		{"inspect", func() error { _, err := c.InspectBlock(ctx, block, session); return err }},
		{"status", func() error { _, err := c.ProgramStatus(ctx, block, session); return err }},
		{"process", func() error { _, err := c.BlockProcess(ctx, block, session); return err }},
		{"capture", func() error { _, err := c.Capture(ctx, block, session); return err }},
		{"send", func() error { return c.Send(ctx, block, session, "true # perf-probe") }},
		{"send-key", func() error { return c.SendKey(ctx, block, session, "enter") }},
	}
	pct := func(ds []time.Duration, p float64) time.Duration {
		s := append([]time.Duration(nil), ds...)
		sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
		return s[int(float64(len(s)-1)*p)]
	}
	for _, k := range kinds {
		var ds []time.Duration
		for i := 0; i < n; i++ {
			started := time.Now()
			if err := k.run(); err != nil {
				t.Fatalf("%s: %v", k.name, err)
			}
			ds = append(ds, time.Since(started))
			// Sleep keeps send/send-key from flooding the tab; note that pausing >=200 ms adds idle-wakeup latency on macOS.
			if k.name == "send" {
				time.Sleep(1100 * time.Millisecond)
			}
			if k.name == "send-key" {
				time.Sleep(300 * time.Millisecond)
			}
		}
		t.Logf("%-9s n=%d p50=%-8s p95=%-8s min=%s", k.name, n, pct(ds, .5).Round(time.Millisecond), pct(ds, .95).Round(time.Millisecond), pct(ds, 0).Round(time.Millisecond))
	}
	// Three calls at once, as Inject's inspectStatusAndProcess does them.
	var par []time.Duration
	for i := 0; i < n; i++ {
		started := time.Now()
		done := make(chan error, 3)
		go func() { _, err := c.InspectBlock(ctx, block, session); done <- err }()
		go func() { _, err := c.ProgramStatus(ctx, block, session); done <- err }()
		go func() { _, err := c.BlockProcess(ctx, block, session); done <- err }()
		for j := 0; j < 3; j++ {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		par = append(par, time.Since(started))
	}
	t.Logf("3 parallel (inspect+status+process) p50=%s p95=%s", pct(par, .5).Round(time.Millisecond), pct(par, .95).Round(time.Millisecond))
}
