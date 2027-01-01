package orcaadapter

import (
	"strings"
	"testing"
)

func TestFormatOrcaBody(t *testing.T) {
	t.Run("Given a Feishu message / When it is formatted for terminal transport / Then author text attachments and the reply command are self-contained", func(t *testing.T) {
		path := "/tmp/report.pdf"
		body := FormatOrcaBody(Frame{
			Type:       "message",
			ChatID:     "oc_orca",
			Profile:    "rex",
			MessageID:  "om_1",
			Text:       "请看一下状态",
			AuthorName: "user",
			Resources:  []StreamResource{{Type: "file", FileKey: "f1", FileName: "report.pdf", Path: path}},
			At:         1,
		}, FormatOptions{Chat: "oc_orca", ChatLabel: "alt", RexLark: "/home/user/.local/bin/rex-lark", Transport: "terminal"})
		for _, want := range []string{
			"【rex-lark 飞书投递·alt】（默认用", "user：请看一下状态",
			"report.pdf → /tmp/report.pdf",
			"（默认用 rex-lark reply 回复）",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %q in:\n%s", want, body)
			}
		}
		if strings.Contains(body, "不要用 orca orchestration reply") {
			t.Fatalf("terminal transport carried the orchestration warning:\n%s", body)
		}
	})
	t.Run("Given orchestration transport / When the body is formatted / Then it keeps the dead-mail warning", func(t *testing.T) {
		body := FormatOrcaBody(Frame{Type: "message", ChatID: "oc_orca", MessageID: "om_1", Text: "hi", At: 1}, FormatOptions{Chat: "oc_orca", Transport: "orchestration"})
		if !strings.Contains(body, "不要用 orca orchestration reply") {
			t.Fatalf("missing warning:\n%s", body)
		}
	})
}

func boolp(v bool) *bool { return &v }

func TestTerminalMatching(t *testing.T) {
	terminals := []OrcaTerminal{
		{Handle: "term_wrong", WorktreePath: "/tmp/other", TabID: "a", LeafID: "b", Connected: boolp(true), Writable: boolp(true), Orphaned: boolp(false), AgentIdentity: "devin"},
		{Handle: "term_target", WorktreePath: "/tmp/repo", TabID: "tab", LeafID: "leaf", Connected: boolp(true), Writable: boolp(true), Orphaned: boolp(false), AgentIdentity: "devin"},
		{Handle: "term_dead", WorktreePath: "/tmp/repo", TabID: "x", LeafID: "y", Connected: boolp(false), Writable: boolp(true), Orphaned: boolp(false), AgentIdentity: "devin"},
	}
	t.Run("Given an exact pane key / When terminals are matched / Then the exact pane wins", func(t *testing.T) {
		got := MatchOrcaTerminal(terminals, MatchOptions{WorktreePath: "/tmp/repo", PaneKey: "tab:leaf", Agent: "devin"})
		if got == nil || got.Handle != "term_target" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("Given Orca detached a live exact target / When terminals are matched / Then the recorded pane key identifies it", func(t *testing.T) {
		detached := append(append([]OrcaTerminal{}, terminals...), OrcaTerminal{
			Handle: "term_detached", WorktreePath: "/tmp/repo", TabID: "pty:detached", LeafID: "pty:detached", RecordedPaneKey: "old-tab:old-leaf",
			Connected: boolp(true), Writable: boolp(true), Orphaned: boolp(true), AgentIdentity: "devin",
		})
		got := MatchOrcaTerminal(detached, MatchOptions{WorktreePath: "/tmp/repo", PaneKey: "old-tab:old-leaf", Agent: "devin"})
		if got == nil || got.Handle != "term_detached" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("Given only an orphaned ambiguous terminal / When terminals are matched / Then it is not a fallback", func(t *testing.T) {
		var detached []OrcaTerminal
		for _, term := range terminals {
			if term.Handle == "term_target" {
				term.TabID = "pty:detached"
				term.LeafID = "pty:detached"
				term.Orphaned = boolp(true)
			}
			detached = append(detached, term)
		}
		if got := MatchOrcaTerminal(detached, MatchOptions{WorktreePath: "/tmp/repo", Agent: "devin"}); got != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("Given no pane key / When terminals are matched / Then the live agent terminal in the worktree is the fallback", func(t *testing.T) {
		got := MatchOrcaTerminal(terminals, MatchOptions{WorktreePath: "/tmp/repo", Agent: "devin"})
		if got == nil || got.Handle != "term_target" {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("Given no live matching terminal / When terminals are matched / Then there is no target", func(t *testing.T) {
		if got := MatchOrcaTerminal(terminals, MatchOptions{WorktreePath: "/tmp/none", Agent: "devin"}); got != nil {
			t.Fatalf("%+v", got)
		}
	})
	t.Run("Given a live global floating terminal / When a sender is matched / Then it can be the dead-letter sender", func(t *testing.T) {
		withSender := []OrcaTerminal{
			{Handle: "term_agent", WorktreeID: "repo::/tmp/repo", Connected: boolp(true), Writable: boolp(true), Orphaned: boolp(false), AgentIdentity: "devin"},
			{Handle: "term_shell", WorktreeID: "global-floating-terminal", Connected: boolp(true), Writable: boolp(true), Orphaned: boolp(false)},
		}
		got := MatchSenderTerminal(withSender)
		if got == nil || got.Handle != "term_shell" {
			t.Fatalf("%+v", got)
		}
		if got := MatchSenderTerminal(terminals); got != nil {
			t.Fatalf("%+v", got)
		}
	})
}

func TestGivenAutoReplyWhenFormattingThenOnlyTheTaggedAnswerIsRequested(t *testing.T) {
	opts, ok := ParseArgs([]string{"--chat", "oc_test", "--transport", "orchestration", "--terminal", "orca_session_id:test", "--auto-reply"})
	if !ok || !opts.AutoReply || !strings.Contains(FormatOrcaBody(Frame{Text: "question"}, FormatOptions{Transport: opts.Transport, Chat: opts.Chat, ReplyTag: "xyz"}), "【飞书回复 xyz】") {
		t.Fatal("missing reply tag")
	}
}

func TestGivenSingleOrMultipleChatsWhenFormattingTerminalInputThenOnlySharedTerminalsNameTheChat(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"", "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）进展如何"},
		{"alt", "【rex-lark 飞书投递·alt】（默认用 rex-lark reply 回复）进展如何"},
	} {
		got := FormatOrcaBody(Frame{Text: "进展如何"}, FormatOptions{Chat: "oc_test", ChatLabel: tc.label, ReplyTag: "private", Transport: "terminal", RexLark: "/tmp/bin/rex-lark"})
		if got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}
