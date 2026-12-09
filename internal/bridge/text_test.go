package bridge

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

func TestCleanCapture(t *testing.T) {
	t.Run("Given a capture with escape sequences / When cleaned / Then they are gone", func(t *testing.T) {
		if got := rex.StripAnsi("\x1b[31mred\x1b[0m \x1b]0;title\x07plain"); got != "red plain" {
			t.Fatalf("%q", got)
		}
	})
	t.Run("Given lines / When asked whether they are borders / Then box-drawing is, plain separators are content", func(t *testing.T) {
		for line, want := range map[string]bool{"╭──────────╮": true, "│  yes     │": false, "──────": true, "------": false, "======": false} {
			if got := IsBorderLine(line); got != want {
				t.Errorf("%q: %v", line, got)
			}
		}
	})
	t.Run("Given blank runs and trailing blanks / When cleaned / Then runs collapse to one and the ends are trimmed", func(t *testing.T) {
		assertLines(t, CleanCapture("a\n\n\n\nb\n\n"), "a", "", "b")
	})
	t.Run("Given a TUI frame / When cleaned / Then pure borders inside go and titled ones stay", func(t *testing.T) {
		tui := strings.Join([]string{"╭─ Allow? ─╮", "│ 1. Yes   │", "────────────", "│ 2. No    │", "╰──────────╯", "", "> done"}, "\n")
		assertLines(t, CleanCapture(tui), "╭─ Allow? ─╮", "│ 1. Yes   │", "│ 2. No    │", "", "> done")
	})
	t.Run("Given escape sequences of every kind / When cleaned / Then DCS, APC and two-byte ones go, and so does any control character left", func(t *testing.T) {
		assertLines(t, CleanCapture("a\x1b7b"), "ab")
		assertLines(t, CleanCapture("\x1bP$qm\x1b\\text"), "text")
		assertLines(t, CleanCapture("\x1b_GaGVsbG8=\x1b\\x\x1b]8;;https://x\x1b\\y"), "xy")
		assertLines(t, CleanCapture("a\x00b\rc"), "abc")
		assertLines(t, CleanCapture("tab\tstays"), "tab\tstays")
	})
}

func assertLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %q want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}

func TestTruncateTail(t *testing.T) {
	limits := TailLimits{TailLines: 3, MaxLines: 5, MaxChars: 1000}
	t.Run("Given a small capture / When truncated / Then everything stays", func(t *testing.T) {
		r := TruncateTail([]string{"1", "2"}, limits)
		assertLines(t, r.Lines, "1", "2")
		if r.Omitted != 0 {
			t.Fatal(r.Omitted)
		}
	})
	t.Run("Given too many lines / When truncated / Then only the tail stays", func(t *testing.T) {
		r := TruncateTail([]string{"1", "2", "3", "4", "5", "6"}, limits)
		assertLines(t, r.Lines, "4", "5", "6")
		if r.Omitted != 3 {
			t.Fatal(r.Omitted)
		}
	})
	t.Run("Given too many characters / When truncated / Then lines are shed from the top until it fits", func(t *testing.T) {
		r := TruncateTail([]string{strings.Repeat("x", 600), strings.Repeat("y", 600), "z"}, limits)
		assertLines(t, r.Lines, strings.Repeat("y", 600), "z")
		if r.Omitted != 1 {
			t.Fatal(r.Omitted)
		}
		huge := TruncateTail([]string{strings.Repeat("a", 5000)}, limits)
		if len(huge.Lines[0]) > 5001-4000 {
			t.Fatalf("%d", len(huge.Lines[0]))
		}
	})
	t.Run("Given a cut that lands inside a surrogate pair / When truncated / Then the whole character goes: every kept line is well-formed", func(t *testing.T) {
		limits := TailLimits{TailLines: 30, MaxLines: 40, MaxChars: 1200}
		lines := []string{
			strings.Repeat("😀", 100) + strings.Repeat("b", 1001),
			strings.Repeat("👍🏽", 80) + strings.Repeat("z", 1045),
			strings.Repeat("x", 1197) + "😀😀" + strings.Repeat("b", 50),
		}
		for _, line := range lines {
			kept := TruncateTail([]string{line}, limits).Lines
			if len(kept) != 1 || !strings.HasPrefix(kept[0], "…") || !utf8.ValidString(kept[0]) || strings.ContainsRune(kept[0], utf8.RuneError) || !strings.HasSuffix(line, kept[0][len("…"):]) {
				t.Fatalf("%d lines, prefix %v, valid %v, %q", len(kept), strings.HasPrefix(kept[0], "…"), utf8.ValidString(kept[0]), kept[0])
			}
		}
		for cut := 0; cut < 8; cut++ {
			line := strings.Repeat("a", 1196-cut) + "😀😀😀" + strings.Repeat("b", 20+cut)
			kept := TruncateTail([]string{line}, limits).Lines[0]
			// what stays is the line's own tail: a whole character, never half of one
			if !strings.HasPrefix(kept, "…") || !strings.HasSuffix(line, kept[len("…"):]) || strings.ContainsRune(kept, utf8.RuneError) {
				t.Fatalf("cut %d: %q", cut, kept)
			}
		}
	})
}

func TestRedactCodes(t *testing.T) {
	t.Run("Given a live code / When redacted / Then it is masked in the exact form and in the case and separator variants normalizeCode accepts", func(t *testing.T) {
		out := RedactCodes("bind K7Q2XF / k7q2xf / K7Q2-XF / k7---q2xf / k7_q2 xf / ok 7 q 2 x f", []string{"K7Q2XF"})
		want := "bind ▪▪▪▪▪▪ / ▪▪▪▪▪▪ / ▪▪▪▪▪▪▪ / ▪▪▪▪▪▪▪▪▪ / ▪▪▪▪▪▪▪▪ / o▪▪▪▪▪▪▪▪▪▪▪" // "ok 7 q 2 x f" contains a redeemable spelling too
		if out != want {
			t.Fatalf("%q", out)
		}
		if regexp.MustCompile(`[kK][^A-Za-z0-9]{0,3}7[^A-Za-z0-9]{0,3}[qQ]`).MatchString(out) {
			t.Fatal("a redeemable spelling is left")
		}
	})
	t.Run("Given a code-like word that does not redeem / When redacted / Then it stays", func(t *testing.T) {
		if got := RedactCodes("K7Q2XG stays", []string{"K7Q2XF"}); got != "K7Q2XG stays" {
			t.Fatalf("%q", got)
		}
		if got := RedactCodes("k    7q2xf", []string{"K7Q2XF"}); got != "k    7q2xf" { // beyond three separator characters: the documented limit
			t.Fatalf("%q", got)
		}
		if got := RedactCodes("no codes", nil); got != "no codes" {
			t.Fatalf("%q", got)
		}
	})
}

func TestMarkdownSafety(t *testing.T) {
	t.Run("Given text with fences / When made fence-safe / Then inner fences break", func(t *testing.T) {
		if got := FenceSafe("a```b````c"); got != "aˋˋˋbˋˋˋˋc" {
			t.Fatalf("%q", got)
		}
	})
	t.Run("Given prose with markup characters / When escaped / Then each becomes the entity Lark understands", func(t *testing.T) {
		want := "&#42;&#42;bold&#42;&#42; &#91;x&#93;(y) &#60;at id=all&#62; a&#95;b &#38; c"
		if got := EscapeLarkMarkdown("**bold** [x](y) <at id=all> a_b & c"); got != want {
			t.Fatalf("%q", got)
		}
	})
	t.Run("Given ISO stamps / When formatted / Then HH:mm in UTC+8, and what is not a time comes back as it came", func(t *testing.T) {
		for in, want := range map[string]string{
			"2026-11-25T15:14:51.011125+00:00": "23:14",
			"2026-11-25T10:00:00.000000+08:00": "10:00",
			"2026-12-08T15:04:05.123Z":         "23:04",
			"2026-12-08 15:04:05":              "23:04",
			"garbage":                          "garbage",
		} {
			if got := FormatTime(in, ""); got != want {
				t.Errorf("%s: %q want %q", in, got, want)
			}
		}
	})
}

func TestCommands(t *testing.T) {
	t.Run("Given bind codes / When minted and normalised / Then six unambiguous letters, and what people type still redeems", func(t *testing.T) {
		code := NewBindCode(6)
		if !regexp.MustCompile(`^[A-HJ-NP-Z2-9]{6}$`).MatchString(code) {
			t.Fatalf("%q", code)
		}
		if NormalizeCode(" "+strings.ToLower(code)+" ") != code || NormalizeCode("k7q2-xf") != "K7Q2XF" {
			t.Fatal("a code does not survive what people type")
		}
	})
	t.Run("Given chat messages / When parsed / Then commands are recognised only by their first word after the mention", func(t *testing.T) {
		for text, want := range map[string]*Command{
			"@rex-mini bind K7Q2XF":     {Name: "bind", Arg: "K7Q2XF"},
			"@_user_1 status":           {Name: "status", Arg: ""},
			"monitor on":                {Name: "monitor", Arg: "on"},
			"help":                      {Name: "help", Arg: ""},
			"@rex-mini binder is loose": nil,
			"@rex-mini default":         nil,
			"continue":                  nil,
		} {
			got := ParseCommand(text)
			if (got == nil) != (want == nil) || got != nil && *got != *want {
				t.Errorf("%q: %+v", text, got)
			}
		}
	})
	t.Run("Given inbound text / When normalised / Then it is a single line without the mention or control characters", func(t *testing.T) {
		for in, want := range map[string]string{
			"@rex-mini  run the tests\n\nthen   report": "run the tests then report",
			"@rex-mini":                              "",
			"stop\x03 now\x1b[31m ok \u2028 end":     "stop now[31m ok end",
			"ok \u202Egpj.exe":                       "ok gpj.exe",
			"\u2066hide\u2069 \u061Cx\u202C \u200Bz": "hide x z",
			"می\u200Cشود 👨\u200D👩":                   "می\u200Cشود 👨\u200D👩", // ZWNJ and ZWJ join Persian words and emoji sequences
		} {
			if got := NormalizeInboundText(in); got != want {
				t.Errorf("%q: got %q want %q", in, got, want)
			}
		}
	})
}

func TestCards(t *testing.T) {
	t.Run("Given a status / When made a card / Then title, message, fenced tail and a quoted provenance footer", func(t *testing.T) {
		spec := StatusCard(StatusCardInput{State: "blocked", Kind: "permission", App: "probe", Msg: "m-blocked", Workspace: "rlb-test", BlockLabel: "shell", BlockID: "dd86d2", HostLabel: "host", Time: "10:00", Tail: []string{"a", "b"}, Omitted: 2})
		if spec.Title != "⛔ blocked · permission" {
			t.Fatalf("%q", spec.Title)
		}
		if len(spec.Paragraphs) != 2 || spec.Paragraphs[0] != "…已省略前 2 行" || spec.Paragraphs[1] != "**probe**：m-blocked" {
			t.Fatalf("%q", spec.Paragraphs)
		}
		if spec.Code == nil || *spec.Code != "a\nb" || spec.Footer != "> rlb-test · shell-dd86d2 on host · 10:00" {
			t.Fatalf("%+v", spec)
		}
	})
	t.Run("Given an empty screen / When made a card / Then it says so", func(t *testing.T) {
		spec := StatusCard(StatusCardInput{State: "done", Workspace: "w", BlockID: "b", HostLabel: "h", Time: "t"})
		if spec.Code == nil || *spec.Code != "(屏幕为空)" || spec.Paragraphs != nil {
			t.Fatalf("%+v", spec)
		}
	})
	t.Run("Given agent text / When made a card / Then a reply has no header and a notify keeps one", func(t *testing.T) {
		if got := lark.Stringify(AgentMessageCard(AgentMessageInput{Kind: "reply", Text: " hi ", Workspace: "w", BlockID: "b", HostLabel: "h", Time: "t"})); got != `{"paragraphs":["hi"],"footer":"> w · shell-b on h · t"}` {
			t.Fatalf("%s", got)
		}
		if got := lark.Stringify(AgentMessageCard(AgentMessageInput{Kind: "notify", Text: "", Workspace: "w", BlockID: "b", HostLabel: "h", Time: "t"})); got != `{"title":"📢 通知","paragraphs":["(空)"],"footer":"> w · shell-b on h · t"}` {
			t.Fatalf("%s", got)
		}
	})
	t.Run("Given a notice / When made a card and text / Then the text projection has every part", func(t *testing.T) {
		spec := NoticeCard(NoticeCardInput{Provenance: Provenance{"w", "label", "b", "h", "t"}, Emoji: "👋", Text: "终端已退出，绑定已解除"})
		if got := SpecToText(spec); got != "👋 终端已退出，绑定已解除\n> w · label-b on h · t" {
			t.Fatalf("%q", got)
		}
	})
}
