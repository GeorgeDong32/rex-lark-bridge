package orcaadapter

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runTestAdapter(t *testing.T, opts Options) (int, string) {
	t.Helper()
	var stdout bytes.Buffer
	done := make(chan int, 1)
	go func() { done <- runAdapter(context.Background(), opts, &stdout) }()
	select {
	case code := <-done:
		return code, stdout.String()
	case <-time.After(6 * time.Second):
		t.Fatal("adapter did not finish")
		return -1, ""
	}
}

func TestAdapterAgainstFakeCommands(t *testing.T) {
	t.Run("Given a stream message and a fixed terminal / When the adapter runs / Then the message reaches orca terminal send", func(t *testing.T) {
		startRouteServer(t)
		dir := t.TempDir()
		rex := filepath.Join(dir, "rex-lark")
		orca := filepath.Join(dir, "orca")
		orcaLog := filepath.Join(dir, "orca.log")
		writeExecutable(t, rex, `#!/bin/sh
if [ "$1" = "listen" ]; then
cat <<'JSONEOF'
{"type":"hello","chatId":"oc_orca","profile":"rex","buffered":1}
{"type":"message","chatId":"oc_orca","profile":"rex","messageId":"om_1","text":"hello from feishu","authorName":"user","resources":[],"at":1}
JSONEOF
fi
exit 0
`)
		writeExecutable(t, orca, `#!/bin/sh
{
  printf '%s\n' '--call--'
  for a in "$@"; do printf '%s\n' "$a"; done
} >> "$FAKE_ORCA_LOG"
echo '{"ok":true,"result":{"send":{"accepted":true,"prompt":{"stages":["input_accepted","turn_started"]}}}}'
exit 0
`)
		t.Setenv("FAKE_ORCA_LOG", orcaLog)
		code, _ := runTestAdapter(t, Options{
			Chat: "oc_orca", Transport: "terminal", Profile: "rex", Terminal: "term_target", Agent: "devin", Subject: "飞书用户消息",
			Orca: orca, RexLark: rex,
		})
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
		data, err := os.ReadFile(orcaLog)
		if err != nil {
			t.Fatal(err)
		}
		logText := string(data)
		for _, want := range []string{"terminal", "send", "--terminal", "term_target", "--enter", "hello from feishu", "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）"} {
			if !strings.Contains(logText, want) {
				t.Fatalf("missing %q in orca log:\n%s", want, logText)
			}
		}
	})
	t.Run("Given listen ends as a conflict / When the adapter runs / Then it preserves exit code 3", func(t *testing.T) {
		dir := t.TempDir()
		rex := filepath.Join(dir, "rex-lark")
		orca := filepath.Join(dir, "orca")
		writeExecutable(t, rex, `#!/bin/sh
exit 3
`)
		writeExecutable(t, orca, `#!/bin/sh
exit 1
`)
		code, _ := runTestAdapter(t, Options{Chat: "oc_orca", Transport: "terminal", Profile: "rex", Terminal: "term_target", Orca: orca, RexLark: rex})
		if code != 3 {
			t.Fatalf("exit %d", code)
		}
	})
}

func TestOrchestrationSender(t *testing.T) {
	dir := t.TempDir()
	orca := filepath.Join(dir, "orca")
	t.Setenv("CALLS", filepath.Join(dir, "calls"))
	writeExecutable(t, orca, `#!/bin/sh
echo "$*" >> "$CALLS"
case "$1 $2" in
"agent show") echo '{"result":{"places":[{"worktreeId":"repo::/tmp/project","terminalHandle":"term_target"}]}}' ;;
"terminal list")
  if test -f "$CALLS.live"; then
    echo '{"result":{"terminals":[{"worktreeId":"repo::/tmp/project","handle":"term_target","agentIdentity":"codex"},{"worktreeId":"repo::/tmp/project","handle":"term_sender","title":"rex-lark sender","connected":true,"writable":true}]}}'
  else
    echo '{"result":{"terminals":[{"worktreeId":"repo::/tmp/project","handle":"term_target","agentIdentity":"codex","title":"rex-lark sender"},{"worktreeId":"global-floating-terminal","handle":"term_agent","agentIdentity":"codex","connected":true}]}}'
  fi ;;
"terminal create")
  touch "$CALLS.live"
  echo '{"result":{"terminal":{"handle":"term_sender"}}}' ;;
*) exit 1 ;;
esac
`)
	opts := Options{Orca: orca, Terminal: "term_target", Transport: "orchestration"}
	t.Run("Given no floating shell / When previewing delivery / Then no terminal is created", func(t *testing.T) {
		preview := opts
		preview.DryRun = true
		if _, err := resolveSenderTerminal(t.Context(), preview); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(os.Getenv("CALLS") + ".live"); !os.IsNotExist(err) {
			t.Fatal("created a terminal")
		}
	})
	t.Run("Given no floating shell / When two messages arrive and the sender closes / Then the adapter reuses and restores its shell", func(t *testing.T) {
		for i := 0; i < 3; i++ {
			if i == 2 {
				if err := os.Remove(os.Getenv("CALLS") + ".live"); err != nil {
					t.Fatal(err)
				}
			}
			got, err := resolveSenderTerminal(t.Context(), opts)
			if err != nil || got != "term_sender" {
				t.Fatalf("sender %q, error %v", got, err)
			}
		}
		data, err := os.ReadFile(os.Getenv("CALLS"))
		if err != nil || strings.Count(string(data), "terminal create --worktree id:repo::/tmp/project --title rex-lark sender") != 2 {
			t.Fatalf("%s: %v", data, err)
		}
	})
	t.Run("Given an explicit sender / When resolving / Then no terminal discovery is required", func(t *testing.T) {
		got, err := resolveSenderTerminal(t.Context(), Options{From: "term_fixed"})
		if err != nil || got != "term_fixed" {
			t.Fatalf("%q %v", got, err)
		}
	})
}

func TestGivenOrcaSessionWhenSendingMailThenAddressTheCurrentTerminal(t *testing.T) {
	dir := t.TempDir()
	orca := filepath.Join(dir, "orca")
	log := filepath.Join(dir, "target")
	t.Setenv("TARGET_LOG", log)
	writeExecutable(t, orca, `#!/bin/sh
case "$1 $2" in
"agent show") printf '{"result":{"kind":"terminal","places":[{"terminalHandle":"%s"}]}}' "$LIVE_HANDLE" ;;
"orchestration send") test "$3" = --to && echo "$4" >> "$TARGET_LOG" ;;
*) exit 1 ;;
esac
`)
	a := adapter{opts: Options{Orca: orca, Terminal: "orca_session_id:test", Transport: "orchestration", From: "term_sender"}}
	for _, handle := range []string{"term_first", "term_second"} {
		t.Setenv("LIVE_HANDLE", handle)
		a.handleFrame(t.Context(), `{"type":"message","text":"test"}`)
	}
	data, err := os.ReadFile(log)
	if err != nil || string(data) != "term_first\nterm_second\n" {
		t.Fatalf("recipients %q, error %v", data, err)
	}
}
