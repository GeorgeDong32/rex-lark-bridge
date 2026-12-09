// Package lark is the Feishu side of the bridge: what the long connection delivers, read; what the bridge
// sends, written for the wire; and the REST calls between.
package lark

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Resource is an image or file a message carries, as Feishu reports it.
type Resource struct {
	Type          string  `json:"type"`
	FileKey       string  `json:"fileKey"`
	FileName      *string `json:"fileName,omitempty"`
	DurationMS    any     `json:"durationMs,omitempty"`
	CoverImageKey string  `json:"coverImageKey,omitempty"`
}

// InboundMessage is one Feishu message, read: mentions resolved, content converted, placeholders for
// resources stripped. Names of senders are not in the event, so nothing here says who wrote it.
type InboundMessage struct {
	ChatID     string     `json:"chatId"`
	MessageID  string     `json:"messageId"`
	ReplyTo    string     `json:"replyTo"`
	Text       string     `json:"text"`
	AuthorIsMe bool       `json:"authorIsMe"`
	Resources  []Resource `json:"resources,omitempty"`
	Mentions   []any      `json:"mentions"`
}

// InboundOptions: the bot's own open id (its own messages are dropped: nothing it sent is something it should
// answer), and how the messages a merged forward carries are fetched (`im.v1.message.get`); without it a
// forward shows as a placeholder.
type InboundOptions struct {
	BotOpenID        string
	FetchSubMessages func(ctx context.Context, messageID string) ([]any, error)
}

// ---- mentions: Feishu puts a placeholder key in the text and describes it in `mentions` ----

// jsSpace is what JavaScript's `\s` matches: ECMAScript's WhiteSpace and LineTerminator, not only ASCII's.
const jsSpace = `[\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`

type mention struct {
	key    string
	openID string
	hasID  bool
	userID any
	name   any
	isBot  bool
}

type mentions struct {
	order    []string
	byKey    map[string]*mention
	byOpenID map[string]*mention
	named    []*mention
}

// extractMentions answers nil when `raw` is present but not a list: such a message cannot be read.
func extractMentions(raw any, botOpenID string) *mentions {
	if raw != nil && list(raw) == nil {
		return nil
	}
	out := &mentions{byKey: map[string]*mention{}, byOpenID: map[string]*mention{}}
	for _, m := range list(raw) {
		r := obj(m)
		key := str(r.get("key"))
		if r == nil || key == "" {
			continue
		}
		if key == "@_all" {
			var name any
			if r.has("name") {
				name = r.get("name")
			}
			out.set(key, &mention{key: key, name: name})
			continue
		}
		id := obj(r.get("id"))
		openID := str(id.get("open_id"))
		info := &mention{key: key, openID: openID, isBot: botOpenID != "" && openID == botOpenID}
		if openID != "" {
			info.hasID = true
		}
		if id != nil && id.has("user_id") {
			info.userID = id.get("user_id")
		}
		if r.has("name") {
			info.name = r.get("name")
		}
		out.set(key, info)
		if openID != "" {
			out.byOpenID[openID] = info
		}
		out.named = append(out.named, info)
	}
	return out
}

func (m *mentions) set(key string, info *mention) {
	if _, seen := m.byKey[key]; !seen {
		m.order = append(m.order, key)
	}
	m.byKey[key] = info
}

// resolveMentions: the placeholders become names; the bot's own name goes, with a space on either side.
func resolveMentions(content string, m *mentions) string {
	if content == "" || len(m.byKey) == 0 {
		return content
	}
	out := content
	for _, key := range m.order {
		info := m.byKey[key]
		if info.isBot {
			out = regexp.MustCompile(jsSpace+`?`+regexp.QuoteMeta(key)+jsSpace+`?`).ReplaceAllString(out, " ")
			continue
		}
		if truthy(info.name) {
			out = strings.ReplaceAll(out, key, "@"+scalarLike(info.name))
		}
	}
	return strings.TrimSpace(regexp.MustCompile(`[ \t]{2,}`).ReplaceAllString(out, " "))
}

// scalarLike is what a template literal makes of a value.
func scalarLike(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return jsNumber(x)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return "undefined"
	}
	return ""
}

// ---- converters: one per message type, the text and resources a message carries ----

type converted struct {
	content   string
	resources []Resource
}

type convertCtx struct {
	messageID string
	mentions  *mentions
	fetch     func(ctx context.Context, messageID string) ([]any, error)
}

var none = converted{content: "[rich text message]"}

var atMentionRe = regexp.MustCompile(`<at(\s+)user_id(\s*)=(\s*)"(.*?)">(.*?)</at>`)
var imageKeyRe = regexp.MustCompile(`!\[(.*?)\]\(([^)]+)\)`)

func formatDuration(ms any) (string, bool) {
	n, ok := ms.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return "", false
	}
	if n < 1e3 {
		return fmt.Sprintf("%dms", int64(math.Floor(n+0.5))), true
	}
	if math.Mod(n, 1e3) == 0 {
		return jsNumber(n/1e3) + "s", true
	}
	return strconv.FormatFloat(n/1e3, 'f', 1, 64) + "s", true
}

// Feishu shows Beijing time; the forwarded-message header is printed the way the client shows it.
func beijing(n float64) time.Time {
	return time.UnixMilli(int64(n)).Add(8 * time.Hour).UTC()
}

func pad(n int) string { return fmt.Sprintf("%02d", n) }

func millisToDatetime(ms any) (string, bool) {
	var n float64
	switch x := ms.(type) {
	case nil:
		return "", false
	case string:
		v, ok := jsParseInt(x)
		if !ok {
			return "", false
		}
		n = v
	case float64:
		n = x
	default:
		return "", false
	}
	if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 {
		return "", false
	}
	d := beijing(n)
	return fmt.Sprintf("%04d-%s-%s %s:%s", d.Year(), pad(int(d.Month())), pad(d.Day()), pad(d.Hour()), pad(d.Minute())), true
}

func formatRFC3339Beijing(ms float64) string {
	d := beijing(ms)
	return fmt.Sprintf("%04d-%s-%sT%s:%s:%s+08:00", d.Year(), pad(int(d.Month())), pad(d.Day()), pad(d.Hour()), pad(d.Minute()), pad(d.Second()))
}

func indentLines(text, indent string) string {
	return indent + strings.ReplaceAll(text, "\n", "\n"+indent)
}

// applyStyle: styles wrap in a fixed order, emphasis innermost.
func applyStyle(text string, style any) string {
	s := list(style)
	if len(s) == 0 {
		return text
	}
	has := func(name string) bool {
		for _, v := range s {
			if v == name {
				return true
			}
		}
		return false
	}
	out := text
	if has("bold") {
		out = "**" + out + "**"
	}
	if has("italic") {
		out = "*" + out + "*"
	}
	if has("underline") {
		out = "<u>" + out + "</u>"
	}
	if has("lineThrough") || has("strikethrough") {
		out = "~~" + out + "~~"
	}
	if has("codeInline") || has("code") {
		out = "`" + out + "`"
	}
	return out
}

var localePriority = []string{"zh_cn", "en_us", "ja_jp"}

func unwrapLocale(parsed *Obj) *Obj {
	if parsed.has("title") || parsed.has("content") {
		return parsed
	}
	for _, loc := range localePriority {
		if hit := obj(parsed.get(loc)); hit != nil {
			return hit
		}
	}
	for _, v := range parsed.Values() {
		if hit := obj(v); hit != nil {
			return hit
		}
	}
	return nil
}

type attachment struct {
	fileKey  string
	fileName *string
	isFolder bool
}

// topLevelAttachments: the attachment zone of a post (`files`); entries without a usable key are skipped.
func topLevelAttachments(parsed *Obj) []attachment {
	var out []attachment
	for _, f := range list(parsed.get("files")) {
		rec := obj(f)
		key := str(rec.get("file_key"))
		if rec == nil || key == "" {
			continue
		}
		a := attachment{fileKey: key, isFolder: rec.get("is_folder") == true}
		if name, ok := rec.get("file_name").(string); ok {
			a.fileName = &name
		}
		out = append(out, a)
	}
	return out
}

// processMdText: an `md` element is markdown; `<at>` tags become names and images become resources outside
// code fences.
func processMdText(text string, resources *[]Resource) string {
	parts := strings.Split(text, "```")
	total := len(parts)
	for i, part := range parts {
		inside := i%2 == 1
		if inside && total%2 == 0 && i == total-1 {
			inside = false
		}
		if inside {
			continue
		}
		parts[i] = replaceAll(atMentionRe, part, func(g []string) string {
			if g[4] == "all" || g[4] == "all_members" {
				return "@all"
			}
			if g[5] != "" {
				return "@" + g[5]
			}
			return "@" + g[4]
		})
		for _, m := range imageKeyRe.FindAllStringSubmatch(parts[i], -1) {
			if m[2] != "" {
				*resources = append(*resources, Resource{Type: "image", FileKey: m[2]})
			}
		}
	}
	return strings.Join(parts, "```")
}

func replaceAll(re *regexp.Regexp, s string, fn func(groups []string) string) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(s[last:m[0]])
		g := make([]string, len(m)/2)
		for i := range g {
			if m[2*i] >= 0 {
				g[i] = s[m[2*i]:m[2*i+1]]
			}
		}
		b.WriteString(fn(g))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func escapeAttr(s string) string { return strings.ReplaceAll(s, `"`, "&quot;") }

func renderElement(el any, ctx *convertCtx, resources *[]Resource) string {
	e := obj(el)
	if e == nil {
		return ""
	}
	switch str(e.get("tag")) {
	case "text":
		return applyStyle(str(e.get("text")), e.get("style"))
	case "a":
		label := e.get("text")
		if label == nil {
			label = e.get("href")
		}
		if label == nil {
			label = ""
		}
		if truthy(e.get("href")) {
			return "[" + scalar(label) + "](" + scalar(e.get("href")) + ")"
		}
		return scalar(label)
	case "at":
		userID := str(e.get("user_id"))
		if userID == "all" || userID == "all_members" {
			return "@all"
		}
		if info := ctx.mentions.byOpenID[userID]; info != nil {
			return info.key
		}
		if str(e.get("user_name")) != "" {
			return "@" + str(e.get("user_name"))
		}
		return "@" + userID
	case "img":
		if key := str(e.get("image_key")); key != "" {
			*resources = append(*resources, Resource{Type: "image", FileKey: key})
			return "![image](" + key + ")"
		}
		return ""
	case "media":
		if key := str(e.get("file_key")); key != "" {
			*resources = append(*resources, Resource{Type: "file", FileKey: key})
			return `<file key="` + key + `"/>`
		}
		return ""
	case "code_block":
		return "\n```" + str(e.get("language")) + "\n" + str(e.get("text")) + "\n```\n"
	case "hr":
		return "\n---\n"
	case "md":
		return processMdText(str(e.get("text")), resources)
	default:
		return str(e.get("text"))
	}
}

func convertPost(raw any, ctx *convertCtx) (converted, error) {
	p := obj(safeParse(raw))
	if p == nil {
		return none, nil
	}
	attachments := topLevelAttachments(p)
	body := unwrapLocale(p)
	if body == nil && len(attachments) == 0 {
		return none, nil
	}
	v2 := list(body.get("content_v2"))
	paragraphs := v2
	if len(v2) == 0 {
		paragraphs = list(body.get("content"))
	}
	var resources []Resource
	var lines []string
	if truthy(body.get("title")) {
		lines = append(lines, "**"+firstNonEmpty(str(body.get("title")), scalar(body.get("title")))+"**", "")
	}
	for _, paragraph := range paragraphs {
		if _, ok := paragraph.([]any); !ok {
			continue
		}
		var line strings.Builder
		for _, el := range paragraph.([]any) {
			line.WriteString(renderElement(el, ctx, &resources))
		}
		lines = append(lines, line.String())
	}
	for _, att := range attachments {
		kind := "file"
		if att.isFolder {
			kind = "folder"
		}
		tag := "<" + kind + ` key="` + escapeAttr(att.fileKey) + `"`
		if att.fileName != nil && *att.fileName != "" {
			tag += ` name="` + escapeAttr(*att.fileName) + `"`
		}
		tag += "/>"
		lines = append(lines, tag)
		if !att.isFolder {
			resources = append(resources, Resource{Type: "file", FileKey: att.fileKey, FileName: att.fileName})
		}
	}
	content := strings.TrimSpace(strings.Join(lines, "\n"))
	if content == "" {
		return none, nil
	}
	return converted{content: content, resources: resources}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func walkCard(node any, out *[]string) {
	if node == nil {
		return
	}
	if children, ok := node.([]any); ok {
		for _, child := range children {
			walkCard(child, out)
		}
		return
	}
	n, ok := node.(*Obj)
	if !ok {
		return
	}
	tag := str(n.get("tag"))
	if tag == "plain_text" || tag == "lark_md" || tag == "markdown" {
		if s, ok := n.get("content").(string); ok {
			*out = append(*out, s)
		}
		return
	}
	if header := obj(n.get("header")); header != nil && truthy(header.get("title")) {
		walkCard(header.get("title"), out)
	}
	if truthy(n.get("text")) {
		walkCard(n.get("text"), out)
	}
	if tag == "button" && truthy(n.get("text")) {
		walkCard(n.get("text"), out)
	}
	if truthy(n.get("label")) {
		walkCard(n.get("label"), out)
	}
	if truthy(n.get("placeholder")) {
		walkCard(n.get("placeholder"), out)
	}
	for _, opt := range list(n.get("options")) {
		if o := obj(opt); o != nil {
			walkCard(o.get("text"), out)
		}
	}
	for _, key := range []string{"elements", "fields", "actions", "columns"} {
		for _, el := range list(n.get(key)) {
			walkCard(el, out)
		}
	}
	if truthy(n.get("body")) {
		walkCard(n.get("body"), out)
	}
}

func convertInteractive(raw any, _ *convertCtx) (converted, error) {
	p := obj(safeParse(raw))
	if p == nil {
		return converted{content: "[interactive card]"}, nil
	}
	var pieces []string
	walkCard(p, &pieces)
	seen := map[string]bool{}
	var out []string
	for _, piece := range pieces {
		key := strings.TrimSpace(piece)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, piece)
	}
	content := strings.Join(out, "\n")
	if content == "" {
		content = "[interactive card]"
	}
	return converted{content: content}, nil
}

const maxForwarded = 50

// A forward that lists itself among its own messages (garbage from the API) is cut off rather than followed
// for ever.
const maxForwardDepth = 20

// convertMergeForward: the messages a merged forward carries, fetched and printed as a tree under
// `<forwarded_messages>`.
func convertMergeForward(_ any, ctx *convertCtx) (converted, error) {
	if ctx.fetch == nil {
		return converted{content: "<forwarded_messages/>"}, nil
	}
	items, err := ctx.fetch(context.Background(), ctx.messageID)
	if err != nil {
		return converted{content: `<forwarded_messages status="fetch_failed"/>`}, nil
	}
	if len(items) == 0 {
		return converted{content: "<forwarded_messages/>"}, nil
	}
	truncated := len(items) > maxForwarded
	return formatSubTree(ctx.messageID, buildChildrenMap(items[:min(maxForwarded, len(items))], ctx.messageID), ctx, truncated, 0)
}

type childrenMap map[string][]*Obj

func buildChildrenMap(items []any, rootID string) childrenMap {
	m := childrenMap{}
	for _, it := range items {
		item := obj(it)
		if item == nil {
			continue
		}
		if str(item.get("message_id")) == rootID && !truthy(item.get("upper_message_id")) {
			continue
		}
		pid := str(item.get("upper_message_id"))
		if pid == "" {
			pid = rootID
		}
		m[pid] = append(m[pid], item)
	}
	for _, arr := range m {
		slices.SortStableFunc(arr, func(a, b *Obj) int {
			ka, _ := jsParseInt(a.get("create_time"))
			kb, _ := jsParseInt(b.get("create_time"))
			switch {
			case ka < kb:
				return -1
			case ka > kb:
				return 1
			}
			return 0
		})
	}
	return m
}

func formatSubTree(parentID string, m childrenMap, ctx *convertCtx, truncated bool, depth int) (converted, error) {
	var children []*Obj
	if depth < maxForwardDepth {
		children = m[parentID]
	}
	if len(children) == 0 {
		return converted{content: "<forwarded_messages/>"}, nil
	}
	var parts []string
	var resources []Resource
	for _, item := range children {
		sub, err := renderItem(item, m, ctx, depth+1)
		if err != nil {
			continue // one unreadable message leaves the others readable
		}
		if sub.content != "" {
			parts = append(parts, sub.content)
		}
		resources = append(resources, sub.resources...)
	}
	if len(parts) == 0 {
		return converted{content: "<forwarded_messages/>", resources: resources}, nil
	}
	content := "<forwarded_messages>\n" + strings.Join(parts, "\n")
	if truncated {
		content += "\n... (truncated)"
	}
	return converted{content: content + "\n</forwarded_messages>", resources: resources}, nil
}

func renderItem(item *Obj, m childrenMap, ctx *convertCtx, depth int) (converted, error) {
	msgType := str(item.get("msg_type"))
	if msgType == "" {
		msgType = "text"
	}
	senderID := "unknown"
	if s := obj(item.get("sender")); s != nil && str(s.get("id")) != "" {
		senderID = str(s.get("id"))
	}
	createMS, _ := jsParseInt(item.get("create_time"))
	timestamp := "unknown"
	if createMS > 0 {
		timestamp = formatRFC3339Beijing(createMS)
	}
	var out converted
	if msgType == "merge_forward" {
		nested, err := formatSubTree(str(item.get("message_id")), m, ctx, false, depth)
		if err != nil {
			return out, err
		}
		out = nested
	} else {
		raw := any("{}")
		if body := obj(item.get("body")); body != nil && body.get("content") != nil {
			raw = body.get("content")
		}
		out, _ = dispatchConvert(raw, msgType, ctx)
	}
	return converted{content: "[" + timestamp + "] " + senderID + ":\n" + indentLines(out.content, "    "), resources: out.resources}, nil
}

func calendarLines(raw any) string {
	parsed := obj(safeParse(raw))
	if parsed == nil {
		return "[calendar event]"
	}
	var lines []string
	if truthy(parsed.get("summary")) {
		lines = append(lines, "📅 "+str(parsed.get("summary")))
	}
	start, hasStart := millisToDatetime(parsed.get("start_time"))
	end, hasEnd := millisToDatetime(parsed.get("end_time"))
	switch {
	case hasStart && hasEnd:
		lines = append(lines, "🕙 "+start+" ~ "+end)
	case hasStart:
		lines = append(lines, "🕙 "+start)
	}
	if len(lines) == 0 {
		return "[calendar event]"
	}
	return strings.Join(lines, "\n")
}

func convertVideo(raw any) (converted, error) {
	parsed := obj(safeParse(raw))
	key := str(parsed.get("file_key"))
	if key == "" {
		return converted{content: "[video]"}, nil
	}
	var fileName *string
	if s, ok := parsed.get("file_name").(string); ok {
		fileName = &s
	}
	dur, _ := formatDuration(parsed.get("duration"))
	content := `<video key="` + key + `"`
	if fileName != nil {
		content += ` name="` + escapeAttr(*fileName) + `"`
	}
	if dur != "" {
		content += ` duration="` + dur + `"`
	}
	cover := str(parsed.get("image_key"))
	return converted{content: content + "/>", resources: []Resource{{Type: "video", FileKey: key, FileName: fileName, DurationMS: parsed.get("duration"), CoverImageKey: cover}}}, nil
}

func convertUnknown(raw any) (converted, error) {
	parsed := obj(safeParse(raw))
	if parsed != nil {
		if text, ok := parsed.get("text").(string); ok {
			return converted{content: text}, nil
		}
	}
	return converted{content: "[unsupported message]"}, nil
}

func static(content string) converter {
	return func(any, *convertCtx) (converted, error) { return converted{content: content}, nil }
}

type converter func(raw any, ctx *convertCtx) (converted, error)

var converters map[string]converter

func init() {
	converters = map[string]converter{
		"text": func(raw any, _ *convertCtx) (converted, error) {
			return converted{content: str(obj(safeParse(raw)).get("text"))}, nil
		},
		"post": convertPost,
		"image": func(raw any, _ *convertCtx) (converted, error) {
			key := str(obj(safeParse(raw)).get("image_key"))
			if key == "" {
				return converted{content: "[image]"}, nil
			}
			return converted{content: "![image](" + key + ")", resources: []Resource{{Type: "image", FileKey: key}}}, nil
		},
		"file": func(raw any, _ *convertCtx) (converted, error) {
			parsed := obj(safeParse(raw))
			key := str(parsed.get("file_key"))
			if key == "" {
				return converted{content: "[file]"}, nil
			}
			var fileName *string
			if s, ok := parsed.get("file_name").(string); ok {
				fileName = &s
			}
			content := `<file key="` + key + `"`
			if fileName != nil {
				content += ` name="` + escapeAttr(*fileName) + `"`
			}
			return converted{content: content + "/>", resources: []Resource{{Type: "file", FileKey: key, FileName: fileName}}}, nil
		},
		"audio": func(raw any, _ *convertCtx) (converted, error) {
			parsed := obj(safeParse(raw))
			key := str(parsed.get("file_key"))
			if key == "" {
				return converted{content: "[audio]"}, nil
			}
			duration := parsed.get("duration")
			dur, _ := formatDuration(duration)
			content := `<audio key="` + key + `"`
			if dur != "" {
				content += ` duration="` + dur + `"`
			}
			return converted{content: content + "/>", resources: []Resource{{Type: "audio", FileKey: key, DurationMS: duration}}}, nil
		},
		"video": func(raw any, _ *convertCtx) (converted, error) { return convertVideo(raw) },
		"media": func(raw any, _ *convertCtx) (converted, error) { return convertVideo(raw) },
		"sticker": func(raw any, _ *convertCtx) (converted, error) {
			key := str(obj(safeParse(raw)).get("file_key"))
			if key == "" {
				return converted{content: "[sticker]"}, nil
			}
			return converted{content: `<sticker key="` + key + `"/>`, resources: []Resource{{Type: "sticker", FileKey: key}}}, nil
		},
		"interactive":   convertInteractive,
		"merge_forward": convertMergeForward,
		"share_chat": func(raw any, _ *convertCtx) (converted, error) {
			return converted{content: `<group_card id="` + str(obj(safeParse(raw)).get("chat_id")) + `"/>`}, nil
		},
		"share_user": func(raw any, _ *convertCtx) (converted, error) {
			return converted{content: `<contact_card id="` + str(obj(safeParse(raw)).get("user_id")) + `"/>`}, nil
		},
		"location": convertLocation,
		"system":   convertSystem,
		"vote":     convertVote,
		"todo":     convertTodo,
		"calendar": func(raw any, _ *convertCtx) (converted, error) {
			return converted{content: "<calendar_invite>\n" + calendarLines(raw) + "\n</calendar_invite>"}, nil
		},
		"general_calendar": func(raw any, _ *convertCtx) (converted, error) {
			return converted{content: "<calendar>\n" + calendarLines(raw) + "\n</calendar>"}, nil
		},
		"share_calendar_event": func(raw any, _ *convertCtx) (converted, error) {
			return converted{content: "<calendar_share>\n" + calendarLines(raw) + "\n</calendar_share>"}, nil
		},
		"folder": func(raw any, _ *convertCtx) (converted, error) {
			parsed := obj(safeParse(raw))
			key := str(parsed.get("file_key"))
			if key == "" {
				return converted{content: "[folder]"}, nil
			}
			content := `<folder key="` + key + `"`
			if truthy(parsed.get("file_name")) {
				content += ` name="` + escapeAttr(scalar(parsed.get("file_name"))) + `"`
			}
			return converted{content: content + "/>"}, nil
		},
		"hongbao": func(raw any, _ *convertCtx) (converted, error) {
			content := "<hongbao"
			if parsed := obj(safeParse(raw)); parsed != nil && truthy(parsed.get("text")) {
				content += ` text="` + escapeAttr(scalar(parsed.get("text"))) + `"`
			}
			return converted{content: content + "/>"}, nil
		},
		"video_chat": func(raw any, _ *convertCtx) (converted, error) {
			parsed := obj(safeParse(raw))
			if parsed == nil {
				return converted{content: "<meeting>\n[video chat]\n</meeting>"}, nil
			}
			var lines []string
			if truthy(parsed.get("topic")) {
				lines = append(lines, "📹 "+str(parsed.get("topic")))
			}
			if truthy(parsed.get("meet_number")) {
				lines = append(lines, "🔢 "+str(parsed.get("meet_number")))
			}
			if start, ok := millisToDatetime(parsed.get("start_time")); ok {
				lines = append(lines, "🕙 "+start)
			}
			if len(lines) == 0 {
				lines = []string{"[video chat]"}
			}
			return converted{content: "<meeting>\n" + strings.Join(lines, "\n") + "\n</meeting>"}, nil
		},
	}
}

func convertLocation(raw any, _ *convertCtx) (converted, error) {
	parsed := obj(safeParse(raw))
	content := "<location"
	if truthy(parsed.get("name")) {
		content += ` name="` + escapeAttr(scalar(parsed.get("name"))) + `"`
	}
	if truthy(parsed.get("latitude")) && truthy(parsed.get("longitude")) {
		content += ` coords="lat:` + scalar(parsed.get("latitude")) + `,lng:` + scalar(parsed.get("longitude")) + `"`
	}
	return converted{content: content + "/>"}, nil
}

var templateVar = regexp.MustCompile(`\{([a-z_]+)\}`)

func convertSystem(raw any, _ *convertCtx) (converted, error) {
	parsed := obj(safeParse(raw))
	if !truthy(parsed.get("template")) {
		return converted{content: "[system message]"}, nil
	}
	text := replaceAll(templateVar, str(parsed.get("template")), func(g []string) string {
		val := parsed.get(g[1])
		if items, ok := val.([]any); ok {
			var parts []string
			for _, item := range items {
				parts = append(parts, scalar(item))
			}
			return strings.Join(parts, ", ")
		}
		if s, ok := val.(string); ok {
			return s
		}
		if val == nil {
			return ""
		}
		return "{" + g[1] + "}"
	})
	text = strings.TrimSpace(text)
	if text == "" {
		text = "[system message]"
	}
	return converted{content: text}, nil
}

func convertVote(raw any, _ *convertCtx) (converted, error) {
	parsed := obj(safeParse(raw))
	if parsed == nil || (!truthy(parsed.get("topic")) && len(list(parsed.get("options"))) == 0) {
		return converted{content: "<vote>\n[vote]\n</vote>"}, nil
	}
	var lines []string
	if truthy(parsed.get("topic")) {
		lines = append(lines, str(parsed.get("topic")))
	}
	for _, opt := range list(parsed.get("options")) {
		lines = append(lines, "• "+scalar(opt))
	}
	return converted{content: "<vote>\n" + strings.Join(lines, "\n") + "\n</vote>"}, nil
}

func convertTodo(raw any, _ *convertCtx) (converted, error) {
	parsed := obj(safeParse(raw))
	summary := obj(parsed.get("summary"))
	if summary == nil {
		return converted{content: "<todo>\n[todo]\n</todo>"}, nil
	}
	var lines []string
	if truthy(summary.get("title")) {
		lines = append(lines, str(summary.get("title")))
	}
	var body []string
	for _, paragraph := range list(summary.get("content")) {
		if _, ok := paragraph.([]any); !ok {
			continue
		}
		var parts []string
		for _, el := range paragraph.([]any) {
			e := obj(el)
			if e != nil && str(e.get("tag")) == "text" && truthy(e.get("text")) {
				parts = append(parts, str(e.get("text")))
			} else if e != nil && str(e.get("tag")) == "a" && truthy(e.get("text")) {
				parts = append(parts, str(e.get("text")))
			}
		}
		if len(parts) > 0 {
			body = append(body, strings.Join(parts, ""))
		}
	}
	if len(body) > 0 {
		lines = append(lines, strings.Join(body, "\n"))
	}
	if due, ok := millisToDatetime(parsed.get("due_time")); ok {
		lines = append(lines, "Due: "+due)
	}
	if len(lines) == 0 {
		lines = []string{"[todo]"}
	}
	return converted{content: "<todo>\n" + strings.Join(lines, "\n") + "\n</todo>"}, nil
}

// dispatchConvert: the converter for the type, or the unknown one; a converter that fails gives the unknown
// one's answer.
func dispatchConvert(raw any, messageType any, ctx *convertCtx) (converted, error) {
	convert := converters[str(messageType)]
	if convert == nil {
		return convertUnknown(raw)
	}
	out, err := convert(raw, ctx)
	if err != nil {
		return convertUnknown(raw)
	}
	return out, nil
}

// ToInboundMessage reads the event the long connection delivers (`im.message.receive_v1`, event schema 2.0:
// `{ header, event }`, or flattened: the header's fields and the event's body on one level). The bot's own
// messages are dropped. Nil for anything that is not such a message or cannot be read.
func ToInboundMessage(event any, opts InboundOptions) (*InboundMessage, error) {
	root := obj(event)
	if root == nil {
		root = newObj()
	}
	flat := root
	if header := obj(root.get("header")); header != nil {
		flat = newObj()
		for _, k := range header.Keys() {
			flat.set(k, header.get(k))
		}
		if ev := obj(root.get("event")); ev != nil {
			for _, k := range ev.Keys() {
				flat.set(k, ev.get(k))
			}
		}
	}
	if str(flat.get("event_type")) != "im.message.receive_v1" {
		return nil, nil
	}
	msg := obj(flat.get("message"))
	if msg == nil || str(msg.get("message_id")) == "" {
		return nil, nil
	}
	sender := obj(flat.get("sender"))
	var senderOpenID string
	if sender != nil {
		if sid := obj(sender.get("sender_id")); sid != nil {
			senderOpenID = str(sid.get("open_id"))
		}
	}
	if sender == nil || obj(sender.get("sender_id")) == nil {
		return nil, nil
	}
	if opts.BotOpenID != "" && senderOpenID == opts.BotOpenID {
		return nil, nil
	}
	m := extractMentions(msg.get("mentions"), opts.BotOpenID)
	if m == nil {
		return nil, nil
	}
	ctx := &convertCtx{messageID: str(msg.get("message_id")), mentions: m, fetch: opts.FetchSubMessages}
	out, err := dispatchConvert(msg.get("content"), msg.get("message_type"), ctx)
	if err != nil {
		return nil, err
	}
	var downloadable []Resource
	for _, r := range out.resources {
		if (r.Type == "image" || r.Type == "file") && r.FileKey != "" {
			downloadable = append(downloadable, r)
		}
	}
	in := &InboundMessage{
		ChatID:     jsString(msg.get("chat_id")),
		MessageID:  str(msg.get("message_id")),
		ReplyTo:    firstNonEmpty(str(msg.get("root_id")), str(msg.get("message_id"))),
		Text:       stripResourcePlaceholders(resolveMentions(out.content, m)),
		AuthorIsMe: false,
	}
	if len(downloadable) > 0 {
		in.Resources = downloadable
	}
	in.Mentions = []any{}
	for _, info := range m.named {
		o := newObj()
		if info.hasID {
			o.set("openId", info.openID)
		}
		if info.name != nil {
			o.set("name", info.name)
		}
		in.Mentions = append(in.Mentions, o)
	}
	return in, nil
}

func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return "undefined"
	case string:
		return x
	case float64:
		return jsNumber(x)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

var (
	imagePlaceholder = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	tagPlaceholder   = regexp.MustCompile(`<(?:file|audio|video|img|media)[^>]*/>`)
	multiSpace       = regexp.MustCompile(jsSpace + `{2,}`)
)

// StripResourcePlaceholders: the placeholders for resources (`![image](key)`, `<file key=… name=…/>`) go.
func stripResourcePlaceholders(text string) string {
	text = imagePlaceholder.ReplaceAllString(text, "")
	text = tagPlaceholder.ReplaceAllString(text, "")
	return strings.TrimSpace(multiSpace.ReplaceAllString(text, " "))
}

// PostMessageContent: a text reply is a rich-text message of one markdown element.
func PostMessageContent(text string) string {
	return Stringify(newObj2("zh_cn", newObj2("title", "", "content", []any{[]any{newObj2("tag", "md", "text", text)}})))
}

func newObj2(kv ...any) *Obj {
	o := newObj()
	for i := 0; i+1 < len(kv); i += 2 {
		o.set(kv[i].(string), kv[i+1])
	}
	return o
}

// CardSpec is a transport-neutral card description; CardMessage renders it for Feishu, the dry-run console
// as text.
type CardSpec struct {
	Title      string   `json:"title,omitempty"`
	Paragraphs []string `json:"paragraphs"`
	Code       *string  `json:"code,omitempty"`
	Footer     string   `json:"footer,omitempty"`
}

type OutboundMessage struct {
	MsgType string `json:"msg_type"`
	Content string `json:"content"`
}

// CardMessage: a card of markdown elements under a plain-text title; a card with nothing to show goes as a
// text line instead.
func CardMessage(spec CardSpec) OutboundMessage {
	var elements []any
	for _, p := range spec.Paragraphs {
		if p != "" {
			elements = append(elements, p)
		}
	}
	if spec.Code != nil {
		elements = append(elements, "```\n"+*spec.Code+"\n```")
	}
	if spec.Footer != "" {
		elements = append(elements, spec.Footer)
	}
	title := ""
	if spec.Title != "" {
		title = "*" + spec.Title + "*"
	}
	if len(elements) == 0 {
		return OutboundMessage{MsgType: "post", Content: PostMessageContent(title)}
	}
	var summaryParts []string
	if spec.Title != "" {
		summaryParts = append(summaryParts, title)
	}
	summaryParts = append(summaryParts, spec.Paragraphs...)
	if spec.Code != nil {
		summaryParts = append(summaryParts, "```\n"+*spec.Code+"\n```")
	}
	if spec.Footer != "" {
		summaryParts = append(summaryParts, spec.Footer)
	}
	var body []any
	for _, e := range elements {
		body = append(body, newObj2("tag", "markdown", "content", e))
	}
	card := newObj2("schema", "2.0", "config", newObj2("update_multi", true, "summary", newObj2("content", strings.Join(summaryParts, "\n"))), "body", newObj2("elements", body))
	if spec.Title != "" {
		card.set("header", newObj2("title", newObj2("tag", "plain_text", "content", spec.Title)))
	}
	return OutboundMessage{MsgType: "interactive", Content: Stringify(card)}
}
