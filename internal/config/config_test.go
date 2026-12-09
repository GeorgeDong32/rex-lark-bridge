package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestConfig(t *testing.T) {
	t.Run("Given no config.json / When loaded / Then every default, the host named after the machine", func(t *testing.T) {
		dir := t.TempDir()
		c, err := LoadFrom(dir)
		if err != nil {
			t.Fatal(err)
		}
		host, _ := os.Hostname()
		if c.HostLabel != strings.TrimSuffix(host, ".local") || c.Domain != Feishu || c.RexBin != nil {
			t.Fatalf("defaults not kept: %+v", c)
		}
		if !reflect.DeepEqual(c.NotifyStates, []string{"blocked", "done"}) {
			t.Fatalf("notifyStates: %v", c.NotifyStates)
		}
	})
	t.Run("Given a field of the wrong kind or no value / When loaded / Then that field keeps its default and the others are read", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, `{"domain":"lark","submitDelayMs":"soon","inboxMaxBytes":null,"notifyBlockClosed":"yes","notifyStates":"all","inboundTemplate":"no placeholder","rexBin":"","hostLabel":"","monitorAwayText":"","inboundPrefix":""}`)
		c, err := LoadFrom(dir)
		if err != nil {
			t.Fatal(err)
		}
		def := Defaults()
		switch {
		case c.Domain != Lark:
			t.Fatal("domain lark not read")
		case c.SubmitDelayMS != def.SubmitDelayMS, c.InboxMaxBytes != def.InboxMaxBytes, !c.NotifyBlockClosed:
			t.Fatal("a wrongly typed number or boolean did not fall back")
		case !reflect.DeepEqual(c.NotifyStates, def.NotifyStates):
			t.Fatalf("a non-list notifyStates must fall back: %v", c.NotifyStates)
		case c.InboundTemplate != def.InboundTemplate:
			t.Fatal("a template without {text} must fall back")
		case c.RexBin != nil:
			t.Fatal("an empty rexBin is no rexBin")
		case c.HostLabel != def.HostLabel:
			t.Fatal("an empty hostLabel falls back to the machine's name")
		case c.MonitorAwayText != "", c.InboundPrefix != "":
			t.Fatal("empty strings are values: only missing or wrongly typed fields fall back")
		}
	})
	t.Run("Given notifyStates naming states that are no cards / When loaded / Then those go and the rest keep their order and repeats", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, `{"notifyStates":["done","bogus",3,"blocked","blocked"]}`)
		c, _ := LoadFrom(dir)
		if !reflect.DeepEqual(c.NotifyStates, []string{"done", "blocked", "blocked"}) {
			t.Fatalf("%v", c.NotifyStates)
		}
		write(t, dir, `{"notifyStates":[]}`)
		if c, _ = LoadFrom(dir); len(c.NotifyStates) != 0 {
			t.Fatal("an empty list is a choice, not a fallback")
		}
	})
	t.Run("Given a config.json that is not JSON or not an object / When loaded / Then an error, nothing guessed", func(t *testing.T) {
		for _, body := range []string{`{`, `null`} {
			dir := t.TempDir()
			write(t, dir, body)
			if _, err := LoadFrom(dir); err == nil {
				t.Fatalf("%q must not load", body)
			}
		}
	})
	t.Run("Given a file the Bun version saved / When saved again / Then the bytes are the Bun version's", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "made", "by", "save")
		rex := "/opt/rex/bin/rex"
		if _, err := SaveIn(dir, func(c *Config) { c.RexBin, c.HostLabel = &rex, "mini" }); err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"hostLabel\": \"mini\",\n  \"domain\": \"feishu\",\n  \"notifyStates\": [\n    \"blocked\",\n    \"done\"\n  ],\n  \"notifyBlockClosed\": true,\n" +
			"  \"inboundPrefix\": \"【rex-lark 飞书投递】\",\n  \"inboundTemplate\": \"{prefix}（默认用 rex-lark reply 回复）{text}\",\n  \"submitDelayMs\": 1200,\n  \"submitVerifyMs\": 2500,\n" +
			"  \"doneSuppressAfterReplyMs\": 60000,\n  \"remoteTurnWindowMs\": 60000,\n  \"inboxMaxBytes\": 209715200,\n  \"monitorBroadcast\": true,\n" +
			"  \"monitorAwayText\": \"【rex-lark 系统提示】用户已离开（monitor on），无需回复这条。之后每轮结束用 rex-lark reply 把结果摘要发到本群；需要用户决定的事也发飞书。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要。\",\n" +
			"  \"rexBin\": \"/opt/rex/bin/rex\",\n  \"debounceMs\": 800,\n  \"blockedHoldMs\": 30000,\n  \"tailLines\": 30,\n  \"maxLines\": 40,\n  \"maxChars\": 1200\n}\n"
		got, err := os.ReadFile(filepath.Join(dir, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("saved:\n%s", got)
		}
		info, _ := os.Stat(filepath.Join(dir, "config.json"))
		dirInfo, _ := os.Stat(dir)
		if info.Mode().Perm() != 0o600 || dirInfo.Mode().Perm()&0o077 != 0 {
			t.Fatalf("modes: file %o, dir %o", info.Mode().Perm(), dirInfo.Mode().Perm())
		}
	})
	t.Run("Given values the Bun version kept as they were / When saved / Then the same file, except that a fraction of a millisecond is not a time", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, `{"domain":"lark","submitDelayMs":0.5,"notifyStates":["done","bogus",3,"blocked","blocked"],"rexBin":"","inboundTemplate":"no placeholder","monitorAwayText":"","hostLabel":""}`)
		c, err := SaveIn(dir, func(c *Config) { c.HostLabel = "air" })
		if err != nil {
			t.Fatal(err)
		}
		if c.Domain != Lark || c.RexBin != nil || c.MonitorAwayText != "" || c.SubmitDelayMS != 0 {
			t.Fatalf("%+v", c)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "config.json"))
		for _, want := range []string{`"hostLabel": "air"`, `"domain": "lark"`, "\"notifyStates\": [\n    \"done\",\n    \"blocked\",\n    \"blocked\"\n  ]", `"rexBin": null`} {
			if !strings.Contains(string(got), want) {
				t.Fatalf("missing %s in:\n%s", want, got)
			}
		}
	})
}

func write(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
