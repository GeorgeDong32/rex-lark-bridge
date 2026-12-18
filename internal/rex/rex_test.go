package rex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const fakeRex = `#!/bin/sh
printf '%s\n' "$*" >> "$REX_FAKE_LOG"
case "$1" in
  ls) echo '{"sessions":[{"session_id":"s1","label":"x"}]}' ;;
  block)
    case "$2" in
      ls) echo '{"blocks":[{"block_id":"b1","label":"shell","flavor":"com.superlogical.terminal","window_id":"w"}]}' ;;
      inspect)
        if [ "$REX_FAKE_MODE" = "gone" ]; then echo 'block not found' >&2; exit 3; fi
        echo '{"session_id":"s1","block":{"block_id":"b1","label":"shell","flavor":"f","window_id":"w"}}' ;;
      call)
        case "$7" in
          process) echo '{"foreground":{"pid":4242,"name":"node","argv0":"pi","cwd":"/repo"},"child":null,"ancestors":[{"pid":1,"name":"login"}]}' ;;
          program_status) if [ "$REX_FAKE_MODE" = "gone" ]; then echo 'block not found' >&2; exit 3; fi; echo '{"records":[{"state":"blocked","kind":"question","app":"pi","msg":"pick one","updated_at":"2026-11-29T10:00:00Z","owner":{"pid":4242,"name":"node"}},{"id":"subagents/1","state":"working","updated_at":"t0"}]}' ;;
        esac ;;
    esac ;;
  capture)
    if [ "$REX_FAKE_MODE" = "fail" ]; then echo ' nope ' >&2; exit 3; fi
    printf 'screen\n' ;;
  send)
    if [ "$REX_FAKE_MODE" = "no-submit" ] && [ "$2" = "--submit" ]; then echo 'Error: unknown flag: --submit' >&2; exit 2; fi
    if [ "$REX_FAKE_MODE" = "fail-submit" ] && [ "$2" = "--submit" ]; then echo 'Error: block target not found' >&2; exit 3; fi
    exit 0 ;;
  send-key) exit 0 ;;
  events)
    printf '{"type":"session_event","payload":{"session_id":"s1","event":{"type":"block_event","payload":{"block_id":"b1","name":"program_status_changed","payload":{"id":"","reason":"report","record":{"state":"working","updated_at":"t1"}}}}}}\n'
    printf '{"type":"session_event","payload":{"session_id":"s1","event":{"type":"block_closed","payload":{"block_id":"b1"}}}}\n'
    printf 'partial'
    if [ "$REX_FAKE_MODE" = "forever" ]; then while true; do printf '{"tick":1}\n'; sleep 0.05; done; fi ;;
  badjson) echo 'not json' ;;
esac
`

// fakeRexBin is a `rex` that answers each call with canned JSON and writes every argument line to `log`.
func fakeRexBin(t *testing.T, log string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rex")
	if err := os.WriteFile(bin, []byte(fakeRex), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_FAKE_LOG", log)
	return bin
}

func calls(t *testing.T, log string) []string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestCli(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a `rex` that notes its arguments / When each call is made / Then they are the ones the Bun version made, and the answers come back decoded", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "calls.log")
		cli := &Cli{Bin: fakeRexBin(t, log)}
		sessions, err := cli.ListSessions(ctx)
		if err != nil || len(sessions.Sessions) != 1 || sessions.Sessions[0] != (SessionInfo{SessionID: "s1", Label: "x"}) {
			t.Fatalf("%+v %v", sessions, err)
		}
		blocks, err := cli.ListBlocks(ctx, "s1")
		if err != nil || len(blocks.Blocks) != 1 || blocks.Blocks[0].BlockID != "b1" || blocks.Blocks[0].Flavor != "com.superlogical.terminal" {
			t.Fatalf("%+v %v", blocks, err)
		}
		insp, err := cli.InspectBlock(ctx, "b1", "s1")
		if err != nil || insp == nil || insp.SessionID != "s1" || insp.Block.Label != "shell" {
			t.Fatalf("%+v %v", insp, err)
		}
		proc, err := cli.BlockProcess(ctx, "b1", "s1")
		if err != nil || proc.Foreground == nil || proc.Foreground.PID != 4242 || proc.Foreground.Argv0 != "pi" || proc.Child != nil || len(proc.Ancestors) != 1 {
			t.Fatalf("%+v %v", proc, err)
		}
		status, err := cli.ProgramStatus(ctx, "b1", "s1")
		if err != nil || len(status.Records) != 2 || status.Records[1].ID != "subagents/1" || status.Records[0].Kind != "question" || status.Records[0].Owner == nil || status.Records[0].Owner.PID != 4242 {
			t.Fatalf("%+v %v", status, err)
		}
		screen, err := cli.Capture(ctx, "b1", "s1")
		if err != nil || screen != "screen\n" {
			t.Fatalf("%q %v", screen, err)
		}
		if err := cli.Send(ctx, "b1", "s1", "hello there"); err != nil {
			t.Fatal(err)
		}
		if err := cli.SendKey(ctx, "b1", "s1", "enter"); err != nil {
			t.Fatal(err)
		}
		want := []string{
			"ls --json", "block ls -s s1 --json", "block inspect b1 -s s1 --json", "block call -b b1 -s s1 process",
			"block call -b b1 -s s1 program_status", "capture -b b1 -s s1 --trim --unwrap", "send -b b1 -s s1 hello there", "send-key -b b1 -s s1 enter",
		}
		if got := calls(t, log); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("calls:\n%s", strings.Join(got, "\n"))
		}
	})
	t.Run("Given a call that exits non-zero / When made / Then the error names the subcommand and the code and carries stderr, trimmed", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		t.Setenv("REX_FAKE_MODE", "fail")
		_, err := cli.Capture(ctx, "b1", "s1")
		var ce *CliError
		if !errors.As(err, &ce) || err.Error() != "rex capture 退出码 3" || ce.Stderr != "nope" || ce.ExitCode != 3 || strings.Join(ce.Args, " ") != "capture -b b1 -s s1 --trim --unwrap" {
			t.Fatalf("%v %+v", err, ce)
		}
	})
	t.Run("Given an inspect whose answer is `not found` in any case / When made / Then no block and no error", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		t.Setenv("REX_FAKE_MODE", "gone")
		if b, err := cli.InspectBlock(ctx, "b9", "s1"); b != nil || err != nil {
			t.Fatalf("%+v %v", b, err)
		}
	})
	t.Run("Given SendSubmit / When rex supports or rejects --submit / Then arguments use -- and unknown flags map to ErrSubmitUnsupported while real errors pass through", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "calls.log")
		cli := &Cli{Bin: fakeRexBin(t, log)}
		if err := cli.SendSubmit(ctx, "b1", "s1", "--leading-dash"); err != nil {
			t.Fatal(err)
		}
		if got := calls(t, log); len(got) != 1 || got[0] != "send --submit -b b1 -s s1 -- --leading-dash" {
			t.Fatalf("calls: %v", got)
		}
		t.Setenv("REX_FAKE_MODE", "no-submit")
		if err := cli.SendSubmit(ctx, "b1", "s1", "hi"); !errors.Is(err, ErrSubmitUnsupported) {
			t.Fatalf("got %v, want ErrSubmitUnsupported", err)
		}
		t.Setenv("REX_FAKE_MODE", "fail-submit")
		err := cli.SendSubmit(ctx, "b1", "s1", "hi")
		var ce *CliError
		if err == nil || errors.Is(err, ErrSubmitUnsupported) || !errors.As(err, &ce) || ce.ExitCode != 3 {
			t.Fatalf("got %v, want CliError exit 3", err)
		}
	})
	t.Run("Given an answer that is not JSON / When decoded / Then the error says so, naming the whole call and the start of the output", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		var v any
		err := cli.JSON(ctx, []string{"badjson", "--x", "1"}, &v)
		var ce *CliError
		if !errors.As(err, &ce) || err.Error() != "rex badjson --x 1 输出不是 JSON" || ce.Stderr != "not json\n" || ce.ExitCode != 0 {
			t.Fatalf("%v %+v", err, ce)
		}
		if _, err := (&Cli{Bin: filepath.Join(t.TempDir(), "missing")}).ListSessions(ctx); err == nil {
			t.Fatal("a missing binary is an error")
		}
	})
	t.Run("Given `rex events` printing NDJSON and ending on a partial line / When read / Then every whole line arrives in order, then the rest, if it says anything", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "calls.log")
		cli := &Cli{Bin: fakeRexBin(t, log)}
		var lines []string
		for line := range cli.Events(ctx, nil) {
			lines = append(lines, line)
		}
		want := []string{
			`{"type":"session_event","payload":{"session_id":"s1","event":{"type":"block_event","payload":{"block_id":"b1","name":"program_status_changed","payload":{"id":"","reason":"report","record":{"state":"working","updated_at":"t1"}}}}}}`,
			`{"type":"session_event","payload":{"session_id":"s1","event":{"type":"block_closed","payload":{"block_id":"b1"}}}}`,
			"partial",
		}
		if strings.Join(lines, "|") != strings.Join(want, "|") {
			t.Fatalf("%q", lines)
		}
		if got := calls(t, log); len(got) != 1 || got[0] != "events --all --json" {
			t.Fatalf("calls: %v", got)
		}
	})
	t.Run("Given `rex events` that never ends / When the caller stops reading / Then the process is killed and reading ends at once", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		t.Setenv("REX_FAKE_MODE", "forever")
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var n int
		started := time.Now()
		for range cli.Events(ctx, nil) {
			if n++; n == 1 {
				cancel()
			}
		}
		if n < 3 || time.Since(started) > 3*time.Second {
			t.Fatalf("%d lines in %s", n, time.Since(started))
		}
	})
}

func TestParseEventLine(t *testing.T) {
	lines := func() []string {
		data, err := os.ReadFile("../../test/fixtures/rex-events.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(l) != "" {
				out = append(out, l)
			}
		}
		return out
	}()
	t.Run("Given real `rex events --all --json` samples / When parsed / Then only root-record status changes, removals and block_closed get through, in the order they came", func(t *testing.T) {
		var kinds []string
		for _, l := range lines {
			ev := ParseEventLine(l)
			switch {
			case ev == nil:
				kinds = append(kinds, "-")
			case ev.Type == "status":
				kinds = append(kinds, "status:"+ev.Record.State)
			default:
				kinds = append(kinds, ev.Type)
			}
		}
		want := "status:working status:blocked status:done - removed - - - - closed - - - - - - -"
		if strings.Join(kinds, " ") != want {
			t.Fatalf("%s", strings.Join(kinds, " "))
		}
	})
	t.Run("Given the double wrapper / When parsed / Then the session, the block and the decoded record come out, and a missing reason is `report`", func(t *testing.T) {
		ev := ParseEventLine(`{"type":"session_event","payload":{"session_id":"session:1","event":{"type":"block_event","payload":{"block_id":"block:01a1-aaaa","creator_name":"x","name":"program_status_changed","payload":{"id":"","record":{"state":"blocked","kind":"permission","app":"pi","msg":"allow?","updated_at":"2026-11-29T10:04:00.000Z","owner":{"pid":7}}}}}}}`)
		if ev == nil || ev.Type != "status" || ev.SessionID != "session:1" || ev.BlockID != "block:01a1-aaaa" || ev.Reason != "report" {
			t.Fatalf("%+v", ev)
		}
		r := ev.Record
		if r.State != "blocked" || r.Kind != "permission" || r.App != "pi" || r.Msg != "allow?" || r.UpdatedAt != "2026-11-29T10:04:00.000Z" || r.Owner == nil || r.Owner.PID != 7 {
			t.Fatalf("%+v", r)
		}
		ev = ParseEventLine(`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"b","name":"program_status_changed","payload":{"id":"","reason":"resync","record":{"state":"done","updated_at":"t"}}}}}}`)
		if ev == nil || ev.Reason != "resync" || ev.Record.State != "done" {
			t.Fatalf("%+v", ev)
		}
	})
	t.Run("Given noise / When parsed / Then nothing: not JSON, not a session event, no session, a closed block without an id, a removal that does not take the root, a record without a state", func(t *testing.T) {
		for _, l := range []string{
			"", "   ", "not json", `{"type":"client_joined"}`,
			`{"type":"session_event","payload":{"event":{"type":"block_closed","payload":{"block_id":"b"}}}}`,
			`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_closed","payload":{}}}}`,
			`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"b","name":"program_status_removed","payload":{"ids":["subagents/1"]}}}}}`,
			`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"b","name":"program_status_changed","payload":{"id":"","record":{"kind":"x"}}}}}}`,
			`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"name":"program_status_changed","payload":{"id":""}}}}}`,
		} {
			if ev := ParseEventLine(l); ev != nil {
				t.Fatalf("%q gave %+v", l, ev)
			}
		}
		ev := ParseEventLine(`{"type":"session_event","payload":{"session_id":"s","event":{"type":"block_event","payload":{"block_id":"b","name":"program_status_removed","payload":{"ids":[1,"subagents/1","",null]}}}}}`)
		if ev == nil || ev.Type != "removed" || strings.Join(ev.IDs, ",") != "subagents/1," {
			t.Fatalf("%+v", ev)
		}
	})
}

func TestLineSplitter(t *testing.T) {
	t.Run("Given text arriving in arbitrary pieces / When split / Then the whole lines agree with the plain reading of the whole text: thousands of lines, over-long lines among them, lines cut across pieces", func(t *testing.T) {
		seed := 20261208
		rnd := func(n int) int { seed = (seed*1103515245 + 12345) & 0x7fffffff; return seed % n }
		alphabet := []byte(`abcdefghij 你好"\:`)
		for round := 0; round < 60; round++ {
			max := 1 + rnd(60)
			count := 1 + rnd(6000)
			var text strings.Builder
			for i := 0; i < count; i++ {
				if i > 0 {
					text.WriteByte('\n')
				}
				if round%4 == 1 && i == count-1 {
					for k, n := 0, max+1+rnd(max); k < n; k++ {
						text.WriteByte(alphabet[0])
					}
					continue
				}
				for k, n := 0, rnd(max*2+2)-1; k < n; k++ {
					text.WriteByte(alphabet[rnd(len(alphabet))])
				}
			}
			if round%2 == 1 {
				text.WriteByte('\n')
			}
			whole := text.String()
			var want []string
			all := strings.Split(whole, "\n")
			tail := all[len(all)-1]
			for _, l := range all[:len(all)-1] {
				if len(l) <= max {
					want = append(want, l)
				}
			}
			if tail != "" && len(tail) <= max {
				want = append(want, tail)
			}
			s := NewLineSplitter(max)
			var got []string
			for at := 0; at < len(whole); {
				size := 1 + rnd(700)
				got = append(got, s.Push([]byte(whole[at:min(at+size, len(whole))]))...)
				at += size
			}
			if rest := s.End(); rest != "" {
				got = append(got, rest)
			}
			if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
				t.Fatalf("round %d (max %d, %d lines)", round, max, count)
			}
		}
	})
	t.Run("Given a line over the cap / When its newline comes in the same piece or much later / Then that line is dropped whole and the ones around it survive", func(t *testing.T) {
		s := NewLineSplitter(4)
		if got := s.Push([]byte("ab\ncdefgh\nij")); strings.Join(got, "|") != "ab" || s.End() != "ij" {
			t.Fatalf("%q %q", got, s.End())
		}
		s = NewLineSplitter(4)
		if got := s.Push([]byte("ab\ncd")); strings.Join(got, "|") != "ab" {
			t.Fatalf("%q", got)
		}
		if got := s.Push([]byte("ef")); len(got) != 0 {
			t.Fatalf("%q", got)
		}
		if got := s.Push([]byte("gh\n\nij\nkl")); strings.Join(got, "|") != "|ij" {
			t.Fatalf("%q", got)
		}
		if s.End() != "kl" {
			t.Fatalf("the last piece without its newline: %q", s.End())
		}
		if s.End() != "" {
			t.Fatal("nothing is left once the stream ended")
		}
	})
	t.Run("Given a megabyte of short lines in one piece / When split / Then it takes milliseconds", func(t *testing.T) {
		s := NewLineSplitter(MaxEventLine)
		var chunk bytes.Buffer
		for i := 0; i < 50_000; i++ {
			fmt.Fprintf(&chunk, "{\"type\":\"status\",\"i\":%d}\n", i)
		}
		started := time.Now()
		if got := s.Push(chunk.Bytes()); len(got) != 50_000 || time.Since(started) > 2*time.Second {
			t.Fatalf("%d lines in %s", len(got), time.Since(started))
		}
	})
}

func TestWatch(t *testing.T) {
	t.Run("Given `rex events` that ends right away each time / When watched / Then connected, the events, disconnected, a wait of 1 s then 2 s then 5 s for ever, and connected again after each", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		var waits []time.Duration
		var logs []string
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var events []string
		for ev := range Watch(ctx, cli, WatchOptions{Log: func(m string) { logs = append(logs, m) }, Sleep: func(d time.Duration) { waits = append(waits, d) }}) {
			events = append(events, ev.String())
			if len(waits) == 3 {
				cancel()
			}
		}
		one := "connected status working closed disconnected"
		if strings.Join(events, " ") != strings.Repeat(one+" ", 3)+"connected" { // cancelled while the fourth stream was being asked for
			t.Fatalf("%s", strings.Join(events, " "))
		}
		if len(waits) != 3 || waits[0] != time.Second || waits[1] != 2*time.Second || waits[2] != 5*time.Second {
			t.Fatalf("waits: %v", waits)
		}
		if logs[len(logs)-1] != "rex events 断开，5000ms 后重连" || logs[0] != "rex events 流结束" {
			t.Fatalf("logs: %v", logs)
		}
	})
	t.Run("Given a stream that lasted / When it ends / Then the next wait starts over from one second; a binary that cannot start is logged and retried too", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		var waits []time.Duration
		var logs []string
		now := time.UnixMilli(1_800_000_000_000)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		n := 0
		connected := 0
		for ev := range Watch(ctx, cli, WatchOptions{Log: func(m string) { logs = append(logs, m) }, Sleep: func(time.Duration) { waits = append(waits, d0()) }, Now: func() time.Time {
			n++
			return now.Add(time.Duration(n) * 11 * time.Second)
		}}) {
			if ev.Type == "connected" {
				if connected++; connected == 4 {
					cancel()
				}
			}
		}
		if strings.Join(logs, "|") != strings.TrimSuffix(strings.Repeat("rex events 流结束|rex events 断开，1000ms 后重连|", 3), "|") || len(waits) != 3 || waits[0] != time.Second || waits[2] != time.Second {
			t.Fatalf("logs: %v", logs)
		}
		missing := &Cli{Bin: filepath.Join(t.TempDir(), "no-rex")}
		ctx, cancel = context.WithCancel(context.Background())
		defer cancel()
		logs, n = nil, 0
		for range Watch(ctx, missing, WatchOptions{Log: func(m string) { logs = append(logs, m) }, Sleep: func(time.Duration) { waits = nil }, Now: func() time.Time { return now }}) {
			if n++; n == 3 {
				break
			}
		}
		_ = waits
		if len(logs) < 2 || !regexp.MustCompile(`^rex events 异常: `).MatchString(logs[0]) || logs[len(logs)-1] != "rex events 断开，1000ms 后重连" {
			t.Fatalf("logs: %v", logs)
		}
	})
}

func TestResync(t *testing.T) {
	t.Run("Given ten bound tabs and one `rex` that takes its time / When resynced / Then every root record is snapshotted, in the order given, five at a time at most", func(t *testing.T) {
		cli := &Cli{Bin: fakeRexBin(t, filepath.Join(t.TempDir(), "calls.log"))}
		var targets []Target
		for i := 0; i < 10; i++ {
			targets = append(targets, Target{BlockID: fmt.Sprintf("b%d", i), SessionID: "s1"})
		}
		slow := &Cli{Bin: slowRex(t, cli.Bin)}
		var running, peak int64
		began := time.Now()
		snaps, err := ResyncBound(context.Background(), slow, targets, func(string) {}, Observe{
			Start: func() {
				if n := atomic.AddInt64(&running, 1); n > atomic.LoadInt64(&peak) {
					atomic.StoreInt64(&peak, n)
				}
			},
			Done: func() { atomic.AddInt64(&running, -1) },
		})
		if err != nil || len(snaps) != 10 || time.Since(began) < 60*time.Millisecond || time.Since(began) > 2*time.Second {
			t.Fatalf("%d snapshots in %s: %v", len(snaps), time.Since(began), err)
		}
		for i, s := range snaps {
			if s.BlockID != fmt.Sprintf("b%d", i) || s.State != "blocked" || s.Kind != "question" || s.Reason != "resync" || s.UpdatedAt != "2026-11-29T10:00:00Z" || s.Msg != "pick one" || s.App != "pi" {
				t.Fatalf("%d: %+v", i, s)
			}
		}
		if peak > REXConcurrency || peak < 2 {
			t.Fatalf("peak concurrency %d", peak)
		}
	})
	t.Run("Given a tab `rex` cannot answer for / When resynced / Then it is skipped with a log line and the others still come", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "calls.log")
		cli := &Cli{Bin: fakeRexBin(t, log)}
		t.Setenv("REX_FAKE_MODE", "gone")
		var logs []string
		var mu sync.Mutex
		snaps, err := ResyncBound(context.Background(), cli, []Target{{BlockID: "b1", SessionID: "s1"}, {BlockID: "b2", SessionID: "s1"}}, func(m string) { mu.Lock(); logs = append(logs, m); mu.Unlock() }, Observe{})
		slices.Sort(logs)
		if err != nil || len(snaps) != 0 || strings.Join(logs, "|") != "对账跳过 b1: rex block 退出码 3|对账跳过 b2: rex block 退出码 3" {
			t.Fatalf("%+v %v %v", snaps, err, logs)
		}
	})
}

func TestMapLimit(t *testing.T) {
	t.Run("Given more items than the limit / When run / Then the answers keep the input's order and no more than `limit` run at once", func(t *testing.T) {
		var running, peak int64
		var mu sync.Mutex
		items := make([]int, 23)
		for i := range items {
			items[i] = i
		}
		out, err := MapLimit(items, 5, func(i, _ int) (int, error) {
			n := atomic.AddInt64(&running, 1)
			mu.Lock()
			if n > peak {
				peak = n
			}
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
			atomic.AddInt64(&running, -1)
			return i * i, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for i, v := range out {
			if v != i*i {
				t.Fatalf("%d: %d", i, v)
			}
		}
		if peak > 5 || peak < 2 {
			t.Fatalf("peak %d", peak)
		}
	})
	t.Run("Given a failure in the middle / When run / Then it is the batch's failure and nothing not yet started starts", func(t *testing.T) {
		var started int64
		_, err := MapLimit([]int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 2, func(i, _ int) (int, error) {
			atomic.AddInt64(&started, 1)
			if i == 2 {
				return 0, errors.New("boom")
			}
			time.Sleep(3 * time.Millisecond)
			return i, nil
		})
		if err == nil || err.Error() != "boom" || atomic.LoadInt64(&started) > 4 {
			t.Fatalf("%v after %d starts", err, started)
		}
		for _, limit := range []int{0, -1} {
			if _, err := MapLimit([]int{1}, limit, func(i, _ int) (int, error) { return i, nil }); err == nil || !regexp.MustCompile(`^mapLimit: the limit must be a whole number of at least one, not -?\d+$`).MatchString(err.Error()) {
				t.Fatalf("limit %d: %v", limit, err)
			}
		}
		if out, err := MapLimit([]int{}, 3, func(i, _ int) (int, error) { return i, nil }); err != nil || len(out) != 0 {
			t.Fatal("nothing in, nothing out")
		}
	})
}

// slowRex wraps a fake so that `program_status` takes 40 ms, long enough to see how many run at once.
func slowRex(t *testing.T, inner string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "rex")
	script := "#!/bin/sh\nif [ \"$7\" = program_status ]; then sleep 0.04; fi\nexec \"" + inner + "\" \"$@\"\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func d0() time.Duration { return time.Second }
