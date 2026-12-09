package repo_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
)

func root() string {
	dir, err := filepath.Abs("..")
	if err != nil {
		panic(err)
	}
	return dir
}

// Exactly what a push publishes: the files jj tracks, or every text file outside the ignored directories in a snapshot without jj.
func trackedFiles(t *testing.T) []string {
	t.Helper()
	cmd := exec.Command("jj", "file", "list")
	cmd.Dir = root()
	if out, err := cmd.Output(); err == nil {
		var names []string
		for _, f := range strings.Fields(string(out)) {
			if !strings.HasPrefix(f, ".pi/") { // the coding agent's own state for this checkout, tracked or not
				names = append(names, filepath.Join(root(), f))
			}
		}
		return names
	}
	skip := map[string]bool{"node_modules": true, ".git": true, ".jj": true, ".pi": true, "coverage": true, "bin": true}
	var names []string
	err := filepath.WalkDir(root(), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && skip[d.Name()] {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			names = append(names, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

var (
	textExt = regexp.MustCompile(`\.(go|ts|tsx|md|json|sh|plist)$`)
	shout   = regexp.MustCompile(`IMPORTANT|别删|不要删|DO NOT (DELETE|REMOVE)|\bNOTE:`)
	// The known live identifiers and names; the ones nobody has typed into the repo yet are what AGENTS.md is for.
	private = []struct{ what, pattern string }{
		{"app id", `\bcli_[0-9a-f]{16}\b`},
		{"chat id", `\boc_[0-9a-f]{32}\b`},
		{"open id", `\bou_[0-9a-f]{20,}\b`},
		{"message id", `\bom_[0-9a-f]{20,}\b`},
		{"personal path", `/Users/gd32`},
		{"identity or group name", `(?i)\bpots\b|AMASGO|\bSFC_[A-Z]+|III_V_EDITOR|CodeIsland|财经追踪|PR 追踪`},
	}
)

func hits(t *testing.T, re *regexp.Regexp, only *regexp.Regexp) []string {
	t.Helper()
	var out []string
	for _, f := range trackedFiles(t) {
		rel, err := filepath.Rel(root(), f)
		if err != nil {
			t.Fatal(err)
		}
		rel = filepath.ToSlash(rel)
		// The other guard's denylist names what it guards against; it goes with the TypeScript.
		if (only != nil && !only.MatchString(rel)) || strings.Contains(rel, "fixtures/") || !textExt.MatchString(rel) || rel == "test/repo_test.go" ||
			rel == "test/repo.test.ts" {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if re.MatchString(line) {
				out = append(out, fmt.Sprintf("%s:%d: %s", rel, i+1, trunc(strings.TrimSpace(line), 80)))
			}
		}
	}
	return out
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func TestTheRepositoryIsPublic(t *testing.T) {
	for _, p := range private {
		t.Run("no live "+p.what+" appears in source, tests, docs or skill", func(t *testing.T) {
			if got := hits(t, regexp.MustCompile(p.pattern), nil); len(got) != 0 {
				t.Fatalf("%s:\n%s", p.what, strings.Join(got, "\n"))
			}
		})
	}
	t.Run("the guard sees a planted identifier and ignores the fixture ones", func(t *testing.T) {
		chat := regexp.MustCompile(private[1].pattern)
		planted := strings.Join([]string{"oc_0af4f30b", "a295b9dd", "55a33f9c", "00000001"}, "") // not a live id: the shape of one
		if !chat.MatchString("rex · " + planted + " → gd32") {
			t.Fatal("a chat id shaped like the live ones must be seen")
		}
		if chat.MatchString("oc_test / oc_dm / oc_group / oc_home") {
			t.Fatal("the fixtures'names are not ids")
		}
		if !regexp.MustCompile(private[5].pattern).MatchString("bot " + strings.Join([]string{"Po", "ts"}, "") + " served the devin tab") {
			t.Fatal("a known identity must be seen")
		}
	})
}

func TestComments(t *testing.T) {
	t.Run("a comment in the source never shouts: the markers the comment policy names as a smell", func(t *testing.T) {
		got := hits(t, shout, regexp.MustCompile(`^(cmd|internal)/.*\.go$`))
		if duringTransition := hits(t, shout, regexp.MustCompile(`^src/.*\.(ts|tsx)$`)); len(duringTransition) != 0 {
			got = append(got, duringTransition...)
		}
		if len(got) != 0 {
			t.Fatalf("\n%s", strings.Join(got, "\n"))
		}
	})
	t.Run("the guard sees a planted marker", func(t *testing.T) {
		if !shout.MatchString("// IMPORTANT: keep this in sync with db.go") {
			t.Fatal("a shouting marker must be seen")
		}
		if shout.MatchString("// launchd creates the log before our umask applies") {
			t.Fatal("an ordinary comment is not a marker")
		}
	})
}

func TestDocsDeferToTheCode(t *testing.T) {
	read := func(f string) string {
		data, err := os.ReadFile(filepath.Join(root(), f))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	t.Run("DESIGN.md points at the schema and config code and --help instead of repeating them", func(t *testing.T) {
		design := read("DESIGN.md")
		if regexp.MustCompile("CREATE TABLE|```json|```sql|\\| `rex-lark [a-z]+ ").MatchString(design) {
			t.Fatal("DESIGN.md repeats what the code says")
		}
		ts := strings.Contains(design, "`src/db.ts`、`src/config.ts`、`rex-lark --help`")
		goPointers := strings.Contains(design, "`internal/db`、`internal/config`、`rex-lark --help`")
		if !ts && !goPointers {
			t.Fatal("DESIGN.md no longer points at db.ts/db, config.ts/config and --help")
		}
	})
	t.Run("the skill leaves the run-time messages to the run time", func(t *testing.T) {
		skill := read("skill/SKILL.md")
		if strings.Contains(skill, "用户已离开") || strings.Contains(skill, "默认用 rex-lark reply 回复）") {
			t.Fatal("skill/SKILL.md repeats a run-time message")
		}
		if !strings.Contains(skill, "`rex-lark --help`") {
			t.Fatal("skill/SKILL.md must point at --help")
		}
	})
}

// README's config table carries every default, and no other value; the fields it leaves to --help are named here.
func TestREADMECarriesEveryDefault(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(root(), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "| `") {
			rows = append(rows, l)
		}
	}
	undocumented := map[string]bool{"hostLabel": true, "rexBin": true, "inboundPrefix": true, "monitorAwayText": true}
	def := config.Defaults()
	v := reflect.ValueOf(def)
	for i := 0; i < v.NumField(); i++ {
		key := v.Type().Field(i).Tag.Get("json")
		if undocumented[key] {
			continue
		}
		var want string
		switch f := v.Field(i); f.Kind() {
		case reflect.String:
			want = f.String()
		case reflect.Bool:
			want = strconv.FormatBool(f.Bool())
		case reflect.Int64:
			want = strconv.FormatInt(f.Int(), 10)
		case reflect.Slice:
			var parts []string
			for k := 0; k < f.Len(); k++ {
				parts = append(parts, `"`+f.Index(k).String()+`"`)
			}
			want = "[" + strings.Join(parts, ", ") + "]"
		}
		var row string
		for _, r := range rows {
			if strings.Contains(r, "`"+key+"`") {
				row = r
			}
		}
		cols := strings.Split(row, "|")
		if row == "" || len(cols) < 3 || !strings.Contains(cols[2], "`"+want+"`") {
			t.Errorf("README: no row gives %s its default `%s`", key, want)
		}
	}
}
