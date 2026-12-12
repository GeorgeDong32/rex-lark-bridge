package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const fixture = "../../test/fixtures/state-v4.db"

const session = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d"

func tmpPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "state.db")
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(tmpPath(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustBind(t *testing.T, s *Store, in BindInput) *Binding {
	t.Helper()
	r, err := s.Bind(context.Background(), in)
	if err != nil || !r.OK {
		t.Fatalf("bind %+v: %v %s", in, err, r.Reason)
	}
	return r.Binding
}

func rawOpen(t *testing.T, path string) *sql.DB {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func exec(t *testing.T, conn *sql.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := conn.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// A database as every pre-profiles release wrote it.
func v1DB(t *testing.T, path, extraColumn string) {
	t.Helper()
	conn := rawOpen(t, path)
	exec(t, conn,
		`CREATE TABLE bindings (
      chat_id    TEXT PRIMARY KEY,
      block_id   TEXT NOT NULL,
      session_id TEXT NOT NULL,
      path       TEXT NOT NULL,
      label      TEXT,
      bound_at   INTEGER NOT NULL`+extraColumn+`
    )`,
		"CREATE TABLE block_state (block_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, last_state TEXT, last_status_at TEXT, last_notified_at TEXT, updated_at INTEGER NOT NULL)",
		"CREATE TABLE pending_binds (code TEXT PRIMARY KEY, block_id TEXT NOT NULL, session_id TEXT NOT NULL, path TEXT NOT NULL, label TEXT, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL)",
		"CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)",
		"CREATE INDEX idx_bindings_block ON bindings(block_id)",
		"CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT)",
		"CREATE TABLE block_threads (chat_id TEXT, root_id TEXT)",
		"INSERT INTO bindings (chat_id, block_id, session_id, path, label, bound_at) VALUES ('oc_a', 'block:aaa', '"+session+"', '/repo/alpha', 'alpha', 1000)",
		"INSERT INTO bindings (chat_id, block_id, session_id, path, label, bound_at) VALUES ('oc_b', 'block:bbb', '"+session+"', '/repo/beta', NULL, 2000)",
		"INSERT INTO bindings (chat_id, block_id, session_id, path, label, bound_at) VALUES ('oc_c', 'block:ccc', '"+session+"', '/repo/gamma', 'gamma', 3000)",
		"INSERT INTO pending_binds VALUES ('K7Q2XF', 'block:ddd', '"+session+"', '/repo/delta', 'delta', 1, 1000000000000)",
		"INSERT INTO block_state VALUES ('block:aaa', '"+session+"', 'blocked', '2026-11-29T10:00:00Z', NULL, 1)",
		"INSERT INTO settings VALUES ('monitor', 'off')",
		"INSERT INTO settings VALUES ('something.else', 'kept')",
		"PRAGMA user_version = 1",
	)
}

func v2DB(t *testing.T, path string) {
	t.Helper()
	conn := rawOpen(t, path)
	exec(t, conn,
		"CREATE TABLE bindings (profile TEXT NOT NULL DEFAULT 'rex', chat_id TEXT NOT NULL, block_id TEXT NOT NULL, session_id TEXT NOT NULL, path TEXT NOT NULL, label TEXT, bound_at INTEGER NOT NULL, PRIMARY KEY (profile, chat_id))",
		"CREATE INDEX idx_bindings_block ON bindings(block_id)",
		"CREATE TABLE pending_binds (code TEXT PRIMARY KEY, profile TEXT NOT NULL DEFAULT 'rex', block_id TEXT NOT NULL, session_id TEXT NOT NULL, path TEXT NOT NULL, label TEXT, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL)",
		"CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL)",
		"CREATE TABLE block_state (block_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, last_state TEXT, last_status_at TEXT, last_notified_at TEXT, updated_at INTEGER NOT NULL)",
		"INSERT INTO bindings VALUES ('rex', 'oc_a', 'block:aaa', '"+session+"', '/repo/alpha', 'alpha', 1000)",
		"INSERT INTO bindings VALUES ('alt', 'oc_a', 'block:aaa', '"+session+"', '/repo/alpha', 'alpha', 1001)",
		"INSERT INTO bindings VALUES ('rex', 'oc_b', 'block:bbb', '"+session+"', '/repo/beta', NULL, 2000)",
		"INSERT INTO pending_binds VALUES ('K7Q2XF', 'rex', 'block:ddd', '"+session+"', '/repo/delta', 'delta', 1, 1000000000000)",
		"INSERT INTO settings VALUES ('home:alt:block:aaa', 'oc_a')",
		"INSERT INTO block_state VALUES ('block:aaa', '"+session+"', 'done', '2026-11-29T10:00:00Z', NULL, 1)",
		"PRAGMA user_version = 2",
	)
}

func scalar(t *testing.T, conn *sql.DB, query string) string {
	t.Helper()
	var v string
	if err := conn.QueryRow(query).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func tableNames(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.Query("SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	return names
}

func strp(s string) *string { return &s }

func chats(bs []Binding) []string {
	out := make([]string, 0, len(bs))
	for _, b := range bs {
		out = append(out, b.ChatID)
	}
	return out
}

func TestSchema(t *testing.T) {
	ctx := context.Background()

	t.Run("Given the state.db the Bun version wrote (schema v4) / When opened / Then every table reads and writes as it did, owner-only, in WAL, waiting five seconds for the lock", func(t *testing.T) {
		path := tmpPath(t)
		data, err := os.ReadFile(fixture)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		all, err := s.ListBindings(ctx)
		if err != nil || !reflect.DeepEqual(chats(all), []string{"oc_alt", "oc_a", "oc_b", "oc_s"}) {
			t.Fatalf("%v %+v", err, all)
		}
		alt, b, stream := all[0], all[1], all[3]
		if alt.Profile != "alt" || *alt.BlockID != "block:ccc" || *alt.Label != "alt" || alt.Path != "/repo/alt" || alt.Session() != session {
			t.Fatalf("%+v", alt)
		}
		if b.Profile != "rex" || *b.BlockID != "block:aaa" || *b.Label != "alpha" || b.Path != "/repo/alpha" || b.Mode != "inject" || b.BoundAt == 0 {
			t.Fatalf("%+v", b)
		}
		if stream.Mode != "stream" || stream.BlockID != nil || stream.SessionID != nil || stream.Path != "" || *stream.Label != "daemon" {
			t.Fatalf("%+v", stream)
		}
		if got, _ := s.BindingByChat(ctx, "rex", "oc_b"); got == nil || *got.BlockID != "block:bbb" || got.Label != nil || got.Path != "/repo/oc_b" {
			t.Fatalf("%+v", got)
		}
		if home, _ := s.HomeGet(ctx, "rex", "block:aaa"); home != "oc_a" {
			t.Fatalf("home: %q", home)
		}
		if on, _ := s.MonitorGet(ctx); on {
			t.Fatal("monitor was off")
		}
		if v, _ := s.SettingGet(ctx, "something.else"); v != "kept" {
			t.Fatalf("setting: %q", v)
		}
		p, _ := s.PendingBindGet(ctx, "K7Q2XF")
		if p == nil || p.Profile != "rex" || p.Mode != "inject" || *p.BlockID != "block:ddd" || p.Path != "/repo/delta" || *p.Label != "delta" || p.ExpiresAt != 1e12 {
			t.Fatalf("%+v", p)
		}
		if wants, _ := s.PendingBindWantsHome(ctx, "K7Q2XF"); !wants {
			t.Fatal("the pending bind wished to be home")
		}
		st, _ := s.BlockStateGet(ctx, "block:aaa")
		if st == nil || st.LastState == nil || *st.LastState != "blocked" || st.LastStatusAt == nil || *st.LastStatusAt != "2026-11-29T10:00:00Z" || st.LastNotifiedAt != nil || st.SessionID != session {
			t.Fatalf("%+v", st)
		}
		due, _ := s.OutboxDue(ctx, 6000)
		if len(due) != 1 || due[0].ChatID != "oc_a" || due[0].Log != "[aaa] blocked 已发出 → oc_a" || *due[0].BlockID != "block:aaa" || due[0].Attempts != 0 || due[0].NextRetryAt != 5000 || due[0].CreatedAt != 5000 || string(due[0].Spec) != `{"title":"🟡 blocked","paragraphs":["kept"],"footer":"> /repo/alpha · alpha-aaa on mini · 22:53"}` {
			t.Fatalf("%+v", due)
		}
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_new", BlockID: "block:new", SessionID: session, Path: "/p", Label: strp("new")})
		if n, _ := s.OutboxPending(ctx); n != 1 {
			t.Fatal("the outbox lost a card")
		}
		if mode, timeout := scalar(t, s.DB, "PRAGMA journal_mode"), scalar(t, s.DB, "PRAGMA busy_timeout"); mode != "wal" || timeout != "5000" {
			t.Fatalf("journal %s, busy_timeout %s", mode, timeout)
		}
		info, _ := os.Stat(path)
		dir, _ := os.Stat(filepath.Dir(path))
		if info.Mode().Perm() != 0o600 || dir.Mode().Perm()&0o077 != 0 {
			t.Fatalf("file %o, dir %o", info.Mode().Perm(), dir.Mode().Perm())
		}
	})

	t.Run("Given a v1 database, with or without the few-hours `monitored` column / When opened / Then it migrates in place: every binding and pending bind becomes profile rex, the old tables go, nothing else changes", func(t *testing.T) {
		for _, col := range []string{"", ", monitored INTEGER NOT NULL DEFAULT 1"} {
			path := tmpPath(t)
			v1DB(t, path, col)
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			all, _ := s.ListBindings(ctx)
			want := []Binding{
				{Profile: "rex", ChatID: "oc_a", Label: strp("alpha"), Mode: "inject", BlockID: strp("block:aaa"), SessionID: strp(session), Path: "/repo/alpha", BoundAt: 1000},
				{Profile: "rex", ChatID: "oc_b", Label: nil, Mode: "inject", BlockID: strp("block:bbb"), SessionID: strp(session), Path: "/repo/beta", BoundAt: 2000},
				{Profile: "rex", ChatID: "oc_c", Label: strp("gamma"), Mode: "inject", BlockID: strp("block:ccc"), SessionID: strp(session), Path: "/repo/gamma", BoundAt: 3000},
			}
			if !reflect.DeepEqual(all, want) {
				t.Fatalf("%+v", all)
			}
			p, _ := s.PendingBindGet(ctx, "K7Q2XF")
			if p == nil || p.Profile != "rex" || p.Mode != "inject" || p.CreatedAt != 1 || p.ExpiresAt != 1e12 {
				t.Fatalf("%+v", p)
			}
			if v, _ := s.SettingGet(ctx, "something.else"); v != "kept" {
				t.Fatal("a setting was lost")
			}
			if st, _ := s.BlockStateGet(ctx, "block:aaa"); st == nil || st.LastState == nil || *st.LastState != "blocked" {
				t.Fatal("a state row was lost")
			}
			if got := tableNames(t, s.DB); !reflect.DeepEqual(got, []string{"bindings", "block_state", "outbox", "pending_binds", "settings"}) {
				t.Fatalf("tables: %v", got)
			}
			if scalar(t, s.DB, "PRAGMA user_version") != "4" {
				t.Fatal("not at v4")
			}
			rows, _ := s.DB.Query("PRAGMA table_info(bindings)")
			defer rows.Close()
			for rows.Next() {
				var cid, notNull, pk int
				var name, typ string
				var dflt sql.NullString
				if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil || name == "monitored" {
					t.Fatalf("monitored survived: %v", err)
				}
			}
			s.Close()
			if again, _ := Open(path); again == nil {
				t.Fatal("must reopen")
			} else {
				again.Close()
			}
		}
	})

	t.Run("Given a migrated database / When bound again / Then one chat can carry two profiles, rebinding under the same profile replaces, and removing answers whether there was one", func(t *testing.T) {
		path := tmpPath(t)
		v1DB(t, path, "")
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if b := mustBind(t, s, BindInput{Profile: "alt", ChatID: "oc_a", BlockID: "block:ppp", SessionID: session, Path: "/repo/alt", Label: strp("alt")}); *b.BlockID != "block:ppp" {
			t.Fatal("alt not bound")
		}
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:new", SessionID: session, Path: "/repo/new", Label: strp("new")})
		if b, _ := s.BindingByChat(ctx, "rex", "oc_a"); *b.BlockID != "block:new" {
			t.Fatal("rex not replaced")
		}
		n := 0
		for _, b := range allOf(t, s) {
			if b.ChatID == "oc_a" {
				n++
			}
		}
		if n != 2 {
			t.Fatal("a chat must carry two profiles")
		}
		for _, rem := range []struct {
			profile, chat string
			want          bool
		}{{"alt", "oc_a", true}, {"alt", "oc_a", false}, {"rex", "oc_a", true}} {
			if ok, _ := s.RemoveBinding(ctx, rem.profile, rem.chat); ok != rem.want {
				t.Fatalf("remove %s/%s: %v", rem.profile, rem.chat, ok)
			}
		}
		if all := allOf(t, s); !reflect.DeepEqual(chats(all), []string{"oc_b", "oc_c"}) {
			t.Fatalf("%v", chats(all))
		}
	})

	t.Run("Given a migrated database / When reopened / Then nothing changes; a fresh one is created at the current version with the current tables", func(t *testing.T) {
		path := tmpPath(t)
		v1DB(t, path, "")
		if s, err := Open(path); err != nil {
			t.Fatal(err)
		} else {
			s.Close()
		}
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if all := allOf(t, s); !reflect.DeepEqual(chats(all), []string{"oc_a", "oc_b", "oc_c"}) {
			t.Fatalf("%v", chats(all))
		}
		fresh := filepath.Join(t.TempDir(), "fresh", "state.db")
		f, err := Open(fresh)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if v := scalar(t, f.DB, "PRAGMA user_version"); v != "4" {
			t.Fatal("fresh database at v" + v)
		}
		if got := tableNames(t, f.DB); !reflect.DeepEqual(got, []string{"bindings", "block_state", "outbox", "pending_binds", "settings"}) {
			t.Fatalf("tables: %v", got)
		}
		if all, _ := f.ListBindings(ctx); len(all) != 0 {
			t.Fatal("fresh not empty")
		}
	})

	t.Run("Given a database from a newer rex-lark / When opened / Then refused by name, not downgraded, and the file is left as it was", func(t *testing.T) {
		path := tmpPath(t)
		v1DB(t, path, "")
		conn := rawOpen(t, path)
		exec(t, conn, "PRAGMA user_version = 5")
		conn.Close()
		before, _ := os.ReadFile(path)
		s, err := Open(path)
		if s != nil || err == nil || !regexp.MustCompile(`schema v5`).MatchString(err.Error()) {
			t.Fatalf("%v %v", s, err)
		}
		if v := scalar(t, rawOpen(t, path), "PRAGMA user_version"); v != "5" {
			t.Fatal("downgraded to v" + v)
		}
		if after, _ := os.ReadFile(path); !reflect.DeepEqual(before, after) {
			t.Fatal("the file was touched")
		}
	})

	t.Run("Given a v2 database / When opened / Then every row becomes an inject binding; home settings and the index survive", func(t *testing.T) {
		path := tmpPath(t)
		v2DB(t, path)
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		all := allOf(t, s)
		if len(all) != 3 || !reflect.DeepEqual(chats(all), []string{"oc_a", "oc_a", "oc_b"}) || all[0].Profile != "alt" || all[1].Profile != "rex" {
			t.Fatalf("%+v", all)
		}
		for _, b := range all {
			if b.Mode != "inject" || b.Path == "" {
				t.Fatalf("%+v", b)
			}
		}
		if home, _ := s.HomeGet(ctx, "alt", "block:aaa"); home != "oc_a" {
			t.Fatal("home lost")
		}
		if sqlText := scalar(t, s.DB, "SELECT sql FROM sqlite_master WHERE name = 'idx_bindings_block'"); !regexp.MustCompile(`WHERE block_id IS NOT NULL`).MatchString(sqlText) {
			t.Fatalf("index: %s", sqlText)
		}
	})

	t.Run("Given the current schema / When a stream binding is written / Then it has no tab, is invisible to tab lookups, and the CHECK refuses other modes", func(t *testing.T) {
		s := newStore(t)
		stream := mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_s", Mode: "stream", Label: strp("daemon")})
		if stream.Mode != "stream" || stream.BlockID != nil || stream.SessionID != nil || stream.Path != "" || *stream.Label != "daemon" {
			t.Fatalf("%+v", stream)
		}
		if b, _ := s.BindingByBlock(ctx, "block:ccc"); b != nil {
			t.Fatal("a stream binding has no tab")
		}
		if _, err := s.DB.Exec("INSERT INTO bindings (profile, chat_id, mode, bound_at) VALUES ('rex', 'oc_x', 'carrier', 1)"); err == nil || !regexp.MustCompile(`CHECK`).MatchString(err.Error()) {
			t.Fatalf("the CHECK let a mode through: %v", err)
		}
		if ok, _ := s.RemoveBinding(ctx, "rex", "oc_s"); !ok {
			t.Fatal("not removed")
		}
	})

	t.Run("Given a v3 database / When opened / Then it gains an empty outbox, keeps every binding and state row, and is at version 4", func(t *testing.T) {
		path := tmpPath(t)
		v2DB(t, path)
		s, _ := Open(path)
		exec(t, s.DB, "DROP TABLE outbox", "PRAGMA user_version = 3")
		s.Close()
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if v := scalar(t, s.DB, "PRAGMA user_version"); v != "4" {
			t.Fatal("at v" + v)
		}
		if len(allOf(t, s)) != 3 {
			t.Fatal("bindings lost")
		}
		if st, _ := s.BlockStateGet(ctx, "block:aaa"); st == nil {
			t.Fatal("state rows lost")
		}
		if n, _ := s.OutboxPending(ctx); n != 0 {
			t.Fatal("outbox not empty")
		}
	})

	t.Run("Given two handles on one file / When a hundred writes of each kind go at once / Then all succeed: a writer waits for the lock instead of failing", func(t *testing.T) {
		path := tmpPath(t)
		a, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close()
		b, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		var wg sync.WaitGroup
		errs := make(chan error, 300)
		for i := 0; i < 100; i++ {
			wg.Add(3)
			go func(i int) {
				defer wg.Done()
				t0 := time.Now()
				_, err := a.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_" + strconv.Itoa(i), BlockID: "block:" + strconv.Itoa(i), SessionID: session, Path: "/p", Label: strp("t")})
				if err != nil {
					errs <- errors.New("bind " + strconv.Itoa(i) + " after " + time.Since(t0).Round(time.Millisecond).String() + ": " + err.Error())
				}
			}(i)
			go func(i int) {
				defer wg.Done()
				t0 := time.Now()
				if err := b.BlockStateUpsert(ctx, BlockState{BlockID: "block:" + strconv.Itoa(i), SessionID: session, LastState: strp("working"), LastStatusAt: strp("2026-11-29T10:00:00Z")}); err != nil {
					errs <- errors.New("upsert " + strconv.Itoa(i) + " after " + time.Since(t0).Round(time.Millisecond).String() + ": " + err.Error())
				}
			}(i)
			go func(i int) {
				defer wg.Done()
				t0 := time.Now()
				if err := b.PendingBindsPurgeExpired(ctx, int64(i)); err != nil {
					errs <- errors.New("purge " + strconv.Itoa(i) + " after " + time.Since(t0).Round(time.Millisecond).String() + ": " + err.Error())
				}
			}(i)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("write failed: %v", err)
		}
		if n, _ := a.OutboxPending(ctx); n != 0 {
			t.Fatal("no card was added")
		}
		if len(allOf(t, a)) != 100 {
			t.Fatal("a binding was lost")
		}
	})
}

func allOf(t *testing.T, s *Store) []Binding {
	t.Helper()
	all, err := s.ListBindings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return all
}

func TestBindRules(t *testing.T) {
	ctx := context.Background()
	home := func(t *testing.T, s *Store, block string) string {
		v, _ := s.HomeGet(ctx, "rex", block)
		return v
	}
	t.Run("Given a chat bound to tab A, which is its home / When bound as a stream / Then refused with the way round, and neither the binding nor the home mark moves", func(t *testing.T) {
		s := newStore(t)
		a := mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:aaa", SessionID: session, Path: "/repo/a", Label: strp("alpha")})
		if err := s.HomeSet(ctx, "rex", "block:aaa", "oc_a"); err != nil {
			t.Fatal(err)
		}
		r, err := s.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_a", Mode: "stream", Label: strp("daemon")})
		if err != nil || r.OK || r.Reason != "本群已绑定为终端绑定（alpha），换成 stream 绑定前先 unbind。" {
			t.Fatalf("%+v %v", r, err)
		}
		if got, _ := s.BindingByChat(ctx, "rex", "oc_a"); !reflect.DeepEqual(got, a) {
			t.Fatalf("the refusal wrote: %+v", got)
		}
		if home(t, s, "block:aaa") != "oc_a" {
			t.Fatal("the refusal touched home")
		}
		r, _ = s.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:bbb", SessionID: session, Path: "/repo/b"})
		if !r.OK || r.Reason != "" {
			t.Fatal("a chat with a terminal binding takes another tab")
		}
	})
	t.Run("Given a chat bound as a stream / When bound to a tab / Then refused; a terminal binding with no label is named by its path", func(t *testing.T) {
		s := newStore(t)
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_s", Mode: "stream", Label: strp("daemon")})
		r, _ := s.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_s", BlockID: "block:aaa", SessionID: session, Path: "/repo/a"})
		if r.OK || r.Reason != "本群已绑定为 stream 绑定（daemon），换成终端绑定前先 unbind。" {
			t.Fatalf("%+v", r)
		}
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:aaa", SessionID: session, Path: "/repo/a"})
		r, _ = s.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_a", Mode: "stream"})
		if r.OK || r.Reason != "本群已绑定为终端绑定（/repo/a），换成 stream 绑定前先 unbind。" {
			t.Fatalf("%+v", r)
		}
	})
	t.Run("Given a tab bound under rex / When the same tab is bound under another profile / Then refused: a tab has one identity", func(t *testing.T) {
		s := newStore(t)
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:aaa", SessionID: session, Path: "/repo/a", Label: strp("alpha")})
		r, _ := s.Bind(ctx, BindInput{Profile: "alt", ChatID: "oc_alt", BlockID: "block:aaa", SessionID: session, Path: "/repo/a", Label: strp("alpha")})
		if r.OK || r.Reason != "终端已绑定为 profile rex（alpha），一个终端只能有一个身份：先在那个群 unbind。" {
			t.Fatalf("%+v", r)
		}
		r, _ = s.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_2", BlockID: "block:aaa", SessionID: session, Path: "/repo/a"})
		if !r.OK {
			t.Fatalf("the same profile may bind a second chat to the tab: %+v", r)
		}
		if list, _ := s.ListBindingsByBlock(ctx, "block:aaa"); !reflect.DeepEqual(chats(list), []string{"oc_a", "oc_2"}) {
			t.Fatalf("%v", chats(list))
		}
	})
	t.Run("Given a chat that is tab A's home / When moved to tab B / Then tab A's home mark goes with it", func(t *testing.T) {
		s := newStore(t)
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:aaa", SessionID: session, Path: "/repo/a", Label: strp("alpha")})
		if err := s.HomeSet(ctx, "rex", "block:aaa", "oc_a"); err != nil {
			t.Fatal(err)
		}
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:bbb", SessionID: session, Path: "/repo/b", Label: strp("beta")})
		if home(t, s, "block:aaa") != "" {
			t.Fatal("the old tab kept its home mark")
		}
		if err := s.HomeSet(ctx, "rex", "block:bbb", "oc_a"); err != nil {
			t.Fatal(err)
		}
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:bbb", SessionID: session, Path: "/repo/b", Label: strp("beta")})
		if home(t, s, "block:bbb") != "oc_a" {
			t.Fatal("rebinding to the same tab must keep its home mark")
		}
	})
	t.Run("Given a chat that is tab A's home / When the write moving it to tab B is refused / Then the home mark cleared on the way is still there afterwards", func(t *testing.T) {
		s := newStore(t)
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:aaa", SessionID: session, Path: "/repo/a", Label: strp("alpha")})
		if err := s.HomeSet(ctx, "rex", "block:aaa", "oc_a"); err != nil {
			t.Fatal(err)
		}
		exec(t, s.DB, "CREATE TRIGGER refuse BEFORE INSERT ON bindings BEGIN SELECT RAISE(ABORT, 'refused'); END")
		if _, err := s.Bind(ctx, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:bbb", SessionID: session, Path: "/repo/b", Label: strp("beta")}); err == nil {
			t.Fatal("the write was refused")
		}
		if home(t, s, "block:aaa") != "oc_a" {
			t.Fatal("the home mark did not come back")
		}
		if b, _ := s.BindingByChat(ctx, "rex", "oc_a"); *b.BlockID != "block:aaa" {
			t.Fatal("the binding moved")
		}
		if scalar(t, s.DB, "SELECT count(*) FROM settings WHERE key = 'home:rex:block:aaa'") != "1" {
			t.Fatal("the connection is still inside the refused write")
		}
	})
	t.Run("Given home marks / When cleared by tab or by chat / Then only that mark goes, and every chat that is a home can be listed", func(t *testing.T) {
		s := newStore(t)
		for block, chat := range map[string]string{"block:aaa": "oc_a", "block:bbb": "oc_b", "block:ccc": "oc_a"} {
			if err := s.HomeSet(ctx, "rex", block, chat); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.HomeClear(ctx, "rex", "block:bbb"); err != nil {
			t.Fatal(err)
		}
		if home(t, s, "block:bbb") != "" || home(t, s, "block:aaa") != "oc_a" {
			t.Fatal("clear by tab")
		}
		if err := s.HomeClearChat(ctx, "oc_a"); err != nil {
			t.Fatal(err)
		}
		if ids, _ := s.HomeChatIDs(ctx); len(ids) != 0 {
			t.Fatalf("%v", ids)
		}
	})
}

func TestStateAndQueue(t *testing.T) {
	ctx := context.Background()
	t.Run("Given a tab's state row / When a card is announced / Then only the notified time is written: the state and its time stay as the latest event left them", func(t *testing.T) {
		s := newStore(t)
		if err := s.BlockStateUpsert(ctx, BlockState{BlockID: "b1", SessionID: "s", LastState: strp("working"), LastStatusAt: strp("t2")}); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkNotified(ctx, "b1", "t1"); err != nil {
			t.Fatal(err)
		}
		st, _ := s.BlockStateGet(ctx, "b1")
		if *st.LastState != "working" || *st.LastStatusAt != "t2" || *st.LastNotifiedAt != "t1" {
			t.Fatalf("%+v", st)
		}
	})
	t.Run("Given last_notified_at = 2026-01-01T10:03:00Z / When an outbox redelivery calls MarkNotified(10:00) / Then it stays 10:03; When MarkNotified(10:05) / Then 10:05", func(t *testing.T) {
		s := newStore(t)
		if err := s.BlockStateUpsert(ctx, BlockState{BlockID: "b1", SessionID: "s", LastState: strp("done"), LastStatusAt: strp("2026-01-01T10:03:00Z")}); err != nil {
			t.Fatal(err)
		}
		for _, at := range []string{"2026-01-01T10:03:00Z", "2026-01-01T10:00:00Z"} {
			if err := s.MarkNotified(ctx, "b1", at); err != nil {
				t.Fatal(err)
			}
		}
		st, _ := s.BlockStateGet(ctx, "b1")
		if *st.LastNotifiedAt != "2026-01-01T10:03:00Z" {
			t.Fatalf("moved back: %s", *st.LastNotifiedAt)
		}
		if err := s.MarkNotified(ctx, "b1", "2026-01-01T10:05:00Z"); err != nil {
			t.Fatal(err)
		}
		if st, _ = s.BlockStateGet(ctx, "b1"); *st.LastNotifiedAt != "2026-01-01T10:05:00Z" {
			t.Fatalf("not moved forward: %s", *st.LastNotifiedAt)
		}
	})
	t.Run("Given a state row with a notified time / When a later event updates the state / Then the notified time survives", func(t *testing.T) {
		s := newStore(t)
		s.BlockStateUpsert(ctx, BlockState{BlockID: "b1", SessionID: "s", LastState: strp("blocked"), LastStatusAt: strp("t1")})
		s.MarkNotified(ctx, "b1", "t1")
		if err := s.BlockStateUpsert(ctx, BlockState{BlockID: "b1", SessionID: "s", LastState: strp("working"), LastStatusAt: strp("t2")}); err != nil {
			t.Fatal(err)
		}
		st, _ := s.BlockStateGet(ctx, "b1")
		if *st.LastNotifiedAt != "t1" || *st.LastState != "working" {
			t.Fatalf("%+v", st)
		}
		if err := s.BlockStateDelete(ctx, "b1"); err != nil {
			t.Fatal(err)
		}
		if st, _ := s.BlockStateGet(ctx, "b1"); st != nil {
			t.Fatal("not deleted")
		}
	})
	t.Run("Given pending binds / When removed, purged or listed / Then the code's home wish goes with it, expired ones go with theirs, and the newest comes first", func(t *testing.T) {
		s := newStore(t)
		for i, code := range []string{"AAAAAA", "BBBBBB", "CCCCCC"} {
			if err := s.PendingBindAdd(ctx, PendingBind{Code: code, Profile: "rex", Mode: "inject", BlockID: strp("block:" + strconv.Itoa(i)), SessionID: strp("s"), Path: "/p", Label: strp("l"), ExpiresAt: int64(10 + i)}); err != nil {
				t.Fatal(err)
			}
			if err := s.PendingBindSetWantsHome(ctx, code); err != nil {
				t.Fatal(err)
			}
		}
		if ok, _ := s.PendingBindRemove(ctx, "BBBBBB"); !ok {
			t.Fatal("not removed")
		}
		if v, _ := s.SettingGet(ctx, "bind-home:BBBBBB"); v != "" || scalar(t, s.DB, "SELECT count(*) FROM settings WHERE key = 'bind-home:BBBBBB'") != "0" {
			t.Fatal("the home wish outlived its code")
		}
		if gone, _ := s.PendingBindRemove(ctx, "BBBBBB"); gone {
			t.Fatal("removed twice")
		}
		if err := s.PendingBindsPurgeExpired(ctx, 11); err != nil {
			t.Fatal(err)
		}
		list, _ := s.PendingBinds(ctx)
		if len(list) != 1 || list[0].Code != "CCCCCC" || scalar(t, s.DB, "SELECT count(*) FROM settings WHERE key LIKE 'bind-home:%'") != "1" { // AAAAAA expired at 11: it and its home wish went
			t.Fatalf("%+v", list)
		}
	})
	t.Run("Given cards Feishu could not take / When asked for, failed, removed or swept / Then an item is due at once, later after a failed try, gone once sent; one that outlived its half hour is neither due nor kept", func(t *testing.T) {
		s := newStore(t)
		spec := json.RawMessage(`{"title":"x","paragraphs":[]}`)
		id, err := s.OutboxAdd(ctx, OutboxItem{Profile: "rex", ChatID: "oc_a", Spec: spec, Log: "sent", BlockID: strp("block:aaa"), UpdatedAt: strp("2026-11-29T10:00:00Z")}, 1000)
		if err != nil || id == 0 {
			t.Fatal(err)
		}
		s.OutboxAdd(ctx, OutboxItem{Profile: "rex", ChatID: "oc_b", Spec: spec, Log: "old"}, -2_000_000) // kept before the item's half hour began
		if n, _ := s.OutboxPending(ctx); n != 2 {
			t.Fatal("two cards kept")
		}
		due, _ := s.OutboxDue(ctx, 1000)
		if len(due) != 1 || due[0].ID != id || due[0].Profile != "rex" || *due[0].BlockID != "block:aaa" || *due[0].UpdatedAt != "2026-11-29T10:00:00Z" || due[0].Attempts != 0 {
			t.Fatalf("%+v", due)
		}
		if err := s.OutboxFailed(ctx, due[0], 16000); err != nil {
			t.Fatal(err)
		}
		if due, _ = s.OutboxDue(ctx, 15000); len(due) != 0 {
			t.Fatal("due before its retry")
		}
		if due, _ = s.OutboxDue(ctx, 16000); len(due) != 1 || due[0].Attempts != 1 {
			t.Fatalf("%+v", due)
		}
		if err := s.OutboxRemove(ctx, due[0]); err != nil {
			t.Fatal(err)
		}
		if due, _ = s.OutboxDue(ctx, 16000); len(due) != 0 {
			t.Fatal("still due")
		}
		if n, _ := s.OutboxPending(ctx); n != 1 {
			t.Fatal("the old card is still kept")
		}
		if n, err := s.OutboxDropExpired(ctx, 1000+OutboxLifetimeMS); n != 1 || err != nil {
			t.Fatalf("swept %d %v", n, err)
		}
		if n, _ := s.OutboxPending(ctx); n != 0 {
			t.Fatal("still kept")
		}
	})
	t.Run("Given a kept card / When the store is closed and opened again / Then it is still there", func(t *testing.T) {
		path := tmpPath(t)
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		id, err := s.OutboxAdd(ctx, OutboxItem{Profile: "rex", ChatID: "oc_a", Spec: json.RawMessage(`{"title":"x","paragraphs":[]}`), Log: "sent"}, 1000)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if due, _ := s.OutboxDue(ctx, 1000); len(due) != 1 || due[0].ID != id {
			t.Fatalf("%+v", due)
		}
	})
	t.Run("Given the monitor switch / When set / Then it is a setting named monitor, on or off", func(t *testing.T) {
		s := newStore(t)
		if on, _ := s.MonitorGet(ctx); on {
			t.Fatal("off by default")
		}
		if err := s.MonitorSet(ctx, true); err != nil {
			t.Fatal(err)
		}
		if on, _ := s.MonitorGet(ctx); !on || scalar(t, s.DB, "SELECT value FROM settings WHERE key = 'monitor'") != "on" {
			t.Fatal("not on")
		}
		if err := s.MonitorSet(ctx, false); err != nil {
			t.Fatal(err)
		}
		if on, _ := s.MonitorGet(ctx); on {
			t.Fatal("not off")
		}
	})
	t.Run("Given `:memory:` / When opened / Then it is one database, whatever the pool", func(t *testing.T) {
		s, err := Open(":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		mustBind(t, s, BindInput{Profile: "rex", ChatID: "oc_a", BlockID: "block:aaa", SessionID: session, Path: "/p"})
		if v := scalar(t, s.DB, "PRAGMA user_version"); v != "4" {
			t.Fatal("v" + v)
		}
	})
}
