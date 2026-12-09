// Package bridge is the bridge itself: what arrives from the chats goes to the terminals, what the
// terminals report goes back to the chats, and the rules of both live here once.
package bridge

import (
	"crypto/rand"
	"fmt"
	"regexp"
	"strings"
	"time"
	_ "time/tzdata" // the binary carries its own zone database: a daemon may have no authority to install one
	"unicode/utf16"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/jstext"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// ---- what a person typed in a chat ----

var Commands = []string{"bind", "unbind", "status", "monitor", "home", "help"}

// Mentions arrive as a leading `@name` token (whatever placeholder the channel keeps).
var leadingMention = regexp.MustCompile(`^` + jstext.SpaceClass + `*@[^` + jstext.SpaceClass[1:len(jstext.SpaceClass)-1] + `@]+` + jstext.SpaceClass + `*`)

func StripLeadingMention(text string) string {
	return leadingMention.ReplaceAllString(text, "")
}

type Command struct {
	Name string
	Arg  string
}

// ParseCommand: a message whose first word is one of the bridge's commands, with the rest as its argument.
func ParseCommand(text string) *Command {
	body := JSTrim(StripLeadingMention(text))
	sp := strings.IndexFunc(body, isJSSpace)
	first := body
	if sp >= 0 {
		first = body[:sp]
	}
	first = strings.ToLower(first)
	for _, c := range Commands {
		if c == first {
			arg := ""
			if sp >= 0 {
				arg = JSTrim(body[sp+1:])
			}
			return &Command{Name: first, Arg: arg}
		}
	}
	return nil
}

func isJSSpace(r rune) bool { return jstext.IsSpace(r) }

// JSTrim is JavaScript's `String.prototype.trim`.
func JSTrim(s string) string { return jstext.Trim(s) }

var jsSpaceRun = regexp.MustCompile(jstext.SpaceRun)

// NormalizeInboundText: terminal input is one line; newlines would be submitted as several commands.
func NormalizeInboundText(text string) string {
	return JSTrim(jsSpaceRun.ReplaceAllString(rex.StripControlChars(StripLeadingMention(text)), " "))
}

const unambiguousAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// NewBindCode: a one-time code a person can read off a screen and type into a chat without confusing its letters.
func NewBindCode(length int) string {
	if length <= 0 {
		length = 6
	}
	buf := make([]byte, length)
	if _, err := rand.Read(buf); err != nil {
		panic(err) // crypto/rand never fails on the platforms this runs on, and a code must not be guessable
	}
	out := make([]byte, length)
	for i, b := range buf {
		out[i] = unambiguousAlphabet[int(b)%len(unambiguousAlphabet)]
	}
	return string(out)
}

var nonCodeChar = regexp.MustCompile(`[^A-Z0-9]`)

// NormalizeCode: a code redeems in any case with any characters between its letters.
func NormalizeCode(code string) string {
	return nonCodeChar.ReplaceAllString(strings.ToUpper(JSTrim(code)), "")
}

// ---- what a terminal showed ----

// captureControls: control characters left in a line of a capture once the escape sequences are gone (a tab stays).
var captureControls = runeRanges{{0x0000, 0x0008}, {0x000B, 0x001F}, {0x007F, 0x009F}}

type runeRanges [][2]rune

func (u runeRanges) has(r rune) bool {
	for _, rg := range u {
		if r >= rg[0] && r <= rg[1] {
			return true
		}
	}
	return false
}

func (u runeRanges) strip(s string) string {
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

// Box-drawing only; plain `----` or `====` separators are content and stay.
var (
	borderChars   = jstext.SpaceClass[1:len(jstext.SpaceClass)-1] + "│┃─━═╭╮╰╯┏┓┗┛├┤┬┴┼╱╲▁▂▃▄▅▆▇█▏▎▍▌▋▊▉"
	borderLine    = regexp.MustCompile(`^[` + borderChars + `]+$`)
	hasBoxChar    = regexp.MustCompile(`[│┃─━═╭╮╰╯┏┓┗┛├┤┬┴┼╱╲▁▂▃▄▅▆▇█▏▎▍▌▋▊▉]`)
	trailingSpace = regexp.MustCompile(jstext.SpaceClass + `+$`)
	crlf          = regexp.MustCompile(`\r?\n`)
)

func IsBorderLine(line string) bool {
	t := JSTrim(line)
	return len(t) > 0 && borderLine.MatchString(t) && hasBoxChar.MatchString(t)
}

// CleanCapture: lines of a capture with escape sequences and control characters removed, borders dropped,
// blank runs collapsed to one, ends trimmed.
func CleanCapture(text string) []string {
	out := []string{}
	blank := false
	for _, raw := range crlf.Split(rex.StripAnsi(text), -1) {
		line := trailingSpace.ReplaceAllString(captureControls.strip(raw), "")
		if IsBorderLine(line) {
			continue
		}
		if JSTrim(line) == "" {
			if len(out) > 0 && !blank {
				out = append(out, "")
			}
			blank = true
			continue
		}
		blank = false
		out = append(out, line)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

type TailLimits struct {
	TailLines int
	MaxLines  int
	MaxChars  int
}

type Tail struct {
	Lines   []string
	Omitted int
}

// utf16Len is the length JavaScript sees: what the card limits were written against.
func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func tailChars(lines []string) int {
	n := 0
	for _, l := range lines {
		n += utf16Len(l) + 1
	}
	return n
}

// TruncateTail keeps everything when small; otherwise the last `tailLines`, then shedding whole lines from
// the top until under `maxChars`.
func TruncateTail(lines []string, limits TailLimits) Tail {
	if len(lines) <= limits.MaxLines && tailChars(lines) <= limits.MaxChars {
		return Tail{Lines: lines, Omitted: 0}
	}
	kept := lines
	if len(kept) > limits.TailLines {
		kept = kept[len(kept)-limits.TailLines:]
	}
	omitted := len(lines) - len(kept)
	shed := 0
	for len(kept) > 1 && tailChars(kept) > limits.MaxChars {
		kept = kept[1:]
		shed++
	}
	if len(kept) > 0 && tailChars(kept) > limits.MaxChars {
		lead := kept[0]
		from := tailChars(kept) - limits.MaxChars + 1
		units := utf16.Encode([]rune(lead))
		if from >= 0 && from < len(units) && units[from] >= 0xdc00 && units[from] <= 0xdfff {
			from++
		}
		if from > len(units) {
			from = len(units)
		}
		kept[0] = "…" + string(utf16.Decode(units[from:]))
	}
	return Tail{Lines: kept, Omitted: omitted + shed}
}

var fenceRun = regexp.MustCompile("`{3,}")

// FenceSafe: the capture goes inside a ``` fence, so it must not contain one of its own.
func FenceSafe(code string) string {
	return fenceRun.ReplaceAllStringFunc(code, func(m string) string { return strings.Repeat("ˋ", len(m)) })
}

var regexpSpecial = regexp.MustCompile(`[.*+?^${}()|[\]\\]`)

// RedactCodes: live bind codes never leave the machine inside a card. `bind` redeems a code in any case with
// any separators between its characters, so every such spelling, with up to three separator characters between
// letters, becomes a same-length placeholder.
func RedactCodes(s string, codes []string) string {
	out := s
	for _, c := range codes {
		if c == "" {
			continue
		}
		var spelled strings.Builder
		for i, ch := range c {
			if i > 0 {
				spelled.WriteString("[^A-Za-z0-9]{0,3}")
			}
			spelled.WriteString(regexpSpecial.ReplaceAllString(string(ch), `\$0`))
		}
		out = regexp.MustCompile("(?i)"+spelled.String()).ReplaceAllStringFunc(out, func(m string) string {
			return strings.Repeat("▪", utf16Len(m))
		})
	}
	return out
}

var markdownSpecials = regexp.MustCompile(`[&<>*~` + "`" + `[\]\\_]`)

// EscapeLarkMarkdown: for prose we render ourselves (labels, messages), not for fenced code. Lark card
// markdown understands HTML entities (`&#95;`) but not backslash escapes, so `\_` would show literally.
func EscapeLarkMarkdown(s string) string {
	return markdownSpecials.ReplaceAllStringFunc(s, func(c string) string {
		units := utf16.Encode([]rune(c))
		return fmt.Sprintf("&#%d;", units[0])
	})
}

func StateEmoji(state string) string {
	switch state {
	case "blocked":
		return "⛔"
	case "error":
		return "❌"
	case "done":
		return "✅"
	case "working":
		return "⏳"
	default:
		return "💬"
	}
}

// FormatTime renders `HH:mm` at `tz` (UTC+8 by default); a time it cannot read is given back as it came.
func FormatTime(iso string, tz string) string {
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	t, ok := parseJSTime(iso)
	if !ok {
		return iso
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return iso
	}
	return t.In(loc).Format("15:04")
}

// parseJSTime accepts what JavaScript's `new Date(string)` accepts of what Rex writes: an ISO 8601 stamp
// with its offset, a space-separated local stamp, or a bare date (midnight UTC).
func parseJSTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02 15:04:05.999999999", "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
