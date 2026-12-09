package bridge

import (
	"context"
	"os"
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
