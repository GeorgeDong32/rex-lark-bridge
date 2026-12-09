// Package profiles keeps the identities beyond `rex`: a name and a copy of that bot's app credentials, owner-only.
package profiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
)

// DefaultProfile is the identity whose credentials come from the environment; it is never stored.
const DefaultProfile = "rex"

var ProfileName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

type Credentials = config.Credentials

// Profiles in the order the bridge serves them: `rex` first, then the stored ones as the file lists them.
type Profiles struct {
	Names  []string
	ByName map[string]Credentials
}

func (p Profiles) Get(name string) (Credentials, bool) {
	c, ok := p.ByName[name]
	return c, ok
}

func Path() string           { return filepath.Join(config.Dir(), "profiles.json") }
func path(dir string) string { return filepath.Join(dir, "profiles.json") }

// Every profile this bridge can serve right now; a profile without both credentials is simply absent.
func Load(dir string, getenv func(string) string) (Profiles, error) {
	out := Profiles{ByName: map[string]Credentials{}}
	if c, ok := config.ReadCredentials(getenv); ok {
		out.Names = append(out.Names, DefaultProfile)
		out.ByName[DefaultProfile] = c
	}
	entries, err := readFile(path(dir))
	if err != nil {
		return out, err
	}
	for _, e := range entries.entries {
		if e.name == DefaultProfile || !ProfileName.MatchString(e.name) {
			continue
		}
		var c Credentials
		if json.Unmarshal(e.raw, &c) != nil || c.AppID == "" || c.AppSecret == "" {
			continue
		}
		if _, seen := out.ByName[e.name]; seen {
			continue
		}
		out.Names = append(out.Names, e.name)
		out.ByName[e.name] = c
	}
	return out, nil
}

func LoadEnv(getenv func(string) string) (Profiles, error) { return Load(config.Dir(), getenv) }

// Stored lists every name in the file, usable or not, sorted.
func Stored(dir string) ([]string, error) {
	entries, err := readFile(path(dir))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries.entries {
		names = append(names, e.name)
	}
	slices.Sort(names)
	return names, nil
}

// IsKnown: `rex` always exists; any other name must be stored first.
func IsKnown(name, dir string) (bool, error) {
	if name == DefaultProfile {
		return true, nil
	}
	names, err := Stored(dir)
	if err != nil {
		return false, err
	}
	for _, n := range names {
		if n == name {
			return true, nil
		}
	}
	return false, nil
}

func Save(dir, name string, creds Credentials) error {
	if name == DefaultProfile || !ProfileName.MatchString(name) {
		return fmt.Errorf("profile 名只能是 %s，且不能是 %s", ProfileName, DefaultProfile)
	}
	if creds.AppID == "" || creds.AppSecret == "" {
		return errors.New("appId / appSecret 不能为空")
	}
	f, err := readFile(path(dir))
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{"appId": creds.AppID, "appSecret": creds.AppSecret})
	f.put(name, body)
	return writeFile(dir, f)
}

func Remove(name, dir string) (bool, error) {
	f, err := readFile(path(dir))
	if err != nil {
		return false, err
	}
	if !f.has(name) {
		return false, nil
	}
	kept := f.entries[:0]
	for _, e := range f.entries {
		if e.name != name {
			kept = append(kept, e)
		}
	}
	return true, writeFile(dir, stored{entries: kept})
}

type entry struct {
	name string
	raw  json.RawMessage
}

type stored struct{ entries []entry }

func (f *stored) has(name string) bool {
	for _, e := range f.entries {
		if e.name == name {
			return true
		}
	}
	return false
}

func (f *stored) put(name string, raw json.RawMessage) {
	for i, e := range f.entries {
		if e.name == name {
			f.entries[i].raw = raw
			return
		}
	}
	f.entries = append(f.entries, entry{name, raw})
}

func readFile(path string) (stored, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return stored{}, nil
	}
	if err != nil {
		return stored{}, err
	}
	var out stored
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := objectEntries(dec, "", func(key string, value json.RawMessage) error {
		if key != "profiles" {
			return nil
		}
		out.entries = nil
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil
		}
		return objectEntries(json.NewDecoder(bytes.NewReader(value)), "profiles", func(name string, raw json.RawMessage) error {
			out.put(name, raw)
			return nil
		})
	}); err != nil {
		return stored{}, fmt.Errorf("profiles.json 读不出来: %w", err)
	}
	if tok, err := dec.Token(); err != io.EOF {
		_ = tok
		return stored{}, errors.New("profiles.json 读不出来: 顶层后面还有内容")
	}
	return out, nil
}

// objectEntries walks an object's members in order, handing each value to `see`; the first key wins, as JSON.parse keeps it.
func objectEntries(dec *json.Decoder, where string, see func(key string, value json.RawMessage) error) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return fmt.Errorf("%s: 不是对象", where)
	}
	seen := map[string]bool{}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		key := keyTok.(string)
		if seen[key] {
			continue
		}
		seen[key] = true
		if err := see(key, value); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func writeFile(dir string, f stored) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("{\n  \"profiles\": {")
	for i, e := range f.entries {
		if i > 0 {
			b.WriteString(",")
		}
		body, err := reindent(string(e.raw), "    ")
		if err != nil {
			return err
		}
		name, _ := json.Marshal(e.name)
		fmt.Fprintf(&b, "\n    %s: %s", name, body)
	}
	if len(f.entries) > 0 {
		b.WriteString("\n  ")
	}
	b.WriteString("}\n}\n")
	return os.WriteFile(path(dir), []byte(b.String()), 0o600)
}

// reindent writes JSON the way `JSON.stringify(x, null, 2)` would, each line padded with `pad`: member order kept.
func reindent(raw, pad string) (string, error) {
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var b strings.Builder
	if err := writeValue(dec, &b, pad); err != nil {
		return "", err
	}
	return b.String(), nil
}

func writeValue(dec *json.Decoder, b *strings.Builder, pad string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		b.WriteString("{")
		first := true
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			if !first {
				b.WriteString(",")
			}
			first = false
			b.WriteString("\n" + pad + "  ")
			writeScalar(b, key)
			b.WriteString(": ")
			if err := writeValue(dec, b, pad+"  "); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		if !first {
			b.WriteString("\n" + pad)
		}
		b.WriteString("}")
		return err
	case json.Delim('['):
		first := true
		for dec.More() {
			if !first {
				b.WriteString(",")
			}
			first = false
			b.WriteString("\n" + pad + "  ")
			if err := writeValue(dec, b, pad+"  "); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		if !first {
			b.WriteString("\n" + pad)
		}
		b.WriteString("]")
		return err
	default:
		writeScalar(b, tok)
		return nil
	}
}

func writeScalar(b *strings.Builder, tok json.Token) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(tok)
	b.WriteString(strings.TrimRight(buf.String(), "\n"))
}

// ParseEnvFile reads `KEY=VALUE` lines with or without `export`, values optionally quoted: the usual .env shapes.
func ParseEnvFile(text string) map[string]string {
	out := map[string]string{}
	line := regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	for _, raw := range regexp.MustCompile(`\r?\n`).Split(text, -1) {
		s := strings.TrimSpace(raw)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		m := line.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		value := strings.TrimSpace(m[2])
		if len(value) >= 2 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		out[m[1]] = value
	}
	return out
}
