// A measurement, not a check: the statements internal/db makes on the hot paths, each with its query
// plan and its measured cost on a copy of a real state.db, then one production write through to its COMMIT.
// Run with:
//
//	REX_LARK_DB=<dir with state.db> go test -run TestDBStatementCost ./internal/db -v
//
// Each statement runs inside a transaction that is rolled back, so every one sees the copy's own rows.
package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func percentile(ds []time.Duration, p float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), ds...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

func TestDBStatementCost(t *testing.T) {
	src := os.Getenv("REX_LARK_DB")
	if src == "" {
		t.Skip("a measurement, not a check: set REX_LARK_DB=<dir with state.db>")
	}
	dir := t.TempDir()
	for _, f := range []string{"state.db", "state.db-wal", "state.db-shm"} {
		data, err := os.ReadFile(filepath.Join(src, f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mode, sync string
	var busy, ac int
	s.QueryRow("PRAGMA journal_mode").Scan(&mode)
	s.QueryRow("PRAGMA synchronous").Scan(&sync)
	s.QueryRow("PRAGMA busy_timeout").Scan(&busy)
	s.QueryRow("PRAGMA wal_autocheckpoint").Scan(&ac)
	t.Logf("pragmas: journal_mode=%s synchronous=%s busy_timeout=%d wal_autocheckpoint=%d", mode, sync, busy, ac)
	for _, tbl := range []string{"bindings", "pending_binds", "settings", "block_state", "outbox"} {
		var n int
		s.QueryRow("SELECT count(*) FROM " + tbl).Scan(&n)
		t.Logf("rows %s=%d", tbl, n)
	}

	// A binding and a block the copy really has, so the statements touch real data.
	profile, chat, block, session := "rex", "oc_test", "block:test", "session:test"
	if b, err := s.ListBindings(context.Background()); err == nil && len(b) > 0 {
		first := b[0]
		profile, chat = first.Profile, first.ChatID
		if first.BlockID != nil {
			block = *first.BlockID
		}
		if first.SessionID != nil {
			session = *first.SessionID
		}
	}
	nowMS := now()
	const n = 200
	type stmt struct {
		name string
		run  func(ctx context.Context, q executor) error
		sql  string
		args []any
	}
	stmts := []stmt{
		{"BindingByChat", func(ctx context.Context, q executor) error {
			_, err := scanBinding(q.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM bindings WHERE profile = ? AND chat_id = ?", profile, chat))
			if err == sql.ErrNoRows {
				err = nil
			}
			return err
		}, "SELECT " + bindingColumns + " FROM bindings WHERE profile = ? AND chat_id = ?", []any{profile, chat}},
		{"BindingByBlock", func(ctx context.Context, q executor) error {
			_, err := scanBinding(q.QueryRowContext(ctx, "SELECT "+bindingColumns+" FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at DESC LIMIT 1", block))
			if err == sql.ErrNoRows {
				err = nil
			}
			return err
		}, "SELECT " + bindingColumns + " FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at DESC LIMIT 1", []any{block}},
		{"ListBindings", func(ctx context.Context, q executor) error {
			_, err := queryBindings(ctx, q, "SELECT "+bindingColumns+" FROM bindings ORDER BY profile, bound_at")
			return err
		}, "SELECT " + bindingColumns + " FROM bindings ORDER BY profile, bound_at", nil},
		{"ListBindingsByBlock", func(ctx context.Context, q executor) error {
			_, err := queryBindings(ctx, q, "SELECT "+bindingColumns+" FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at", block)
			return err
		}, "SELECT " + bindingColumns + " FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at", []any{block}},
		{"BlockStateGet", func(ctx context.Context, q executor) error {
			_, err := scanState(q.QueryRowContext(ctx, "SELECT block_id, session_id, last_state, last_status_at, last_notified_at, updated_at FROM block_state WHERE block_id = ?", block))
			if err == sql.ErrNoRows {
				err = nil
			}
			return err
		}, "SELECT block_id, session_id, last_state, last_status_at, last_notified_at, updated_at FROM block_state WHERE block_id = ?", []any{block}},
		{"BlockStateUpsert", func(ctx context.Context, q executor) error {
			_, err := q.ExecContext(ctx, `INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at)
VALUES (?, ?, ?, ?, NULL, ?) ON CONFLICT(block_id) DO UPDATE SET session_id = excluded.session_id, last_state = excluded.last_state, last_status_at = excluded.last_status_at, last_notified_at = COALESCE(excluded.last_notified_at, block_state.last_notified_at), updated_at = excluded.updated_at`, block, session, "working", "2026-12-18T20:00:00.000000+08:00", nowMS)
			return err
		}, `INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at) VALUES (?, ?, ?, ?, NULL, ?) ON CONFLICT(block_id) DO UPDATE SET session_id = excluded.session_id, last_state = excluded.last_state, last_status_at = excluded.last_status_at, last_notified_at = COALESCE(excluded.last_notified_at, block_state.last_notified_at), updated_at = excluded.updated_at`, []any{block, session, "working", "2026-12-18T20:00:00.000000+08:00", nowMS}},
		{"MarkNotified", func(ctx context.Context, q executor) error {
			if _, err := scanState(q.QueryRowContext(ctx, "SELECT block_id, session_id, last_state, last_status_at, last_notified_at, updated_at FROM block_state WHERE block_id = ?", block)); err != nil && err != sql.ErrNoRows {
				return err
			}
			_, err := q.ExecContext(ctx, "UPDATE block_state SET last_notified_at = ?, updated_at = ? WHERE block_id = ?", "2026-12-18T20:00:00.000000+08:00", nowMS, block)
			return err
		}, "UPDATE block_state SET last_notified_at = ?, updated_at = ? WHERE block_id = ?", []any{"2026-12-18T20:00:00.000000+08:00", nowMS, block}},
		{"MonitorGet", func(ctx context.Context, q executor) error {
			var v string
			err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", "monitor").Scan(&v)
			if err == sql.ErrNoRows {
				err = nil
			}
			return err
		}, "SELECT value FROM settings WHERE key = ?", []any{"monitor"}},
		{"MonitorSet", func(ctx context.Context, q executor) error {
			_, err := q.ExecContext(ctx, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", "monitor", "1")
			return err
		}, "INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value", []any{"monitor", "1"}},
		{"HomeGet", func(ctx context.Context, q executor) error {
			var v string
			err := q.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", homeKey(profile, block)).Scan(&v)
			if err == sql.ErrNoRows {
				err = nil
			}
			return err
		}, "SELECT value FROM settings WHERE key = ?", []any{homeKey(profile, block)}},
		{"HomeChatIDs", func(ctx context.Context, q executor) error {
			rows, err := q.QueryContext(ctx, "SELECT value FROM settings WHERE key LIKE 'home:%'")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var v string
				if err := rows.Scan(&v); err != nil {
					return err
				}
			}
			return rows.Err()
		}, "SELECT value FROM settings WHERE key LIKE 'home:%'", nil},
		{"PendingBinds", func(ctx context.Context, q executor) error {
			rows, err := q.QueryContext(ctx, "SELECT code, profile, mode, block_id, session_id, path, label, created_at, expires_at FROM pending_binds ORDER BY created_at DESC")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if _, err := scanPending(rows); err != nil {
					return err
				}
			}
			return rows.Err()
		}, "SELECT code, profile, mode, block_id, session_id, path, label, created_at, expires_at FROM pending_binds ORDER BY created_at DESC", nil},
		{"PendingBindsPurgeExpired", func(ctx context.Context, q executor) error {
			if _, err := q.ExecContext(ctx, "DELETE FROM pending_binds WHERE expires_at < ?", nowMS); err != nil {
				return err
			}
			_, err := q.ExecContext(ctx, "DELETE FROM settings WHERE key LIKE 'bind-home:%' AND substr(key, 11) NOT IN (SELECT code FROM pending_binds)")
			return err
		}, "DELETE FROM pending_binds WHERE expires_at < ?", []any{nowMS}},
		{"OutboxDue", func(ctx context.Context, q executor) error {
			rows, err := q.QueryContext(ctx, "SELECT "+outboxColumns+" FROM outbox WHERE next_retry_at <= ? AND created_at >= ? ORDER BY id", nowMS, nowMS-OutboxLifetimeMS)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if _, err := scanOutbox(rows); err != nil {
					return err
				}
			}
			return rows.Err()
		}, "SELECT " + outboxColumns + " FROM outbox WHERE next_retry_at <= ? AND created_at >= ? ORDER BY id", []any{nowMS, nowMS - OutboxLifetimeMS}},
		{"OutboxPending", func(ctx context.Context, q executor) error {
			var n int
			return q.QueryRowContext(ctx, "SELECT COUNT(*) FROM outbox").Scan(&n)
		}, "SELECT COUNT(*) FROM outbox", nil},
	}

	ctx := context.Background()
	for _, st := range stmts {
		// Plan on a plain connection.
		conn, err := s.DB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		planRows, err := conn.QueryContext(ctx, "EXPLAIN QUERY PLAN "+st.sql, st.args...)
		if err != nil {
			conn.Close()
			t.Fatalf("%s: plan: %v", st.name, err)
		}
		var plan []string
		for planRows.Next() {
			var a, b, c int
			var detail string
			_ = planRows.Scan(&a, &b, &c, &detail)
			plan = append(plan, detail)
		}
		planRows.Close()
		var ds []time.Duration
		for i := 0; i < n; i++ {
			// Roll back so the copy keeps its row count for the next statement.
			if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			err := st.run(ctx, conn)
			ds = append(ds, time.Since(started))
			if err != nil {
				t.Fatalf("%s: %v", st.name, err)
			}
			if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
				t.Fatal(err)
			}
		}
		conn.Close()
		t.Logf("%-24s p50=%-10s p95=%-10s plan=%q", st.name, percentile(ds, .5).Round(time.Microsecond), percentile(ds, .95).Round(time.Microsecond), plan)
	}

	// Autocommit BlockStateUpsert (what handleStatus actually calls) vs transactional s.write COMMIT vs ROLLBACK.
	var upserts, commits, rollbacks []time.Duration
	st, ts := "working", "2026-12-18T20:00:00.000000+08:00"
	for i := 0; i < n; i++ {
		started := time.Now()
		if err := s.BlockStateUpsert(ctx, BlockState{BlockID: block, SessionID: session, LastState: &st, LastStatusAt: &ts}); err != nil {
			t.Fatal(err)
		}
		upserts = append(upserts, time.Since(started))
	}
	for i := 0; i < n; i++ {
		started := time.Now()
		if err := s.write(ctx, func(q executor) error {
			_, err := q.ExecContext(ctx, "INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at) VALUES (?, ?, ?, ?, NULL, ?) ON CONFLICT(block_id) DO UPDATE SET last_state = excluded.last_state, updated_at = excluded.updated_at", block, session, "working", ts, nowMS+int64(i))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		commits = append(commits, time.Since(started))
	}
	for i := 0; i < n; i++ {
		conn, err := s.DB.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			conn.Close()
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at) VALUES (?, ?, ?, ?, NULL, ?) ON CONFLICT(block_id) DO UPDATE SET last_state = excluded.last_state, updated_at = excluded.updated_at", block, session, "working", ts, nowMS+int64(i)); err != nil {
			conn.Close()
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			conn.Close()
			t.Fatal(err)
		}
		rollbacks = append(rollbacks, time.Since(started))
		conn.Close()
	}
	t.Logf("BlockStateUpsert (sync=%s)  p50=%-10s p95=%s", sync, percentile(upserts, .5).Round(time.Microsecond), percentile(upserts, .95).Round(time.Microsecond))
	t.Logf("write+COMMIT (sync=%s)     p50=%-10s p95=%s", sync, percentile(commits, .5).Round(time.Microsecond), percentile(commits, .95).Round(time.Microsecond))
	t.Logf("same body ROLLBACK          p50=%-10s p95=%s", percentile(rollbacks, .5).Round(time.Microsecond), percentile(rollbacks, .95).Round(time.Microsecond))
	walSize, _ := os.Stat(path + "-wal")
	if walSize != nil {
		t.Logf("wal after %d commits+%d rollbacks: %d bytes", n, n, walSize.Size())
	}
}
