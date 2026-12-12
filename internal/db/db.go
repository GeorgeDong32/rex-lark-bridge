// Package db keeps the bridge's state in ~/.config/rex-lark/state.db, the file every earlier release wrote.
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "modernc.org/sqlite"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Schema history: v1 is every database written before profiles existed (one identity, keyed by chat_id);
// v2 keys bindings by (profile, chat_id) and stamps pending binds with their profile, every existing row
// becoming `rex`; v3 adds the delivery mode, so a binding may point at no tab at all (a stream); v4 adds the
// outbox, where a card Feishu could not take waits for a later round.
const schemaVersion = 4

const currentSchema = `
  CREATE TABLE IF NOT EXISTS bindings (
    profile    TEXT NOT NULL DEFAULT 'rex',
    chat_id    TEXT NOT NULL,
    mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
    block_id   TEXT,
    session_id TEXT,
    path       TEXT NOT NULL DEFAULT '',
    label      TEXT,
    bound_at   INTEGER NOT NULL,
    PRIMARY KEY (profile, chat_id)
  );
  CREATE INDEX IF NOT EXISTS idx_bindings_block ON bindings(block_id) WHERE block_id IS NOT NULL;
  CREATE TABLE IF NOT EXISTS pending_binds (
    code       TEXT PRIMARY KEY,
    profile    TEXT NOT NULL DEFAULT 'rex',
    mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
    block_id   TEXT,
    session_id TEXT,
    path       TEXT NOT NULL DEFAULT '',
    label      TEXT,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
  );
  CREATE TABLE IF NOT EXISTS settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
  );
  CREATE TABLE IF NOT EXISTS block_state (
    block_id         TEXT PRIMARY KEY,
    session_id       TEXT NOT NULL,
    last_state       TEXT,
    last_status_at   TEXT,
    last_notified_at TEXT,
    updated_at       INTEGER NOT NULL
  );
  CREATE TABLE IF NOT EXISTS outbox (
    id            INTEGER PRIMARY KEY,
    profile       TEXT NOT NULL,
    chat_id       TEXT NOT NULL,
    payload_json  TEXT NOT NULL,
    log           TEXT NOT NULL,
    block_id      TEXT,
    updated_at    TEXT,
    attempts      INTEGER NOT NULL DEFAULT 0,
    next_retry_at INTEGER NOT NULL,
    created_at    INTEGER NOT NULL
  );`

const migrateToV2 = `
  DROP TABLE IF EXISTS workspace_routes;
  DROP TABLE IF EXISTS kv;
  DROP TABLE IF EXISTS block_threads;
  CREATE TABLE bindings_v2 (
    profile    TEXT NOT NULL DEFAULT 'rex',
    chat_id    TEXT NOT NULL,
    block_id   TEXT NOT NULL,
    session_id TEXT NOT NULL,
    path       TEXT NOT NULL,
    label      TEXT,
    bound_at   INTEGER NOT NULL,
    PRIMARY KEY (profile, chat_id)
  );
  INSERT INTO bindings_v2 (profile, chat_id, block_id, session_id, path, label, bound_at)
    SELECT 'rex', chat_id, block_id, session_id, path, label, bound_at FROM bindings;
  DROP TABLE bindings;
  ALTER TABLE bindings_v2 RENAME TO bindings;
  CREATE TABLE pending_binds_v2 (
    code       TEXT PRIMARY KEY,
    profile    TEXT NOT NULL DEFAULT 'rex',
    block_id   TEXT NOT NULL,
    session_id TEXT NOT NULL,
    path       TEXT NOT NULL,
    label      TEXT,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
  );
  INSERT INTO pending_binds_v2 (code, profile, block_id, session_id, path, label, created_at, expires_at)
    SELECT code, 'rex', block_id, session_id, path, label, created_at, expires_at FROM pending_binds;
  DROP TABLE pending_binds;
  ALTER TABLE pending_binds_v2 RENAME TO pending_binds;
`

const migrateToV3 = `
  CREATE TABLE bindings_v3 (
    profile    TEXT NOT NULL DEFAULT 'rex',
    chat_id    TEXT NOT NULL,
    mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
    block_id   TEXT,
    session_id TEXT,
    path       TEXT NOT NULL DEFAULT '',
    label      TEXT,
    bound_at   INTEGER NOT NULL,
    PRIMARY KEY (profile, chat_id)
  );
  INSERT INTO bindings_v3 (profile, chat_id, mode, block_id, session_id, path, label, bound_at)
    SELECT profile, chat_id, 'inject', block_id, session_id, path, label, bound_at FROM bindings;
  DROP TABLE bindings;
  ALTER TABLE bindings_v3 RENAME TO bindings;
  CREATE TABLE pending_binds_v3 (
    code       TEXT PRIMARY KEY,
    profile    TEXT NOT NULL DEFAULT 'rex',
    mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
    block_id   TEXT,
    session_id TEXT,
    path       TEXT NOT NULL DEFAULT '',
    label      TEXT,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
  );
  INSERT INTO pending_binds_v3 (code, profile, mode, block_id, session_id, path, label, created_at, expires_at)
    SELECT code, profile, 'inject', block_id, session_id, path, label, created_at, expires_at FROM pending_binds;
  DROP TABLE pending_binds;
  ALTER TABLE pending_binds_v3 RENAME TO pending_binds;
`

// OutboxLifetimeMS is how long a card Feishu could not take is still worth sending: after that the state it
// described is history.
const OutboxLifetimeMS = 30 * 60_000

// Store is one handle on state.db; the bridge and the short-lived CLI commands each hold one on the same file.
type Store struct {
	*sql.DB
	turns writesTurn
	// Called once a write holds the lock: how a test sees that this process's writes take turns.
	probe func()
}

// Every write in this process takes its turn before SQLite's own lock: a queue is fair, where SQLite's busy
// handler, which sleeps and tries again, is not, and under a crowd of this process's own writers the few always
// losing the race would outrun busy_timeout. Another process's writer still meets that timeout.
type writesTurn func() func()

var turnstile = sync.Map{}

func writeTurnstile(path string) writesTurn {
	m, _ := turnstile.LoadOrStore(path, &sync.Mutex{})
	return func() func() {
		mu := m.(*sync.Mutex)
		mu.Lock()
		return mu.Unlock
	}
}

func dsn(path string, wal bool) string {
	var u url.URL
	if path == ":memory:" {
		u = url.URL{Scheme: "file", Opaque: ":memory:"}
	} else {
		u = url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	}
	q := url.Values{"_pragma": {"busy_timeout(5000)"}}
	if wal {
		q.Add("_pragma", "journal_mode(WAL)")
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// Open opens the database, bringing an older schema up to the current one; one from a newer rex-lark is refused.
func Open(path string) (*Store, error) {
	if filepath.IsAbs(path) {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		// The store holds live bind codes: owner-only regardless of the umask the process inherited.
		os.Chmod(dir, 0o700)
		for _, f := range []string{path, path + "-wal", path + "-shm"} {
			if _, err := os.Stat(f); err == nil {
				os.Chmod(f, 0o600)
			}
		}
	}
	probe, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, err
	}
	var version int
	if err := probe.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		probe.Close()
		return nil, err
	}
	probe.Close()
	if version > schemaVersion {
		return nil, fmt.Errorf("state.db 来自更新的 rex-lark（schema v%d，本版本支持到 v%d）", version, schemaVersion)
	}
	sq, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return nil, err
	}
	if path == ":memory:" {
		sq.SetMaxOpenConns(1)
	}
	s := &Store{DB: sq, turns: writeTurnstile(path)}
	if version < schemaVersion {
		if err := s.migrate(version); err != nil {
			sq.Close()
			return nil, err
		}
	}
	return s, nil
}

type executor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// write runs `fn` as one write, the lock taken up front, so that another process's write waits for it (within
// `busy_timeout`) instead of landing between its reads and its writes.
func (s *Store) write(ctx context.Context, fn func(q executor) error) (err error) {
	undo := s.turns()
	defer undo()
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	if s.probe != nil {
		s.probe()
	}
	defer func() {
		if err != nil {
			conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()
	if err = fn(conn); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}

func (s *Store) migrate(version int) error {
	return s.write(context.Background(), func(q executor) error {
		fresh := version == 0
		if fresh {
			var n int
			if err := q.QueryRowContext(context.Background(), "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'bindings'").Scan(&n); err != nil {
				return err
			}
			fresh = n == 0
		}
		ctx := context.Background()
		if !fresh {
			if version < 2 {
				if _, err := q.ExecContext(ctx, migrateToV2); err != nil {
					return err
				}
			}
			if version < 3 {
				if _, err := q.ExecContext(ctx, migrateToV3); err != nil {
					return err
				}
			}
		}
		if _, err := q.ExecContext(ctx, currentSchema); err != nil {
			return err
		}
		_, err := q.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion))
		return err
	})
}

func now() int64 { return time.Now().UnixMilli() }

// Binding is a chat bound under one profile: to a Rex tab (inbound is typed into it) or to no tab (a stream).
type Binding struct {
	Profile   string  `json:"profile"`
	ChatID    string  `json:"chat_id"`
	Label     *string `json:"label"`
	BoundAt   int64   `json:"bound_at"`
	Mode      string  `json:"mode"`
	BlockID   *string `json:"block_id"`
	SessionID *string `json:"session_id"`
	Path      string  `json:"path"`
}

func (b Binding) IsStream() bool { return b.Mode == "stream" }
func (b Binding) Block() string  { return deref(b.BlockID) }
func (b Binding) Session() string {
	return deref(b.SessionID)
}

// Name is what to call the binding by: its label, else its tab's workspace.
func (b Binding) Name() string {
	if b.Label != nil {
		return *b.Label
	}
	return b.Path
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

const bindingColumns = "profile, chat_id, label, bound_at, mode, block_id, session_id, path"

func scanBinding(row interface{ Scan(...any) error }) (*Binding, error) {
	var b Binding
	var label, block, sess sql.NullString
	if err := row.Scan(&b.Profile, &b.ChatID, &label, &b.BoundAt, &b.Mode, &block, &sess, &b.Path); err != nil {
		return nil, err
	}
	b.Label = nullString(label)
	if b.Mode == "stream" {
		b.BlockID, b.SessionID, b.Path = nil, nil, ""
	} else {
		b.BlockID, b.SessionID = nullString(block), nullString(sess)
	}
	return &b, nil
}

func nullString(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	s := ns.String
	return &s
}

func nullText(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func (s *Store) ListBindings(ctx context.Context) ([]Binding, error) {
	return queryBindings(ctx, s.DB, "SELECT "+bindingColumns+" FROM bindings ORDER BY profile, bound_at")
}

func queryBindings(ctx context.Context, q executor, query string, args ...any) ([]Binding, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		b, err := scanBinding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

func (s *Store) BindingByChat(ctx context.Context, profile, chatID string) (*Binding, error) {
	return bindingByChat(ctx, s.DB, profile, chatID)
}

func bindingByChat(ctx context.Context, q executor, profile, chatID string) (*Binding, error) {
	b, err := scanBinding(q.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM bindings WHERE profile = ? AND chat_id = ?", profile, chatID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// BindingByBlock: the newest binding of that tab under any profile, or nil for a tab bound to nothing (a stream).
func (s *Store) BindingByBlock(ctx context.Context, blockID string) (*Binding, error) {
	b, err := scanBinding(s.DB.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at DESC LIMIT 1", blockID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// ListBindingsByBlock: every chat this tab is bound to, oldest binding first.
func (s *Store) ListBindingsByBlock(ctx context.Context, blockID string) ([]Binding, error) {
	return queryBindings(ctx, s.DB, "SELECT "+bindingColumns+" FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at", blockID)
}

// BindInput is a binding to be: `Mode` "stream" (no tab) or "inject" (the default, with a tab).
type BindInput struct {
	Profile   string
	ChatID    string
	Pending   *PendingBind
	Now       func() int64
	Mode      string
	BlockID   string
	SessionID string
	Path      string
	Label     *string
}

type BindResult struct {
	OK      bool
	Binding *Binding
	Home    bool
	Reason  string
}

// Bind is the one way a binding comes to be, so the chat's `bind` and `rex-lark bindings add` enforce the
// same rules: a chat has one binding per profile and changes delivery mode only through `unbind`; a tab has
// one identity. Rebinding a chat to another tab takes the old tab's home mark with it.
func (s *Store) Bind(ctx context.Context, in BindInput) (BindResult, error) {
	if in.Now == nil {
		in.Now = now
	}
	var result BindResult
	err := s.write(ctx, func(q executor) error {
		if expected := in.Pending; expected != nil {
			p, err := pendingBindGet(ctx, q, expected.Code)
			if err != nil {
				return err
			}
			if p == nil || p.Profile != in.Profile || p.ExpiresAt <= in.Now() || p.CreatedAt != expected.CreatedAt ||
				p.Mode != expected.Mode || deref(p.BlockID) != deref(expected.BlockID) || deref(p.SessionID) != deref(expected.SessionID) {
				result.Reason = "bind id 无效或已过期，请在目标终端里重新运行 rex-lark bind。"
				return nil
			}
			in.Mode, in.BlockID, in.SessionID = p.Mode, deref(p.BlockID), deref(p.SessionID)
			in.Path, in.Label = p.Path, p.Label
		}
		var err error
		result, err = bindUnlocked(ctx, q, in)
		if err != nil || !result.OK || in.Pending == nil {
			return err
		}
		code := in.Pending.Code
		if _, err := q.ExecContext(ctx, "DELETE FROM pending_binds WHERE code = ?", code); err != nil {
			return err
		}
		result.Home, err = removed(q.ExecContext(ctx, "DELETE FROM settings WHERE key = ? AND value = '1'", "bind-home:"+code))
		if err != nil || !result.Home || result.Binding.IsStream() {
			return err
		}
		return setSetting(ctx, q, homeKey(in.Profile, in.BlockID), in.ChatID)
	})
	if err != nil {
		return BindResult{}, err
	}
	return result, nil
}

func bindUnlocked(ctx context.Context, q executor, in BindInput) (BindResult, error) {
	stream := in.Mode == "stream"
	existing, err := bindingByChat(ctx, q, in.Profile, in.ChatID)
	if err != nil {
		return BindResult{}, err
	}
	if existing != nil && existing.IsStream() != stream {
		what, target := "终端绑定", " stream "
		if existing.IsStream() {
			what, target = " stream 绑定", "终端"
		}
		return BindResult{Reason: fmt.Sprintf("本群已绑定为%s（%s），换成%s绑定前先 unbind。", what, existing.Name(), target)}, nil
	}
	if !stream {
		elsewhere, err := scanBinding(q.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at DESC LIMIT 1", in.BlockID))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return BindResult{}, err
		}
		if elsewhere != nil && elsewhere.Profile != in.Profile {
			return BindResult{Reason: fmt.Sprintf("终端已绑定为 profile %s（%s），一个终端只能有一个身份：先在那个群 unbind。", elsewhere.Profile, elsewhere.Name())}, nil
		}
		if existing != nil && !existing.IsStream() && existing.Block() != in.BlockID {
			var oldHome sql.NullString
			if err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", homeKey(in.Profile, existing.Block())).Scan(&oldHome); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return BindResult{}, err
			}
			if oldHome.Valid && oldHome.String == in.ChatID {
				if _, err := q.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", homeKey(in.Profile, existing.Block())); err != nil {
					return BindResult{}, err
				}
			}
		}
	}
	if err := clearOutbox(ctx, q, in.Profile, in.ChatID); err != nil {
		return BindResult{}, err
	}
	mode, block, sess, path := "inject", nullText(&in.BlockID), nullText(&in.SessionID), in.Path
	if stream {
		mode, block, sess, path = "stream", nil, nil, ""
	}
	_, err = q.ExecContext(ctx, `INSERT INTO bindings (profile, chat_id, mode, block_id, session_id, path, label, bound_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(profile, chat_id) DO UPDATE SET mode = excluded.mode, block_id = excluded.block_id, session_id = excluded.session_id,
         path = excluded.path, label = excluded.label, bound_at = excluded.bound_at`,
		in.Profile, in.ChatID, mode, block, sess, path, nullText(in.Label), in.Now())
	if err != nil {
		return BindResult{}, err
	}
	b, err := bindingByChat(ctx, q, in.Profile, in.ChatID)
	return BindResult{OK: true, Binding: b}, err
}

func (s *Store) RemoveBinding(ctx context.Context, profile, chatID string) (bool, error) {
	var deleted bool
	err := s.write(ctx, func(q executor) error {
		var err error
		deleted, err = removed(q.ExecContext(ctx, "DELETE FROM bindings WHERE profile = ? AND chat_id = ?", profile, chatID))
		if err != nil {
			return err
		}
		return clearOutbox(ctx, q, profile, chatID)
	})
	return deleted && err == nil, err
}

func clearOutbox(ctx context.Context, q executor, profile, chatID string) error {
	_, err := q.ExecContext(ctx, "DELETE FROM outbox WHERE profile = ? AND chat_id = ?", profile, chatID)
	return err
}

func removed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) SettingGet(ctx context.Context, key string) (string, error) {
	var v sql.NullString
	if err := s.DB.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&v); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return v.String, nil
}

func (s *Store) SettingSet(ctx context.Context, key, value string) error {
	defer s.turns()()
	return setSetting(ctx, s.DB, key, value)
}

func setSetting(ctx context.Context, q executor, key, value string) error {
	_, err := q.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, value)
	return err
}

// Monitor is machine-wide: when on, locally started turns get their Done card on every binding.
func (s *Store) MonitorGet(ctx context.Context) (bool, error) {
	v, err := s.SettingGet(ctx, "monitor")
	return v == "on", err
}

func (s *Store) MonitorSet(ctx context.Context, on bool) error {
	if on {
		return s.SettingSet(ctx, "monitor", "on")
	}
	return s.SettingSet(ctx, "monitor", "off")
}

// Home is a property of the tab, kept in settings as `home:<profile>:<block_id>` → chat_id, so it needs no
// schema of its own and leaves with the binding.
func homeKey(profile, blockID string) string { return "home:" + profile + ":" + blockID }

func (s *Store) HomeGet(ctx context.Context, profile, blockID string) (string, error) {
	return s.SettingGet(ctx, homeKey(profile, blockID))
}

func (s *Store) HomeSet(ctx context.Context, profile, blockID, chatID string) error {
	return s.SettingSet(ctx, homeKey(profile, blockID), chatID)
}

func (s *Store) HomeClear(ctx context.Context, profile, blockID string) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", homeKey(profile, blockID))
	return err
}

// HomeClearChat: no tab keeps a chat as home once that chat is unbound.
func (s *Store) HomeClearChat(ctx context.Context, chatID string) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, "DELETE FROM settings WHERE key LIKE 'home:%' AND value = ?", chatID)
	return err
}

func (s *Store) HomeChatIDs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT value FROM settings WHERE key LIKE 'home:%'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		ids = append(ids, v)
	}
	return ids, rows.Err()
}

// PendingBind is a one-time code from `rex-lark bind`, redeemed by `bind <code>` sent to the same profile's bot.
type PendingBind struct {
	Code      string
	Profile   string
	Mode      string
	BlockID   *string
	SessionID *string
	Path      string
	Label     *string
	CreatedAt int64
	ExpiresAt int64
}

func scanPending(row interface{ Scan(...any) error }) (*PendingBind, error) {
	var p PendingBind
	var block, sess, label sql.NullString
	if err := row.Scan(&p.Code, &p.Profile, &p.Mode, &block, &sess, &p.Path, &label, &p.CreatedAt, &p.ExpiresAt); err != nil {
		return nil, err
	}
	p.BlockID, p.SessionID, p.Label = nullString(block), nullString(sess), nullString(label)
	return &p, nil
}

func (s *Store) PendingBindGet(ctx context.Context, code string) (*PendingBind, error) {
	return pendingBindGet(ctx, s.DB, code)
}

func pendingBindGet(ctx context.Context, q executor, code string) (*PendingBind, error) {
	p, err := scanPending(q.QueryRowContext(ctx, "SELECT code, profile, mode, block_id, session_id, path, label, created_at, expires_at FROM pending_binds WHERE code = ?", code))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (s *Store) PendingBindAdd(ctx context.Context, p PendingBind) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, "INSERT INTO pending_binds (code, profile, mode, block_id, session_id, path, label, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
		p.Code, p.Profile, p.Mode, nullText(p.BlockID), nullText(p.SessionID), p.Path, nullText(p.Label), now(), p.ExpiresAt)
	return err
}

// PendingBindRemove takes the code's home wish with it.
func (s *Store) PendingBindRemove(ctx context.Context, code string) (bool, error) {
	defer s.turns()()
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", "bind-home:"+code); err != nil {
		return false, err
	}
	return removed(s.DB.ExecContext(ctx, "DELETE FROM pending_binds WHERE code = ?", code))
}

func (s *Store) PendingBinds(ctx context.Context) ([]PendingBind, error) {
	rows, err := s.DB.QueryContext(ctx, "SELECT code, profile, mode, block_id, session_id, path, label, created_at, expires_at FROM pending_binds ORDER BY created_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingBind
	for rows.Next() {
		p, err := scanPending(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// PendingBindWantsHome: `rex-lark bind --home`, the chat that redeems the code becomes its tab's home channel.
func (s *Store) PendingBindWantsHome(ctx context.Context, code string) (bool, error) {
	v, err := s.SettingGet(ctx, "bind-home:"+code)
	return v == "1", err
}

func (s *Store) PendingBindSetWantsHome(ctx context.Context, code string) error {
	return s.SettingSet(ctx, "bind-home:"+code, "1")
}

func (s *Store) PendingBindsPurgeExpired(ctx context.Context, nowMS int64) error {
	defer s.turns()()
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM pending_binds WHERE expires_at < ?", nowMS); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(ctx, "DELETE FROM settings WHERE key LIKE 'bind-home:%' AND substr(key, 11) NOT IN (SELECT code FROM pending_binds)")
	return err
}

// BlockState is what the bridge last saw of a tab and last told Feishu about it.
type BlockState struct {
	BlockID        string
	SessionID      string
	LastState      *string
	LastStatusAt   *string
	LastNotifiedAt *string
	UpdatedAt      int64
}

func scanState(row interface{ Scan(...any) error }) (*BlockState, error) {
	var st BlockState
	var state, statusAt, notifiedAt sql.NullString
	if err := row.Scan(&st.BlockID, &st.SessionID, &state, &statusAt, &notifiedAt, &st.UpdatedAt); err != nil {
		return nil, err
	}
	st.LastState, st.LastStatusAt, st.LastNotifiedAt = nullString(state), nullString(statusAt), nullString(notifiedAt)
	return &st, nil
}

func (s *Store) BlockStateGet(ctx context.Context, blockID string) (*BlockState, error) {
	st, err := scanState(s.DB.QueryRowContext(ctx, "SELECT block_id, session_id, last_state, last_status_at, last_notified_at, updated_at FROM block_state WHERE block_id = ?", blockID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return st, err
}

func (s *Store) BlockStateUpsert(ctx context.Context, row BlockState) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, `INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?)
       ON CONFLICT(block_id) DO UPDATE SET session_id = excluded.session_id, last_state = excluded.last_state,
         last_status_at = excluded.last_status_at,
         last_notified_at = COALESCE(excluded.last_notified_at, block_state.last_notified_at),
         updated_at = excluded.updated_at`,
		row.BlockID, row.SessionID, nullText(row.LastState), nullText(row.LastStatusAt), nil, now())
	return err
}

// MarkNotified records that a card went out for the state that was current when it was queued. The row's state
// and status time are left alone: a newer event may have written them while the card was in flight. The time
// only moves forward: a card kept in the outbox and sent late must not undo the record of a newer one.
func (s *Store) MarkNotified(ctx context.Context, blockID, notifiedAt string) error {
	defer s.turns()()
	current, err := s.BlockStateGet(ctx, blockID)
	if err != nil || current == nil {
		return err
	}
	if current.LastNotifiedAt != nil && !before(*current.LastNotifiedAt, notifiedAt) {
		return nil
	}
	_, err = s.DB.ExecContext(ctx, "UPDATE block_state SET last_notified_at = ?, updated_at = ? WHERE block_id = ?", notifiedAt, now(), blockID)
	return err
}

// before says whether `a` is older than `b`; what cannot be read as a time is older than anything.
func before(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA != nil || errB != nil {
		return true
	}
	return ta.Before(tb)
}

func (s *Store) BlockStateDelete(ctx context.Context, blockID string) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, "DELETE FROM block_state WHERE block_id = ?", blockID)
	return err
}

// OutboxItem is a card Feishu could not take; `Spec` is the card as it was queued.
type OutboxItem struct {
	ID          int64
	Profile     string
	ChatID      string
	Spec        json.RawMessage
	Log         string
	BlockID     *string
	UpdatedAt   *string
	Attempts    int64
	NextRetryAt int64
	CreatedAt   int64
	BoundAt     *int64 // Enqueue only. A failed post must not recreate a card after its binding changed.
}

func scanOutbox(row interface{ Scan(...any) error }) (*OutboxItem, error) {
	var it OutboxItem
	var spec, block, updated sql.NullString
	if err := row.Scan(&it.ID, &it.Profile, &it.ChatID, &spec, &it.Log, &block, &updated, &it.Attempts, &it.NextRetryAt, &it.CreatedAt); err != nil {
		return nil, err
	}
	it.Spec, it.BlockID, it.UpdatedAt = json.RawMessage(spec.String), nullString(block), nullString(updated)
	return &it, nil
}

const outboxColumns = "id, profile, chat_id, payload_json, log, block_id, updated_at, attempts, next_retry_at, created_at"

// OutboxAdd returns the queued card's id, or zero if its binding changed during the post.
func (s *Store) OutboxAdd(ctx context.Context, item OutboxItem, nowMS int64) (int64, error) {
	defer s.turns()()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO outbox (profile, chat_id, payload_json, log, block_id, updated_at, attempts, next_retry_at, created_at)
		SELECT ?1, ?2, ?3, ?4, ?5, ?6, 0, ?7, ?7
		WHERE ?8 IS NULL OR EXISTS (SELECT 1 FROM bindings WHERE profile = ?1 AND chat_id = ?2 AND mode = 'inject' AND block_id = ?5 AND bound_at = ?8)`,
		item.Profile, item.ChatID, string(item.Spec), item.Log, nullText(item.BlockID), nullText(item.UpdatedAt), nowMS, item.BoundAt)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	return res.LastInsertId()
}

// OutboxDue is what is to be sent now, oldest first.
func (s *Store) OutboxDue(ctx context.Context, nowMS int64) ([]OutboxItem, error) {
	return s.outboxList(ctx, "SELECT "+outboxColumns+" FROM outbox WHERE next_retry_at <= ? AND created_at >= ? ORDER BY id", nowMS, nowMS-OutboxLifetimeMS)
}

func (s *Store) outboxList(ctx context.Context, query string, args ...any) ([]OutboxItem, error) {
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxItem
	for rows.Next() {
		it, err := scanOutbox(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

func (s *Store) OutboxPending(ctx context.Context) (int64, error) {
	var n int64
	err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM outbox").Scan(&n)
	return n, err
}

// SQLite can reuse a deleted row id while a retry is in flight.
const outboxMatch = "id = ? AND profile = ? AND chat_id = ? AND created_at = ? AND block_id IS ? AND updated_at IS ?"

func (item OutboxItem) matchArgs() []any {
	return []any{item.ID, item.Profile, item.ChatID, item.CreatedAt, item.BlockID, item.UpdatedAt}
}

func (s *Store) OutboxCanRetry(ctx context.Context, item OutboxItem) (bool, error) {
	var ok bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM outbox WHERE `+outboxMatch+` AND EXISTS (
			SELECT 1 FROM bindings b WHERE b.profile = outbox.profile AND b.chat_id = outbox.chat_id
			AND b.mode = 'inject' AND b.bound_at <= outbox.created_at
			AND (outbox.block_id IS NULL OR b.block_id = outbox.block_id)
		)
	)`, item.matchArgs()...).Scan(&ok)
	return ok, err
}

func (s *Store) OutboxFailed(ctx context.Context, item OutboxItem, nextRetryAt int64) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, "UPDATE outbox SET attempts = attempts + 1, next_retry_at = ? WHERE "+outboxMatch,
		append([]any{nextRetryAt}, item.matchArgs()...)...)
	return err
}

func (s *Store) OutboxRemove(ctx context.Context, item OutboxItem) error {
	defer s.turns()()
	_, err := s.DB.ExecContext(ctx, "DELETE FROM outbox WHERE "+outboxMatch, item.matchArgs()...)
	return err
}

// OutboxDropExpired forgets what outlived its life and says how many went.
func (s *Store) OutboxDropExpired(ctx context.Context, nowMS int64) (int64, error) {
	defer s.turns()()
	res, err := s.DB.ExecContext(ctx, "DELETE FROM outbox WHERE created_at < ?", nowMS-OutboxLifetimeMS)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
