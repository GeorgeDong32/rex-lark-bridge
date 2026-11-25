import { mkdirSync } from "node:fs";
import { dirname } from "node:path";
import { Database } from "bun:sqlite";
import type { BlockStateRow, Route, ThreadRow } from "./types.ts";

export function openDb(path: string): Database {
  mkdirSync(dirname(path), { recursive: true });
  const db = new Database(path, { create: true, strict: true });
  db.exec(`
    PRAGMA journal_mode = WAL;
    CREATE TABLE IF NOT EXISTS workspace_routes (
      path     TEXT PRIMARY KEY,
      chat_id  TEXT NOT NULL,
      label    TEXT,
      bound_at INTEGER NOT NULL
    );
    CREATE TABLE IF NOT EXISTS kv (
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
    -- A block can own one thread per chat (its cwd may move to another route).
    CREATE TABLE IF NOT EXISTS block_threads (
      block_id        TEXT NOT NULL,
      session_id      TEXT NOT NULL,
      block_label     TEXT,
      chat_id         TEXT NOT NULL,
      root_message_id TEXT NOT NULL,
      updated_at      INTEGER NOT NULL,
      PRIMARY KEY (block_id, chat_id)
    );
    CREATE INDEX IF NOT EXISTS idx_block_threads_root ON block_threads(chat_id, root_message_id);
  `);
  return db;
}

export const DEFAULT_CHAT_KEY = "default_chat_id";

export const Routes = {
  list(db: Database): Route[] {
    return db.query("SELECT path, chat_id, label, bound_at FROM workspace_routes ORDER BY length(path) DESC").all() as Route[];
  },
  get(db: Database, path: string): Route | null {
    return (db.query("SELECT path, chat_id, label, bound_at FROM workspace_routes WHERE path = ?").get(path) as Route | null) ?? null;
  },
  add(db: Database, route: { path: string; chatId: string; label: string | null }): void {
    db.query(
      "INSERT INTO workspace_routes (path, chat_id, label, bound_at) VALUES (?, ?, ?, ?) ON CONFLICT(path) DO UPDATE SET chat_id = excluded.chat_id, label = excluded.label, bound_at = excluded.bound_at",
    ).run(route.path, route.chatId, route.label, Date.now());
  },
  remove(db: Database, path: string): boolean {
    return db.query("DELETE FROM workspace_routes WHERE path = ?").run(path).changes > 0;
  },
};

export const Kv = {
  get(db: Database, key: string): string | null {
    const row = db.query("SELECT value FROM kv WHERE key = ?").get(key) as { value: string } | null;
    return row?.value ?? null;
  },
  set(db: Database, key: string, value: string): void {
    db.query("INSERT INTO kv (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value").run(key, value);
  },
  delete(db: Database, key: string): boolean {
    return db.query("DELETE FROM kv WHERE key = ?").run(key).changes > 0;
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

export const Threads = {
  get(db: Database, blockId: string, chatId: string): ThreadRow | null {
    return (db.query("SELECT * FROM block_threads WHERE block_id = ? AND chat_id = ?").get(blockId, chatId) as ThreadRow | null) ?? null;
  },
  findByRoot(db: Database, chatId: string, rootMessageId: string): ThreadRow | null {
    return (db.query("SELECT * FROM block_threads WHERE chat_id = ? AND root_message_id = ?").get(chatId, rootMessageId) as ThreadRow | null) ?? null;
  },
  list(db: Database): ThreadRow[] {
    return db.query("SELECT * FROM block_threads ORDER BY updated_at DESC").all() as ThreadRow[];
  },
  listForBlock(db: Database, blockId: string): ThreadRow[] {
    return db.query("SELECT * FROM block_threads WHERE block_id = ?").all(blockId) as ThreadRow[];
  },
  upsert(db: Database, row: ThreadRow): void {
    db.query(
      `INSERT INTO block_threads (block_id, session_id, block_label, chat_id, root_message_id, updated_at)
       VALUES (?, ?, ?, ?, ?, ?)
       ON CONFLICT(block_id, chat_id) DO UPDATE SET session_id = excluded.session_id, block_label = excluded.block_label,
         root_message_id = excluded.root_message_id, updated_at = excluded.updated_at`,
    ).run(row.block_id, row.session_id, row.block_label, row.chat_id, row.root_message_id, row.updated_at);
  },
  deleteAll(db: Database, blockId: string): void {
    db.query("DELETE FROM block_threads WHERE block_id = ?").run(blockId);
  },
};
