package rex

import (
	"strings"
	"testing"
)

func TestDraftPending(t *testing.T) {
	agySubmitted := strings.Join([]string{
		"──────────────────────────────",
		"> 【rex-lark 飞书投递】 我准备休息了，你审计完之后推进优化吧。",
		"  优化完之后再审一轮（请用 rex-lark reply 回复）",
		"○ Thought for 1m 38s (Active assignments across all workers…)",
		"● Ran 7 commands (+6 · rex-flow wait …)",
		"──────────────────────────────",
		">",
		"──────────────────────────────",
		"  ● [00:12:40] rex-flow wait asgn_0000c58ff53f running",
		"acme-app | devin/workbench | Gemini 4 Neon",
	}, "\n")
	// Same screen with the message typed into the input box instead of submitted.
	agyStuck := strings.Replace(agySubmitted, "\n>\n────", "\n> 【rex-lark 飞书投递】 我准备休息了，你审计完之后推进优化吧。\n────", 1)
	piSubmitted := strings.Join([]string{"❯", "────────────", "✽ Processing… (1m 26s)", "────────────", "❯", "────────────", "rex-lark-bridge | main"}, "\n")
	piStuck := strings.Join([]string{"❯", "────────────", "❯ 【rex-lark 飞书投递】 run the tests", "────────────", "rex-lark-bridge | main"}, "\n")
	cases := []struct {
		name, screen, draft string
		want                bool
	}{
		{"a message echoed into the transcript (Antigravity steering) is not a pending draft", agySubmitted, "【rex-lark 飞书投递】 我准备休息了", false},
		{"an Antigravity draft still in the input box is pending", agyStuck, "【rex-lark 飞书投递】 我准备休息了", true},
		{"a pi draft still in the input box is pending", piStuck, "【rex-lark 飞书投递】 run the t", true},
		{"a submitted pi message is not pending", piSubmitted, "【rex-lark 飞书投递】 run the t", false},
		{"Devin's ❭ prompt is recognised as pending", "⏺ ~/Coding/x\n──────────\n❭ hello stuck\n──────────\nSWE-2.1 Max", "hello stuck", true},
		{"a boxed draft is pending", "╭──────╮\n│ ❯ hello stuck   │\n╰──────╯\nfooter", "hello stuck", true},
		{"an empty box is not a draft", "╭──────╮\n│ ❯ ▏             │\n╰──────╯\nfooter", "hello stuck", false},
		{"without any prompt line it falls back to the last lines", "plain terminal\nhello stuck", "hello stuck", true},
		{"without any prompt line, a different last line is not the draft", "plain terminal\nhello sent", "hello stuck", false},
		{"no draft is never pending", "anything", "", false},
	}
	for _, c := range cases {
		t.Run("Given a screen / When asked whether the draft is pending / Then "+c.name, func(t *testing.T) {
			if got := DraftPending(c.screen, c.draft); got != c.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestStripAnsi(t *testing.T) {
	t.Run("Given a screen with colours, a window title and a hyperlink / When stripped / Then only the text is left", func(t *testing.T) {
		cases := map[string]string{
			"\x1b[31mred\x1b[0m \x1b]0;title\x07plain": "red plain",
			"a\x1b7b":            "ab",
			"\x1bP$qm\x1b\\text": "text",
			"\x1b_GaGVsbG8=\x1b\\x\x1b]8;;https://x\x1b\\y": "xy",
			"plain screen": "plain screen",
		}
		for screen, want := range cases {
			if got := StripAnsi(screen); got != want {
				t.Fatalf("%q: %q, not %q", screen, got, want)
			}
		}
	})
}
