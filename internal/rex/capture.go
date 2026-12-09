package rex

import (
	"regexp"
	"strings"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/jstext"
)

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b[\\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[ -/]*[0-~]")

func StripAnsi(s string) string { return ansi.ReplaceAllString(s, "") }

// controlChars: C0/C1 control characters, line separators, bidi controls and zero-width spaces never belong
// in text typed into a terminal: the agent reads them raw, a person reading the screen sees reordered or
// hidden text. ZWNJ and ZWJ stay: they join Persian words and emoji sequences.
var controlChars = &unicodeSet{ranges: [][2]rune{
	{0x0000, 0x0008}, {0x000B, 0x000C}, {0x000E, 0x001F}, {0x061C, 0x061C}, {0x007F, 0x009F},
	{0x200B, 0x200B}, {0x2028, 0x2029}, {0x202A, 0x202E}, {0x2066, 0x2069},
}}

type unicodeSet struct{ ranges [][2]rune }

func (u *unicodeSet) has(r rune) bool {
	for _, rg := range u.ranges {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	return false
}

func (u *unicodeSet) strip(s string) string {
	if !strings.ContainsFunc(s, u.has) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if u.has(r) {
			return -1
		}
		return r
	}, s)
}

func StripControlChars(s string) string { return controlChars.strip(s) }

var (
	promptLine    = regexp.MustCompile(`^` + jstext.SpaceClass + `*(?:[>❯❭❮›]|│|╭|╰|\$)` + jstext.SpaceClass + `?`)
	boxBorderLine = regexp.MustCompile(`^` + jstext.SpaceClass + `*[│╭╰]`)
)

// DraftPending: is the draft still sitting in the input box? Only the box around the last prompt line
// counts: TUIs such as Antigravity echo a submitted message into the transcript as `> text`, which looks
// exactly like a prompt and sits within the last lines of the screen.
func DraftPending(screen, draft string) bool {
	if draft == "" {
		return false
	}
	lines := strings.Split(StripAnsi(screen), "\n")
	for len(lines) > 0 && jstext.Trim(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	i := len(lines) - 1
	for i >= 0 && !promptLine.MatchString(lines[i]) {
		i--
	}
	if i < 0 {
		from := len(lines) - 6
		if from < 0 {
			from = 0
		}
		return strings.Contains(strings.Join(lines[from:], "\n"), draft)
	}
	start, end := i, i
	for start > 0 && boxBorderLine.MatchString(lines[start-1]) {
		start--
	}
	for end+1 < len(lines) && boxBorderLine.MatchString(lines[end+1]) {
		end++
	}
	return strings.Contains(strings.Join(lines[start:end+1], "\n"), draft)
}
