package profiles

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "profiles.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func env(kv ...string) func(string) string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(k string) string { return m[k] }
}

func TestProfiles(t *testing.T) {
	t.Run("Given no profiles.json / When loaded / Then only `rex` when the environment carries both of its credentials", func(t *testing.T) {
		dir := t.TempDir()
		if names, _ := Stored(dir); len(names) != 0 {
			t.Fatalf("stored: %v", names)
		}
		p, err := Load(dir, env("LARK_APP_ID", "cli_a", "LARK_APP_SECRET", "s"))
		if err != nil || !reflect.DeepEqual(p.Names, []string{"rex"}) {
			t.Fatalf("%v %v", p.Names, err)
		}
		p, _ = Load(dir, env("LARK_APP_ID", "cli_a"))
		if len(p.Names) != 0 {
			t.Fatal("half a credential is no identity")
		}
	})
	t.Run("Given stored profiles, some unusable / When loaded / Then `rex` first, then the usable ones in the file's order", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, `{"profiles":{"zeta":{"appId":"cli_z","appSecret":"z"},"Bad-Name":{"appId":"x","appSecret":"y"},"rex":{"appId":"x","appSecret":"y"},"half":{"appId":"cli_h"},"alpha":{"appId":"cli_a","appSecret":"a"}}}`)
		p, err := Load(dir, env("LARK_APP_ID", "cli_a", "LARK_APP_SECRET", "s"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(p.Names, []string{"rex", "zeta", "alpha"}) {
			t.Fatalf("%v", p.Names)
		}
		if p.ByName["zeta"] != (Credentials{AppID: "cli_z", AppSecret: "z"}) {
			t.Fatal("credentials not read")
		}
		if names, _ := Stored(dir); !reflect.DeepEqual(names, []string{"Bad-Name", "alpha", "half", "rex", "zeta"}) {
			t.Fatalf("stored lists every key, sorted: %v", names)
		}
	})
	t.Run("Given the name rules / When a profile is saved / Then `rex`, a malformed name and an empty credential are refused, a good one is appended owner-only", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "{\n  \"profiles\": {\n    \"alt\": {\n      \"appId\": \"cli_a\",\n      \"appSecret\": \"a\"\n    }\n  }\n}\n")
		for _, bad := range []struct{ name, id, secret string }{{name: "rex", id: "x", secret: "y"}, {name: "Bad", id: "x", secret: "y"}, {name: "", id: "x", secret: "y"}, {name: "ok", secret: "y"}, {name: "ok", id: "x"}} {
			if err := Save(dir, bad.name, Credentials{AppID: bad.id, AppSecret: bad.secret}); err == nil {
				t.Fatalf("%q must be refused", bad.name)
			}
		}
		if err := Save(dir, "team_2", Credentials{AppID: "cli_t", AppSecret: "t"}); err != nil {
			t.Fatal(err)
		}
		want := "{\n  \"profiles\": {\n    \"alt\": {\n      \"appId\": \"cli_a\",\n      \"appSecret\": \"a\"\n    },\n    \"team_2\": {\n      \"appId\": \"cli_t\",\n      \"appSecret\": \"t\"\n    }\n  }\n}\n"
		if got := read(t, dir); got != want {
			t.Fatalf("file:\n%s", got)
		}
		info, _ := os.Stat(filepath.Join(dir, "profiles.json"))
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %o", info.Mode().Perm())
		}
		if known, _ := IsKnown("alt", dir); !known {
			t.Fatal("alt is known")
		}
		if known, _ := IsKnown("nobody", dir); known {
			t.Fatal("nobody is not known")
		}
	})
	t.Run("Given a stored profile / When removed / Then it goes and the rest keep their place; an absent one answers false", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, `{"profiles":{"a":{"appId":"x","appSecret":"y"},"b":{"appId":"x","appSecret":"y"}}}`)
		if ok, _ := Remove("c", dir); ok {
			t.Fatal("c was never stored")
		}
		if ok, err := Remove("a", dir); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if got := read(t, dir); got != "{\n  \"profiles\": {\n    \"b\": {\n      \"appId\": \"x\",\n      \"appSecret\": \"y\"\n    }\n  }\n}\n" {
			t.Fatalf("file:\n%s", got)
		}
	})
	t.Run("Given a profiles.json that is not JSON / When read / Then an error", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "{")
		if _, err := Stored(dir); err == nil {
			t.Fatal("must not load")
		}
	})
	t.Run("Given the usual .env shapes / When parsed / Then KEY=VALUE lines with or without export, quotes stripped, comments and bad lines skipped, the last value winning", func(t *testing.T) {
		got := ParseEnvFile("\n# comment\nexport FEISHU_APP_ID=cli_x\n  FEISHU_APP_SECRET=\"two words\" \nSPACED = \"skipped, as by the Bun version\"\nEMPTY=\nOTHER='single'\nnot a line\n=a\nX=a=b\nFEISHU_APP_ID=cli_later\r\n")
		want := map[string]string{"FEISHU_APP_ID": "cli_later", "FEISHU_APP_SECRET": "two words", "EMPTY": "", "OTHER": "single", "X": "a=b"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%v", got)
		}
	})
}
