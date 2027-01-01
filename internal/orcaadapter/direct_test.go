package orcaadapter

import (
	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGivenTerminalSessionWhenResolvingThenRequireItsLiveAgent(t *testing.T) {
	orca := filepath.Join(t.TempDir(), "orca")
	writeExecutable(t, orca, `#!/bin/sh
case "$1 $2" in
 "agent show") echo '{"result":{"kind":"terminal","places":[{"terminalHandle":"term_live","agent":"codex","hostId":"local"}]}}' ;;
 "terminal show") printf '{"result":{"terminal":{"agentIdentity":"%s","handle":"term_live","connected":true,"writable":true,"orphaned":false}}}' "$IDENTITY" ;;
 *) exit 1 ;;
esac
`)
	opts := Options{Terminal: "orca_session_id:test", Orca: orca, Transport: "terminal", Agent: "codex"}
	var cache string
	t.Setenv("IDENTITY", "codex")
	if got, err := resolveTerminal(t.Context(), opts, &cache); err != nil || got != "term_live" {
		t.Fatalf("recipient %q: %v", got, err)
	}
	for _, identity := range []string{"", "devin"} {
		t.Setenv("IDENTITY", identity)
		if got, err := resolveTerminal(t.Context(), opts, &cache); err == nil {
			t.Fatalf("unsafe recipient %s", got)
		}
	}
}

func TestGivenTerminalInputWhenOnlyAcceptedThenNeverRepeatOrUseMail(t *testing.T) {
	startRouteServer(t)
	d := t.TempDir()
	orca := filepath.Join(d, "orca")
	t.Setenv("CALLS", filepath.Join(d, "calls"))
	writeExecutable(t, orca, `#!/bin/sh
echo "$*" >> "$CALLS"
echo '{"ok":true,"result":{"send":{"accepted":true,"prompt":{"stages":["input_accepted"]}}}}'
`)
	a := adapter{opts: Options{Orca: orca, Transport: "terminal", Terminal: "term_live", Chat: "oc_test", RexLark: "rex-lark"}}
	a.handleFrame(t.Context(), `{"type":"message","text":"hello\nworld\u001b\u0003"}`)
	data, err := os.ReadFile(os.Getenv("CALLS"))
	if err != nil || strings.Count(string(data), "\n") != 1 || !strings.Contains(string(data), "terminal send --terminal term_live") || !strings.Contains(string(data), "hello world") || strings.ContainsAny(string(data), "\x1b\x03") || !strings.Contains(string(data), "--enter --wait-submit 10 --json") {
		t.Fatalf("%q: %v", data, err)
	}
}

func startRouteServer(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "routes-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("REX_LARK_HOME", dir)
	s, err := bridge.StartLocalServer(bridge.ServerOptions{SockPath: config.SockPath(), OrcaRoute: func(r bridge.OrcaRoute) bridge.OrcaRoute { return bridge.OrcaRoute{Count: 1} }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
}
