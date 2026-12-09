// Package config reads and writes ~/.config/rex-lark/config.json, falling back field by field.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Domain is whose Feishu the bridge talks to: the international one is "lark".
type Domain string

const (
	Feishu Domain = "feishu"
	Lark   Domain = "lark"
)

// AllStates a card can be asked for; "working" is never a card.
var AllStates = []string{"blocked", "error", "done"}

type Config struct {
	HostLabel                string   `json:"hostLabel"`
	Domain                   Domain   `json:"domain"`
	NotifyStates             []string `json:"notifyStates"`
	NotifyBlockClosed        bool     `json:"notifyBlockClosed"`
	InboundPrefix            string   `json:"inboundPrefix"`
	InboundTemplate          string   `json:"inboundTemplate"`
	SubmitDelayMS            int64    `json:"submitDelayMs"`
	SubmitVerifyMS           int64    `json:"submitVerifyMs"`
	DoneSuppressAfterReplyMS int64    `json:"doneSuppressAfterReplyMs"`
	RemoteTurnWindowMS       int64    `json:"remoteTurnWindowMs"`
	InboxMaxBytes            int64    `json:"inboxMaxBytes"`
	MonitorBroadcast         bool     `json:"monitorBroadcast"`
	MonitorAwayText          string   `json:"monitorAwayText"`
	RexBin                   *string  `json:"rexBin"`
	DebounceMS               int64    `json:"debounceMs"`
	BlockedHoldMS            int64    `json:"blockedHoldMs"`
	TailLines                int64    `json:"tailLines"`
	MaxLines                 int64    `json:"maxLines"`
	MaxChars                 int64    `json:"maxChars"`
}

func Defaults() Config {
	host, _ := os.Hostname()
	return Config{
		HostLabel:                strings.TrimSuffix(host, ".local"),
		Domain:                   Feishu,
		NotifyStates:             []string{"blocked", "done"},
		NotifyBlockClosed:        true,
		InboundPrefix:            "【rex-lark 飞书投递】",
		InboundTemplate:          "{prefix}（默认用 rex-lark reply 回复）{text}",
		SubmitDelayMS:            1200,
		SubmitVerifyMS:           2500,
		DoneSuppressAfterReplyMS: 60_000,
		RemoteTurnWindowMS:       60_000,
		InboxMaxBytes:            200 * 1024 * 1024,
		MonitorBroadcast:         true,
		MonitorAwayText:          "【rex-lark 系统提示】用户已离开（monitor on），无需回复这条。之后每轮结束用 rex-lark reply 把结果摘要发到本群；需要用户决定的事也发飞书。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要。",
		DebounceMS:               800,
		BlockedHoldMS:            30_000,
		TailLines:                30,
		MaxLines:                 40,
		MaxChars:                 1200,
	}
}

func Dir() string {
	if home := os.Getenv("REX_LARK_HOME"); home != "" {
		return home
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = ""
	}
	return filepath.Join(home, ".config", "rex-lark")
}

func Path() string      { return filepath.Join(Dir(), "config.json") }
func DBPath() string    { return filepath.Join(Dir(), "state.db") }
func SockPath() string  { return filepath.Join(Dir(), "bridge.sock") }
func InboxDir() string  { return filepath.Join(Dir(), "inbox") }
func LogPath() string   { return filepath.Join(Dir(), "launchd.log") }
func EnvShPath() string { return filepath.Join(Dir(), "env.sh") }
func WrapperPath() string {
	return filepath.Join(Dir(), "launchd.sh")
}

// LoadFrom reads `dir`/config.json; a field of the wrong kind takes its default, as one left out does.
func LoadFrom(dir string) (Config, error) {
	def := Defaults()
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	var top any
	if err := json.Unmarshal(data, &top); err != nil {
		return def, fmt.Errorf("config.json 读不出来: %w", err)
	}
	if top == nil {
		return def, errors.New("config.json 读不出来: 顶层必须是对象")
	}
	raw, _ := top.(map[string]any)
	return merge(def, raw), nil
}

func Load() (Config, error) { return LoadFrom(Dir()) }

func merge(def Config, raw map[string]any) Config {
	c := def
	if s, ok := raw["hostLabel"].(string); ok && s != "" {
		c.HostLabel = s
	}
	if raw["domain"] == "lark" {
		c.Domain = Lark
	} else {
		c.Domain = Feishu
	}
	if list, ok := raw["notifyStates"].([]any); ok {
		var states []string
		for _, v := range list {
			if s, ok := v.(string); ok && contains(AllStates, s) {
				states = append(states, s)
			}
		}
		c.NotifyStates = states
	}
	if b, ok := raw["notifyBlockClosed"].(bool); ok {
		c.NotifyBlockClosed = b
	}
	if s, ok := raw["inboundPrefix"].(string); ok {
		c.InboundPrefix = s
	}
	if s, ok := raw["inboundTemplate"].(string); ok && strings.Contains(s, "{text}") {
		c.InboundTemplate = s
	}
	c.SubmitDelayMS = num(raw["submitDelayMs"], def.SubmitDelayMS)
	c.SubmitVerifyMS = num(raw["submitVerifyMs"], def.SubmitVerifyMS)
	c.DoneSuppressAfterReplyMS = num(raw["doneSuppressAfterReplyMs"], def.DoneSuppressAfterReplyMS)
	c.RemoteTurnWindowMS = num(raw["remoteTurnWindowMs"], def.RemoteTurnWindowMS)
	c.InboxMaxBytes = num(raw["inboxMaxBytes"], def.InboxMaxBytes)
	if b, ok := raw["monitorBroadcast"].(bool); ok {
		c.MonitorBroadcast = b
	}
	if s, ok := raw["monitorAwayText"].(string); ok {
		c.MonitorAwayText = s
	}
	c.RexBin = nil
	if s, ok := raw["rexBin"].(string); ok && s != "" {
		c.RexBin = &s
	}
	c.DebounceMS = num(raw["debounceMs"], def.DebounceMS)
	c.BlockedHoldMS = num(raw["blockedHoldMs"], def.BlockedHoldMS)
	c.TailLines = num(raw["tailLines"], def.TailLines)
	c.MaxLines = num(raw["maxLines"], def.MaxLines)
	c.MaxChars = num(raw["maxChars"], def.MaxChars)
	return c
}

func num(v any, fallback int64) int64 {
	f, ok := v.(float64)
	if !ok {
		return fallback
	}
	if f >= float64(1<<62) {
		return 1 << 62
	}
	if f <= float64(-1<<62) {
		return -1 << 62
	}
	return int64(f)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// SaveIn writes the config with `mutate` applied, owner-only, in the layout the Bun version wrote.
func SaveIn(dir string, mutate func(*Config)) (Config, error) {
	next, err := LoadFrom(dir)
	if err != nil {
		return next, err
	}
	mutate(&next)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return next, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(&next); err != nil {
		return next, err
	}
	return next, os.WriteFile(filepath.Join(dir, "config.json"), buf.Bytes(), 0o600)
}

func Save(mutate func(*Config)) (Config, error) { return SaveIn(Dir(), mutate) }

// Credentials of the default identity; they only ever come from the environment.
type Credentials struct {
	AppID     string `json:"appId"`
	AppSecret string `json:"appSecret"`
}

func ReadCredentials(getenv func(string) string) (Credentials, bool) {
	c := Credentials{AppID: getenv("LARK_APP_ID"), AppSecret: getenv("LARK_APP_SECRET")}
	if c.AppID != "" && c.AppSecret != "" {
		return c, true
	}
	return Credentials{}, false
}
