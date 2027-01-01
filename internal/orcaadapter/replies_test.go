package orcaadapter

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
)

func TestGivenUnrelatedOrIncompleteOutputWhenScanningThenNothingIsShared(t *testing.T) {
	const good = "【飞书回复 abc】\n答复\n【回复结束】"
	for _, c := range []struct{ session, state, role, text string }{
		{"other", "done", "assistant", good}, {"test", "working", "assistant", good}, {"test", "done", "user", good},
		{"test", "done", "assistant", "private"}, {"test", "done", "assistant", good + "\nprivate"},
		{"test", "done", "assistant", "【飞书回复 abc】\nunfinished"}, {"test", "done", "assistant", strings.Replace(good, "abc", "xyz", 1)},
		{"test", "done", "assistant", good + "\n" + good},
	} {
		var h history
		h.Result.OrcaSessionID = c.session
		h.Result.State = c.state
		h.Result.Entries = append(h.Result.Entries, struct{ Kind, Role, Text string }{"message", c.role, c.text})
		if h.answer("orca_session_id:test", "abc") != "" {
			t.Fatalf("shared %+v", c)
		}
	}
}

func TestGivenStreamQuestionWhenAgentFinishesThenOnlyItsMarkedAnswerReachesTheSocket(t *testing.T) {
	d, err := os.MkdirTemp("/tmp", "reply-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	t.Setenv("REX_LARK_HOME", d)
	requests := make(chan bridge.SendRequest, 2)
	server, err := bridge.StartLocalServer(bridge.ServerOptions{SockPath: config.SockPath(), Send: func(ctx context.Context, r bridge.SendRequest) bridge.SendResponse {
		requests <- r
		return bridge.SendResponse{OK: true}
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Stop()
	orca := filepath.Join(d, "orca")
	t.Setenv("BODY_PATH", filepath.Join(d, "body"))
	writeExecutable(t, orca, `#!/bin/sh
case "$1 $2" in
 "agent show") echo '{"result":{"kind":"terminal","places":[{"terminalHandle":"term_recipient"}]}}' ;;
 "orchestration send") test "$4" = term_recipient && cp "${10}" "$BODY_PATH" ;;
 "agent read") cat "$BODY_PATH.answer" ;;
 *) exit 1 ;;
esac
`)
	a := adapter{opts: Options{AutoReply: true, Chat: "oc_test", Profile: "alt", Orca: orca, Terminal: "orca_session_id:test", Transport: "orchestration", From: "term_sender"}, replies: make(chan pendingReply, 1)}
	a.handleFrame(t.Context(), `{"type":"message","text":"question","chatId":"oc_test","messageId":"om_test","profile":"alt"}`)
	var p pendingReply
	select {
	case p = <-a.replies:
	default:
		t.Fatal("no pending reply")
	}
	body, err := os.ReadFile(os.Getenv("BODY_PATH"))
	if err != nil || p.tag == "" || !strings.Contains(string(body), "【飞书回复 "+p.tag+"】") || strings.Contains(string(body), "rex-lark reply") {
		t.Fatalf("%s %v", body, err)
	}
	data, _ := json.Marshal(map[string]any{"result": map[string]any{"orcaSessionId": "test", "state": "done", "entries": []any{
		map[string]string{"kind": "message", "role": "assistant", "text": "private"},
		map[string]string{"kind": "message", "role": "assistant", "text": "【飞书回复 " + p.tag + "】\nanswer\n【回复结束】"},
	}}})
	if err := os.WriteFile(os.Getenv("BODY_PATH")+".answer", data, 0600); err != nil {
		t.Fatal(err)
	}
	if rest := a.collectReplies(t.Context(), []pendingReply{p}); len(rest) > 0 {
		t.Fatal("not consumed")
	}
	select {
	case r := <-requests:
		if r.Text != "answer" || r.PendingID != "om_test" || r.ChatID != "oc_test" || r.Profile != "alt" || r.Kind != "reply" {
			t.Fatalf("%+v", r)
		}
	case <-time.After(time.Second):
		t.Fatal("no request")
	}
}

func TestGivenCodexTranscriptWhenOnlyOneOrcaQuestionMatchesThenReturnThatTurnsFinalAnswer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	const start = `{"type":"event_msg","payload":{"type":"task_started","turn_id":"one"}}
{"type":"response_item","payload":{"role":"user","type":"message","content":[{"text":"You have 1 orchestration message. Run orca orchestration check --run run_test --terminal term_target."}]}}
{"type":"response_item","payload":{"type":"custom_tool_call_output","output":[{"text":"msg_test question from term_sender\n  【rex-lark 飞书投递·alt】test\n  【飞书回复 tag】"}]}}
`
	const end = `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"one","last_agent_message":"answer"}}
`
	for _, tc := range []struct{ data, want string }{
		{start + end, "answer"}, {start, ""}, {strings.Replace(start, "msg_test", "msg_other", 1) + end, ""}, {strings.Replace(start, "term_target", "term_other", 1) + end, ""},
		{start + strings.Replace(end, "one", "two", 1), ""},
		{start + `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"text":"private"}]}}` + "\n" + end, ""},
		{start + strings.Replace(end, "answer", "【不回群】", 1), ""},
	} {
		if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		p := pendingReply{tag: "tag", receipt: "msg_test", terminal: "term_target", sender: "term_sender"}
		if got := p.codexAnswer(path); got != tc.want {
			t.Fatalf("got %q, want %q for %s", got, tc.want, tc.data)
		}
	}
}
