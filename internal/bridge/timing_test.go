package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// TestBroadcastTenTabsTiming is a measurement, not a check: how long `monitor on` takes to tell ten bound
// tabs, with a Rex that answers at once. The real `rex` costs about 25 ms per call and an injection makes
// six or seven, which is what dominates outside this process.
func TestBroadcastTenTabsTiming(t *testing.T) {
	if os.Getenv("REX_LARK_TIMING") != "1" {
		t.Skip("a measurement, not a check: set REX_LARK_TIMING=1")
	}
	for _, c := range []struct {
		name   string
		events bool
	}{
		{"the tab's status event answers the Enter", true},
		{"no event comes: the screen is polled", false},
	} {
		t.Run("Given ten bound tabs / When monitor on is broadcast with "+c.name+" / Then it is timed", func(t *testing.T) {
			f := setup(t, setupOptions{unbound: true})
			ctx := context.Background()
			for i := 0; i < 10; i++ {
				chat := "oc_" + string(rune('a'+i))
				block := "block:01a1976e-ae2a-776a-8396-019bd8dd86d0" + string(rune('0'+i))
				seed(t, ctx, f.store, db.BindInput{Profile: profiles.DefaultProfile, ChatID: chat, BlockID: block, SessionID: testSession, Path: testCWD, Label: strPtr("tab")})
			}
			if c.events {
				f.cli.sendKey = func(blockID, key string) {
					f.h.mu.Lock()
					f.h.keys = append(f.h.keys, key)
					f.h.mu.Unlock()
					_ = f.bridge.Handle(context.Background(), rex.Event{Type: "status", SessionID: testSession, BlockID: blockID, Reason: "report",
						Record: rex.StatusRecord{State: "working", UpdatedAt: "2026-11-25T10:02:00.000000+08:00"}})
				}
			}
			started := time.Now()
			r, err := f.bridge.BroadcastMonitor(ctx)
			took := time.Since(started)
			if err != nil || len(r.Delivered) != 10 || len(r.Skipped) != 0 {
				t.Fatalf("%+v %v", r, err)
			}
			t.Logf("ten tabs told in %v (%s)", took, c.name)
		})
	}
}

func TestTiming(t *testing.T) {
	t.Run("Given an event stamped 1.5 ms before arrival at 800 ms into a second / When streamLagMS computes the lag / Then it reports 1.5 ms without double-counting sub-second milliseconds", func(t *testing.T) {
		prev := timing
		timing = true
		defer func() { timing = prev }()
		stamped := "2026-12-18T23:49:31.800000+08:00"
		tz := time.FixedZone("CST", 8*3600)
		arrived := time.Date(2026, 12, 18, 23, 49, 31, 801_500_000, tz)
		if got := streamLagMS(stamped, arrived); got != 1.5 {
			t.Fatalf("streamLagMS = %v, want 1.5", got)
		}
	})
	t.Run("Given a done delivery whose tabName misses cache / When timing is on / Then the card span covers rex:inspect and mark-notified is marked after post", func(t *testing.T) {
		prevTiming, prevOut := timing, timingOut
		var buf bytes.Buffer
		timing, timingOut = true, &buf
		defer func() { timing, timingOut = prevTiming, prevOut }()

		f := setup(t, setupOptions{})
		if err := f.store.MonitorSet(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		f.cli.inspect = func(b string) *rex.InspectResult {
			time.Sleep(10 * time.Millisecond)
			return &rex.InspectResult{SessionID: testSession, Block: rex.BlockInfo{BlockID: b, Label: "pi", Flavor: "t", WindowID: "w"}}
		}
		if err := f.bridge.deliver(StatusEvent{SessionID: testSession, BlockID: testBlock, State: "done", UpdatedAt: "2026-12-18T23:49:34.000000+08:00", Reason: "report"}); err != nil {
			t.Fatal(err)
		}
		var parsed struct {
			Path  string `json:"path"`
			Spans []struct {
				Name  string  `json:"name"`
				Start float64 `json:"start"`
				End   float64 `json:"end"`
				MS    float64 `json:"ms"`
			} `json:"spans"`
		}
		found := false
		for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if strings.HasPrefix(line, "TIMING ") {
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "TIMING ")), &parsed); err == nil && parsed.Path == "deliver" {
					found = true
					break
				}
			}
		}
		if !found {
			t.Fatalf("no deliver TIMING line in %q", buf.String())
		}
		byName := map[string]struct{ start, end, ms float64 }{}
		for _, s := range parsed.Spans {
			byName[s.Name] = struct{ start, end, ms float64 }{s.Start, s.End, s.MS}
		}
		insp, hasInsp := byName["rex:inspect"]
		card, hasCard := byName["card"]
		post, hasPost := byName["post"]
		markNotified, hasMark := byName["mark-notified"]
		if !hasInsp || !hasCard || !hasPost || !hasMark {
			t.Fatalf("missing spans: %+v", parsed.Spans)
		}
		if card.start > insp.start || card.end < insp.end || card.ms < 5 {
			t.Fatalf("card span %+v should cover rex:inspect %+v", card, insp)
		}
		if post.start < insp.end || markNotified.start < post.end {
			t.Fatalf("span order wrong: card=%+v inspect=%+v post=%+v mark-notified=%+v", card, insp, post, markNotified)
		}
	})
	t.Run("Given timing is off / When status events arrive / Then Arrived stays zero and TracedCLI returns the bare CLI", func(t *testing.T) {
		prev := timing
		timing = false
		defer func() { timing = prev }()

		f := setup(t, setupOptions{})
		if err := f.store.MonitorSet(context.Background(), true); err != nil {
			t.Fatal(err)
		}
		if TracedCLI(f.cli) != RexCLI(f.cli) {
			t.Fatal("TracedCLI must return the bare CLI when timing is off")
		}
		if err := f.bridge.Handle(context.Background(), rex.Event{
			Type: "status", SessionID: testSession, BlockID: testBlock, Reason: "report",
			Record: rex.StatusRecord{State: "done", UpdatedAt: "2026-12-18T23:49:34.000000+08:00"},
		}); err != nil {
			t.Fatal(err)
		}
		f.bridge.queue.mu.Lock()
		p := f.bridge.queue.pending[testBlock]
		f.bridge.queue.mu.Unlock()
		if p == nil || p.ev == nil {
			t.Fatal("expected queued status event")
		}
		if !p.ev.Arrived.IsZero() {
			t.Fatalf("Arrived = %v, want zero when timing is off", p.ev.Arrived)
		}
	})
	t.Run("Given fractional milliseconds / When rounded to 0.1 ms / Then round1 rounds instead of truncating", func(t *testing.T) {
		if got := round1(1.26); got != 1.3 {
			t.Fatalf("round1(1.26) = %v, want 1.3", got)
		}
	})
	t.Run("Given timing is on / When TracedCLI wraps a CLI with or without Submitter / Then Submitter is preserved and SendSubmit is recorded as rex:send-submit", func(t *testing.T) {
		prevTiming, prevOut := timing, timingOut
		var buf bytes.Buffer
		timing, timingOut = true, &buf
		defer func() { timing, timingOut = prevTiming, prevOut }()

		plain := newFakeRex()
		if _, ok := TracedCLI(plain).(rex.Submitter); ok {
			t.Fatal("TracedCLI must not add Submitter to a CLI that does not implement it")
		}
		withSubmit := &submitFakeRex{fakeRex: newFakeRex()}
		wrapped := TracedCLI(withSubmit)
		sub, ok := wrapped.(rex.Submitter)
		if !ok {
			t.Fatal("TracedCLI must preserve Submitter when the underlying CLI implements it")
		}
		tr := newTrace("inbound")
		ctx := withTrace(context.Background(), tr)
		if err := sub.SendSubmit(ctx, testBlock, testSession, "hi"); err != nil {
			t.Fatal(err)
		}
		tr.end(nil)
		if !withSubmit.called || !strings.Contains(buf.String(), `"name":"rex:send-submit"`) {
			t.Fatalf("called=%v out=%q", withSubmit.called, buf.String())
		}
	})
}

type submitFakeRex struct {
	*fakeRex
	called bool
}

func (s *submitFakeRex) SendSubmit(context.Context, string, string, string) error {
	s.called = true
	return nil
}
