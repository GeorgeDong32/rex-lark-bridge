package db

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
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

// pendingCode registers a bind code for one tab, the way `rex-lark bind` leaves it in the file.
func pendingCode(t *testing.T, s *Store, code string) {
	t.Helper()
	block, sess := "block:redeem", session
	p := PendingBind{Code: code, Profile: "rex", Mode: "inject", BlockID: &block, SessionID: &sess, Path: "/tmp/redeem", ExpiresAt: now() + 600_000}
	if err := s.PendingBindAdd(context.Background(), p); err != nil {
		t.Fatal(err)
	}
}

// redeem is what the chat's `bind` command does for one chat: read the code's row, then hand it to Bind.
func redeem(s *Store, code, chatID string) (BindResult, error) {
	p, err := s.PendingBindGet(context.Background(), code)
	if err != nil {
		return BindResult{}, err
	}
	if p == nil {
		return BindResult{Reason: "gone before inspection"}, nil
	}
	return s.Bind(context.Background(), BindInput{Profile: p.Profile, ChatID: chatID, Pending: p})
}

// oneWinner checks what two redeemers of one code left behind: one binding, one refusal that says why, no code.
func oneWinner(t *testing.T, s *Store, code string, results [2]BindResult, chats [2]string, bindings int) {
	t.Helper()
	bound := 0
	for i, r := range results {
		if r.OK {
			bound++
			if r.Binding == nil || r.Binding.ChatID != chats[i] {
				t.Fatalf("%s bound %+v", chats[i], r.Binding)
			}
		} else if r.Reason == "" {
			t.Fatalf("%s was refused without a reason: %+v", chats[i], r)
		}
	}
	if bound != 1 {
		t.Fatalf("%d of two redeemers bound: %+v", bound, results)
	}
	ctx := context.Background()
	if p, err := s.PendingBindGet(ctx, code); err != nil || p != nil {
		t.Fatalf("the code survived: %+v %v", p, err)
	}
	if bs, err := s.ListBindings(ctx); err != nil || len(bs) != bindings {
		t.Fatalf("%d bindings where %d were expected: %v", len(bs), bindings, err)
	}
}

func openAt(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestBindRedeemOnce(t *testing.T) {
	t.Run("Given one bind code and two connections to the same file / When two chats redeem it at once / Then exactly one of them binds", func(t *testing.T) {
		path := tmpPath(t)
		stores := [2]*Store{openAt(t, path), openAt(t, path)}
		var wins [2]int
		const rounds = 100
		for round := 0; round < rounds; round++ {
			code := fmt.Sprintf("RACE%02d", round)
			chats := [2]string{fmt.Sprintf("oc_%d_a", round), fmt.Sprintf("oc_%d_b", round)}
			pendingCode(t, stores[0], code)
			start := make(chan struct{})
			var results [2]BindResult
			var errs [2]error
			var wg sync.WaitGroup
			for i := range stores {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					results[i], errs[i] = redeem(stores[i], code, chats[i])
				}(i)
			}
			close(start)
			wg.Wait()
			for i := range stores {
				if errs[i] != nil {
					t.Fatalf("round %d, %s: %v", round, chats[i], errs[i])
				}
				if results[i].OK {
					wins[i]++
				}
			}
			oneWinner(t, stores[1], code, results, chats, round+1)
		}
		t.Logf("%d codes redeemed by two connections at once: the first connection won %d, the second %d", rounds, wins[0], wins[1])
	})
}

type redeemReport struct {
	OK     bool
	Reason string
	Chat   string
	Err    string
}

// redeemChild is the second process. `first` says who opens the redeeming transaction first: that side stops
// inside its BEGIN IMMEDIATE, holding the write lock, until `resume` appears, so the other side has read the
// same live code before either of them can delete it.
func redeemChild(args []string) int {
	path, code, chat, ready, goFile, result, holding, resume, inspected, first := args[0], args[1], args[2], args[3], args[4], args[5], args[6], args[7], args[8], args[9]
	report := func(r BindResult, err error) int {
		rep := redeemReport{OK: r.OK, Reason: r.Reason}
		if r.Binding != nil {
			rep.Chat = r.Binding.ChatID
		}
		if err != nil {
			rep.Err = err.Error()
		}
		out, _ := json.Marshal(rep)
		_ = os.WriteFile(result, out, 0o600)
		return 0
	}
	fail := func(err error) int { return report(BindResult{}, err) }
	s, err := Open(path)
	if err != nil {
		return fail(err)
	}
	defer s.Close()
	if first == "child" {
		s.probe = func() {
			_ = os.WriteFile(holding, nil, 0o600)
			for deadline := time.Now().Add(30 * time.Second); ; {
				if _, err := os.Stat(resume); err == nil {
					return
				}
				if time.Now().After(deadline) {
					return
				}
				time.Sleep(time.Millisecond)
			}
		}
	}
	p, err := s.PendingBindGet(context.Background(), code)
	if err != nil {
		return fail(err)
	}
	if first == "child" {
		if p == nil {
			return fail(errors.New("the code was gone before the child looked"))
		}
		if err := os.WriteFile(ready, nil, 0o600); err != nil {
			return fail(err)
		}
	}
	for deadline := time.Now().Add(30 * time.Second); ; {
		if _, err := os.Stat(goFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return fail(errors.New("never told to go"))
		}
		time.Sleep(time.Millisecond)
	}
	if first == "parent" {
		if p == nil {
			return fail(errors.New("the code was gone before the child looked"))
		}
		if err := os.WriteFile(inspected, nil, 0o600); err != nil {
			return fail(err)
		}
	}
	if p == nil {
		return report(BindResult{Reason: "gone before inspection"}, nil)
	}
	r, err := s.Bind(context.Background(), BindInput{Profile: p.Profile, ChatID: chat, Pending: p})
	return report(r, err)
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	var args []string
	for i, a := range os.Args {
		if a == "--" && i+1 < len(os.Args) {
			args = os.Args[i+1:]
		}
	}
	os.Exit(redeemChild(args))
}

func waitForFile(t *testing.T, what, path string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func bindWith(t *testing.T, s *Store, p *PendingBind, chatID string) <-chan BindResult {
	t.Helper()
	done := make(chan BindResult, 1)
	go func() {
		r, err := s.Bind(context.Background(), BindInput{Profile: p.Profile, ChatID: chatID, Pending: p})
		if err != nil {
			t.Errorf("%s: %v", chatID, err)
		}
		done <- r
	}()
	return done
}

func TestBindRedeemAcrossProcesses(t *testing.T) {
	chats := [2]string{"oc_parent", "oc_child"}
	t.Run("Given two processes that have both read the same live bind code / When each redeems it in its own transaction / Then the one that opens the write lock second is refused", func(t *testing.T) {
		for _, first := range []string{"child", "parent"} {
			t.Run("first to open the write lock: "+first, func(t *testing.T) {
				const rounds = 3
				for round := 0; round < rounds; round++ {
					path := tmpPath(t)
					mine := openAt(t, path)
					code := fmt.Sprintf("PROC%02d", round)
					pendingCode(t, mine, code)
					dir := t.TempDir()
					ready, goFile, result := filepath.Join(dir, "ready"), filepath.Join(dir, "go"), filepath.Join(dir, "result")
					holding, resume, inspected := filepath.Join(dir, "holding"), filepath.Join(dir, "resume"), filepath.Join(dir, "inspected")
					cmd := osexec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "--", path, code, chats[1], ready, goFile, result, holding, resume, inspected, first)
					cmd.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1")
					var out bytes.Buffer
					cmd.Stdout, cmd.Stderr = &out, &out
					if err := cmd.Start(); err != nil {
						t.Fatal(err)
					}
					var mineResult BindResult
					if first == "child" {
						waitForFile(t, "the second process", ready)
						if err := os.WriteFile(goFile, nil, 0o600); err != nil {
							t.Fatal(err)
						}
						waitForFile(t, "the second process inside its transaction", holding)
						p, err := mine.PendingBindGet(context.Background(), code)
						if err != nil || p == nil {
							t.Fatalf("this process read the code while the other held the write lock: %+v %v", p, err)
						}
						done := bindWith(t, mine, p, chats[0])
						if err := os.WriteFile(resume, nil, 0o600); err != nil {
							t.Fatal(err)
						}
						mineResult = <-done
					} else {
						mineHolding := filepath.Join(dir, "mine-holding")
						mine.probe = func() {
							_ = os.WriteFile(mineHolding, nil, 0o600)
							waitForFile(t, "the go-ahead for this process", resume)
						}
						p, err := mine.PendingBindGet(context.Background(), code)
						if err != nil || p == nil {
							t.Fatalf("this process read the code: %+v %v", p, err)
						}
						done := bindWith(t, mine, p, chats[0])
						waitForFile(t, "this process inside its transaction", mineHolding)
						if err := os.WriteFile(goFile, nil, 0o600); err != nil {
							t.Fatal(err)
						}
						waitForFile(t, "the second process to read the code", inspected)
						if err := os.WriteFile(resume, nil, 0o600); err != nil {
							t.Fatal(err)
						}
						mineResult = <-done
					}
					if err := cmd.Wait(); err != nil {
						t.Fatalf("the second process: %v\n%s", err, out.String())
					}
					raw, err := os.ReadFile(result)
					if err != nil {
						t.Fatalf("the second process left no result: %v\n%s", err, out.String())
					}
					var theirs redeemReport
					if err := json.Unmarshal(raw, &theirs); err != nil || theirs.Err != "" {
						t.Fatalf("the second process: %v %q %s", err, raw, out.String())
					}
					results := [2]BindResult{mineResult, {OK: theirs.OK, Reason: theirs.Reason}}
					if theirs.OK {
						results[1].Binding = &Binding{ChatID: theirs.Chat}
					}
					oneWinner(t, mine, code, results, chats, 1)
					want := 1
					if first == "parent" {
						want = 0
					}
					if !results[want].OK || results[1-want].OK {
						t.Fatalf("the lock order did not decide: %+v", results)
					}
				}
			})
		}
	})
}
