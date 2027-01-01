package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
)

// What the running bridge serves on its Unix socket and what the CLI sends: routes and shapes live here
// once, so the server and the client cannot drift apart.

const (
	RouteStatus       = "/v1/status"
	RoutePendingReply = "/v1/pending-reply"
	RouteSend         = "/v1/send"
	RouteMonitor      = "/v1/monitor"
	// RouteInbound is `rex-lark listen`: a long-lived response of newline-delimited frames for stream bindings.
	RouteInbound = "/v1/inbound"
	// RouteUnbind is `rex-lark bindings rm` with the bridge up: the same path as the chat's `unbind`.
	RouteUnbind = "/v1/unbind"
)

// SendRequest is `rex-lark reply | notify [--file]` as the CLI hands it over: a target and its content.
type SendRequest struct {
	PendingID string   `json:"pendingId,omitempty"`
	BlockID   string   `json:"blockId,omitempty"`
	To        string   `json:"to,omitempty"`
	ChatID    string   `json:"chatId,omitempty"`
	Profile   string   `json:"profile,omitempty"`
	Kind      string   `json:"kind"`
	Text      string   `json:"text"`
	Files     []string `json:"files,omitempty"`
}

func (r SendRequest) target() SendTarget {
	return SendTarget{PendingID: r.PendingID, BlockID: r.BlockID, To: r.To, ChatID: r.ChatID, Profile: r.Profile}
}

// ParseSendRequest: the socket's JSON as a `SendRequest`, or the reason it is not one; the only place the
// shape is checked.
func ParseSendRequest(body []byte) (SendRequest, string) {
	refuse := func(reason string) (SendRequest, string) { return SendRequest{}, reason }
	var b map[string]json.RawMessage
	if err := json.Unmarshal(body, &b); err != nil {
		return refuse("text required")
	}
	member := func(key string) (string, bool, bool) { // value, is a string, present
		raw, present := b[key]
		if !present {
			return "", false, false
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || string(raw) == "null" {
			return "", false, true
		}
		return s, true, true
	}
	text, isText, _ := member("text")
	if !isText {
		return refuse("text required")
	}
	files := []string{}
	filesArePaths := true
	if raw, present := b["files"]; present && isArray(raw) {
		if json.Unmarshal(raw, &files) != nil {
			filesArePaths = false
		}
	}
	chatID, isChat, _ := member("chatId")
	byChat := isChat && len(chatID) > 0 && len(chatID) <= 128
	blockID, isBlock, _ := member("blockId")
	byBlock := isBlock && len(blockID) > 0
	if byChat == byBlock {
		return refuse("exactly one of blockId or chatId required")
	}
	profile, isProfile, hasProfile := member("profile")
	if byChat && hasProfile && (!isProfile || len(profile) > 64) {
		return refuse("profile: at most 64 characters")
	}
	if !byChat {
		profile = ""
	}
	_, _, hasTo := member("to")
	if byChat && hasTo {
		return refuse("to is for a tab with several channels; a stream binding has one")
	}
	if text == "" && len(files) == 0 {
		return refuse("text or files required")
	}
	if len(files) > MaxAgentFiles || !filesArePaths {
		return refuse(fmt.Sprintf("files: at most %d paths", MaxAgentFiles))
	}
	to := ""
	if hasTo {
		var isTo bool
		if to, isTo, _ = member("to"); !isTo || len(to) > 128 {
			return refuse("to: a chat id or home, at most 128 characters")
		}
	}
	kind := "reply"
	if k, isKind, _ := member("kind"); isKind && k == "notify" {
		kind = "notify"
	}
	pending, valid, provided := member("pendingId")
	if provided && (!valid || pending == "" || len(pending) > 256 || !byChat || kind != "reply" || len(files) > 0) {
		return refuse("pendingId requires a stream text reply")
	}
	return SendRequest{PendingID: pending, BlockID: blockID, To: to, ChatID: chatID, Profile: profile, Kind: kind, Text: text, Files: files}, ""
}

func isArray(raw json.RawMessage) bool {
	for _, c := range raw {
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			continue
		}
		return c == '['
	}
	return false
}

// SendRequestJSON is the client's encoding of a send.
func SendRequestJSON(kind, text string, target SendTarget, files []string) []byte {
	req := SendRequest{BlockID: target.BlockID, To: target.To, ChatID: target.ChatID, Profile: target.Profile, Kind: kind, Text: text, Files: files}
	return mustJSON(req)
}

type ProfileIdentity struct {
	Name    string  `json:"name"`
	BotName *string `json:"botName,omitempty"`
}

// StatusResponse is served on GET status: whether a bridge owns the socket, and which.
type StatusResponse struct {
	OK         bool              `json:"ok"`
	PID        int               `json:"pid"`
	StartedAt  string            `json:"startedAt"`
	Bindings   int               `json:"bindings"`
	BotName    *string           `json:"botName,omitempty"`
	Profiles   []ProfileIdentity `json:"profiles,omitempty"`
	Streams    []StreamStatus    `json:"streams,omitempty"`
	ChatLabels map[string]string `json:"chatLabels,omitempty"`
	// What the bridge knows of itself: its memory, whether the Rex event stream is up, each Feishu connection.
	RSSBytes           *int64                          `json:"rssBytes,omitempty"`
	RexEventsConnected *bool                           `json:"rexEventsConnected,omitempty"`
	Health             map[string]lark.TransportHealth `json:"health,omitempty"`
}

// CurrentRSS is the process's resident set in bytes, as `ps` counts it: `runtime` knows the heap, not what
// the kernel keeps resident.
func CurrentRSS() int64 {
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("ps", "o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		if err != nil {
			return 0
		}
		kb, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}
	pages, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return 0
	}
	return pages * int64(os.Getpagesize())
}
