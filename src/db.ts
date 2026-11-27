import { chmodSync, existsSync, mkdirSync } from "node:fs";
import { dirname, isAbsolute } from "node:path";
import { Database } from "bun:sqlite";
import type { Binding, BlockStateRow, PendingBind } from "./types.ts";

export function openDb(path: string): Database {
  if (isAbsolute(path)) {
    mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
    try {
      // The store holds live bind codes: owner-only regardless of the umask the process inherited.
      chmodSync(dirname(path), 0o700);
      for (const f of [path, `${path}-wal`, `${path}-shm`]) if (existsSync(f)) chmodSync(f, 0o600);
    } catch {
      // best effort; the files are still protected by the umask set at startup
    }
  }
  const db = new Database(path, { create: true, strict: true });
  db.exec(`
    PRAGMA journal_mode = WAL;
    -- One chat is bound to exactly one Rex block (the tab that ran \`rex-lark bind\`).
    CREATE TABLE IF NOT EXISTS bindings (
      chat_id   TEXT PRIMARY KEY,
      block_id  TEXT NOT NULL,
      session_id TEXT NOT NULL,
      path      TEXT NOT NULL,
      label     TEXT,
      bound_at  INTEGER NOT NULL
    );
    CREATE INDEX IF NOT EXISTS idx_bindings_block ON bindings(block_id);
    -- One-time codes printed by \`rex-lark bind\` and redeemed with "@bot bind <code>".
    CREATE TABLE IF NOT EXISTS pending_binds (
      code      TEXT PRIMARY KEY,
      block_id  TEXT NOT NULL,
      session_id TEXT NOT NULL,
      path      TEXT NOT NULL,
      label     TEXT,
      created_at INTEGER NOT NULL,
      expires_at INTEGER NOT NULL
    );
    CREATE TABLE IF NOT EXISTS block_state (
      block_id         TEXT PRIMARY KEY,
      session_id       TEXT NOT NULL,
      last_state       TEXT,
      last_status_at   TEXT,
      last_notified_at TEXT,
      updated_at       INTEGER NOT NULL
    );
    DROP TABLE IF EXISTS workspace_routes;
    DROP TABLE IF EXISTS kv;
    DROP TABLE IF EXISTS block_threads;
  `);
  // Added after the first release: existing stores get the column in place.
  const cols = db.query("PRAGMA table_info(bindings)").all().map((c) => (c as { name: string }).name);
  if (!cols.includes("monitored")) db.exec("ALTER TABLE bindings ADD COLUMN monitored INTEGER NOT NULL DEFAULT 0");
  return db;
}

export const Bindings = {
  list(db: Database): Binding[] {
    return db.query("SELECT * FROM bindings ORDER BY bound_at").all() as Binding[];
  },
  byChat(db: Database, chatId: string): Binding | null {
    return (db.query("SELECT * FROM bindings WHERE chat_id = ?").get(chatId) as Binding | null) ?? null;
  },
  byBlock(db: Database, blockId: string): Binding | null {
    return (db.query("SELECT * FROM bindings WHERE block_id = ?").get(blockId) as Binding | null) ?? null;
  },
  /** Binding a chat to another tab replaces its previous tab. */
  /** Rebinding a chat moves it to another terminal and resets the monitor switch. */
  add(db: Database, b: Omit<Binding, "bound_at" | "monitored">): void {
    db.query(
      `INSERT INTO bindings (chat_id, block_id, session_id, path, label, bound_at, monitored) VALUES (?, ?, ?, ?, ?, ?, 0)
       ON CONFLICT(chat_id) DO UPDATE SET block_id = excluded.block_id, session_id = excluded.session_id,
         path = excluded.path, label = excluded.label, bound_at = excluded.bound_at, monitored = 0`,
    ).run(b.chat_id, b.block_id, b.session_id, b.path, b.label, Date.now());
  },
  /** `rex-lark monitor on`: Done cards for locally started turns too. */
  setMonitored(db: Database, chatId: string, on: boolean): boolean {
    return db.query("UPDATE bindings SET monitored = ? WHERE chat_id = ?").run(on ? 1 : 0, chatId).changes > 0;
  },
  remove(db: Database, chatId: string): boolean {
    return db.query("DELETE FROM bindings WHERE chat_id = ?").run(chatId).changes > 0;
  },
};

export const PendingBinds = {
  get(db: Database, code: string): PendingBind | null {
    return (db.query("SELECT * FROM pending_binds WHERE code = ?").get(code) as PendingBind | null) ?? null;
  },
  add(db: Database, p: Omit<PendingBind, "created_at">): void {
    db.query("INSERT INTO pending_binds (code, block_id, session_id, path, label, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?)").run(
      p.code,
      p.block_id,
      p.session_id,
      p.path,
      p.label,
      Date.now(),
      p.expires_at,
    );
  },
  remove(db: Database, code: string): boolean {
    return db.query("DELETE FROM pending_binds WHERE code = ?").run(code).changes > 0;
  },
  list(db: Database): PendingBind[] {
    return db.query("SELECT * FROM pending_binds ORDER BY created_at DESC").all() as PendingBind[];
  },
  purgeExpired(db: Database, now = Date.now()): void {
    db.query("DELETE FROM pending_binds WHERE expires_at < ?").run(now);
  },
};

export const BlockState = {
  get(db: Database, blockId: string): BlockStateRow | null {
    return (db.query("SELECT * FROM block_state WHERE block_id = ?").get(blockId) as BlockStateRow | null) ?? null;
  },
  upsert(db: Database, row: { blockId: string; sessionId: string; lastState: string | null; lastStatusAt: string | null; lastNotifiedAt?: string | null }): void {
    const prev = BlockState.get(db, row.blockId);
    db.query(
      `INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?)
       ON CONFLICT(block_id) DO UPDATE SET session_id = excluded.session_id, last_state = excluded.last_state,
         last_status_at = excluded.last_status_at,
         last_notified_at = COALESCE(excluded.last_notified_at, block_state.last_notified_at),
         updated_at = excluded.updated_at`,
    ).run(row.blockId, row.sessionId, row.lastState, row.lastStatusAt, row.lastNotifiedAt ?? prev?.last_notified_at ?? null, Date.now());
  },
  delete(db: Database, blockId: string): void {
    db.query("DELETE FROM block_state WHERE block_id = ?").run(blockId);
  },
};
