package bridge

import (
	"fmt"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
)

// Cards are described transport-neutrally: `lark.CardMessage` renders one for Feishu, the dry-run console
// renders it as text.

// FooterQuote: `> …` blockquote, supported by card JSON 2.0 markdown, drawn muted.
func FooterQuote(parts []string) string {
	escaped := make([]string, len(parts))
	for i, p := range parts {
		escaped[i] = EscapeLarkMarkdown(p)
	}
	return "> " + join(escaped, " · ")
}

func join(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}

type Provenance struct {
	Workspace  string
	BlockLabel string
	BlockID    string
	HostLabel  string
	Time       string
}

// ProvenanceFooter: `{workspace} · {terminal}-{short id} on {device} · {time}`
func ProvenanceFooter(p Provenance) string {
	label := p.BlockLabel
	if label == "" {
		label = "shell"
	}
	return FooterQuote([]string{p.Workspace, label + "-" + p.BlockID + " on " + p.HostLabel, p.Time})
}

type StatusCardInput struct {
	State      string
	Kind       string
	App        string
	Msg        string
	Workspace  string
	BlockLabel string
	BlockID    string
	Tail       []string
	Omitted    int
	HostLabel  string
	Time       string
}

func StatusCard(i StatusCardInput) lark.CardSpec {
	kind := ""
	if i.Kind != "" {
		kind = " · " + i.Kind
	}
	var paragraphs []string
	if i.Omitted > 0 {
		paragraphs = append(paragraphs, fmt.Sprintf("…已省略前 %d 行", i.Omitted))
	}
	if i.Msg != "" {
		who := ""
		if i.App != "" {
			who = "**" + EscapeLarkMarkdown(i.App) + "**："
		}
		paragraphs = append(paragraphs, who+EscapeLarkMarkdown(i.Msg))
	}
	tail := "(屏幕为空)"
	if len(i.Tail) > 0 {
		tail = FenceSafe(join(i.Tail, "\n"))
	}
	return lark.CardSpec{
		Title:      StateEmoji(i.State) + " " + i.State + kind,
		Paragraphs: paragraphs,
		Code:       &tail,
		Footer:     ProvenanceFooter(Provenance{i.Workspace, i.BlockLabel, i.BlockID, i.HostLabel, i.Time}),
	}
}

type NoticeCardInput struct {
	Provenance
	Emoji string
	Text  string
}

// NoticeCard: short top-level notice (e.g. the bound terminal exited).
func NoticeCard(i NoticeCardInput) lark.CardSpec {
	return lark.CardSpec{
		Title:      i.Emoji + " " + EscapeLarkMarkdown(i.Text),
		Paragraphs: []string{},
		Footer:     ProvenanceFooter(i.Provenance),
	}
}

// SpecToText: plain-text projection for the dry-run console.
func SpecToText(spec lark.CardSpec) string {
	var out []string
	if spec.Title != "" {
		out = append(out, spec.Title)
	}
	out = append(out, spec.Paragraphs...)
	if spec.Code != nil {
		out = append(out, "```", *spec.Code, "```")
	}
	if spec.Footer != "" {
		out = append(out, spec.Footer)
	}
	return join(out, "\n")
}

type AgentMessageInput struct {
	Kind       string
	Text       string
	Workspace  string
	BlockLabel string
	BlockID    string
	HostLabel  string
	Time       string
}

// AgentMessageCard: agent-authored text (`rex-lark reply` / `notify`). The text leads, passed through as Lark
// markdown; `notify` keeps a one-word header so a proactive message is distinguishable from an answer.
func AgentMessageCard(i AgentMessageInput) lark.CardSpec {
	title := ""
	if i.Kind == "notify" {
		title = "📢 通知"
	}
	text := JSTrim(i.Text)
	if text == "" {
		text = "(空)"
	}
	return lark.CardSpec{
		Title:      title,
		Paragraphs: []string{text},
		Footer:     ProvenanceFooter(Provenance{i.Workspace, i.BlockLabel, i.BlockID, i.HostLabel, i.Time}),
	}
}
