import { chmodSync, existsSync, mkdirSync } from "node:fs";
import { dirname, isAbsolute } from "node:path";
import { Database } from "bun:sqlite";
import type { Binding, BlockStateRow, PendingBind } from "./types.ts";

/**
 * Schema history: v1 is every database written before profiles existed (one identity, keyed by chat_id);
 * v2 keys bindings by (profile, chat_id) and stamps pending binds with their profile. Existing rows
 * become profile `rex`, which is exactly the identity they already had.
 */
const SCHEMA_VERSION = 2;

const CURRENT_SCHEMA = `
  CREATE TABLE IF NOT EXISTS bindings (
    profile    TEXT NOT NULL DEFAULT 'rex',
    chat_id    TEXT NOT NULL,
    block_id   TEXT NOT NULL,
    session_id TEXT NOT NULL,
    path       TEXT NOT NULL,
    label      TEXT,
    bound_at   INTEGER NOT NULL,
    PRIMARY KEY (profile, chat_id)
  );
  CREATE INDEX IF NOT EXISTS idx_bindings_block ON bindings(block_id);
  CREATE TABLE IF NOT EXISTS pending_binds (
    code       TEXT PRIMARY KEY,
    profile    TEXT NOT NULL DEFAULT 'rex',
    block_id   TEXT NOT NULL,
    session_id TEXT NOT NULL,
    path       TEXT NOT NULL,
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
`;

/** v1 → v2: rebuild the two keyed tables with a profile column, every existing row becoming `rex`. */
const MIGRATE_TO_V2 = `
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
`;

function userVersion(db: Database): number {
  return (db.query("PRAGMA user_version").get() as { user_version: number }).user_version;
}

function hasTable(db: Database, name: string): boolean {
  return db.query("SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?").get(name) !== null;
}

function migrate(db: Database): void {
  const version = userVersion(db);
  if (version === SCHEMA_VERSION) return;
  if (version > SCHEMA_VERSION) throw new Error(`state.db 来自更新的 rex-lark（schema v${version}，本版本支持到 v${SCHEMA_VERSION}）`);
  const fresh = version === 0 && !hasTable(db, "bindings");
  db.transaction(() => {
    if (!fresh) db.exec(MIGRATE_TO_V2);
    db.exec(CURRENT_SCHEMA);
    db.exec(`PRAGMA user_version = ${SCHEMA_VERSION}`);
  })();
}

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
  db.exec("PRAGMA journal_mode = WAL;");
  migrate(db);
  return db;
}

export const Bindings = {
  list(db: Database): Binding[] {
    return db.query("SELECT * FROM bindings ORDER BY profile, bound_at").all() as Binding[];
  },
  byChat(db: Database, profile: string, chatId: string): Binding | null {
    return (db.query("SELECT * FROM bindings WHERE profile = ? AND chat_id = ?").get(profile, chatId) as Binding | null) ?? null;
  },
  /** Every chat this tab is bound to, oldest binding first (all under one profile: a tab has one identity). */
  listByBlock(db: Database, blockId: string): Binding[] {
    return db.query("SELECT * FROM bindings WHERE block_id = ? ORDER BY bound_at").all(blockId) as Binding[];
  },
  byBlock(db: Database, blockId: string): Binding | null {
    return (db.query("SELECT * FROM bindings WHERE block_id = ? ORDER BY bound_at DESC LIMIT 1").get(blockId) as Binding | null) ?? null;
  },
  /** Binding a chat to another tab (under the same profile) replaces its previous tab. */
  add(db: Database, b: Omit<Binding, "bound_at">): void {
    db.query(
      `INSERT INTO bindings (profile, chat_id, block_id, session_id, path, label, bound_at) VALUES (?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(profile, chat_id) DO UPDATE SET block_id = excluded.block_id, session_id = excluded.session_id,
         path = excluded.path, label = excluded.label, bound_at = excluded.bound_at`,
    ).run(b.profile, b.chat_id, b.block_id, b.session_id, b.path, b.label, Date.now());
  },
  remove(db: Database, profile: string, chatId: string): boolean {
    return db.query("DELETE FROM bindings WHERE profile = ? AND chat_id = ?").run(profile, chatId).changes > 0;
  },
  /** Every profile's binding for this chat; returns how many went. */
  removeChat(db: Database, chatId: string): number {
    return db.query("DELETE FROM bindings WHERE chat_id = ?").run(chatId).changes;
  },
};

export const Settings = {
  get(db: Database, key: string): string | null {
    return (db.query("SELECT value FROM settings WHERE key = ?").get(key) as { value: string } | null)?.value ?? null;
  },
  set(db: Database, key: string, value: string): void {
    db.query("INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value").run(key, value);
  },
};

export const MONITOR_KEY = "monitor";
/** Machine-wide: when on, locally started turns get their Done card on every binding. */
export const Monitor = {
  get(db: Database): boolean {
    return Settings.get(db, MONITOR_KEY) === "on";
  },
  set(db: Database, on: boolean): void {
    Settings.set(db, MONITOR_KEY, on ? "on" : "off");
  },
};

export const PendingBinds = {
  get(db: Database, code: string): PendingBind | null {
    return (db.query("SELECT * FROM pending_binds WHERE code = ?").get(code) as PendingBind | null) ?? null;
  },
  add(db: Database, p: Omit<PendingBind, "created_at">): void {
    db.query("INSERT INTO pending_binds (code, profile, block_id, session_id, path, label, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)").run(
      p.code,
      p.profile,
      p.block_id,
      p.session_id,
      p.path,
      p.label,
      Date.now(),
      p.expires_at,
    );
  },
  remove(db: Database, code: string): boolean {
    Settings.set(db, `bind-home:${code}`, "0");
    return db.query("DELETE FROM pending_binds WHERE code = ?").run(code).changes > 0;
  },
  list(db: Database): PendingBind[] {
    return db.query("SELECT * FROM pending_binds ORDER BY created_at DESC").all() as PendingBind[];
  },
  /** `rex-lark bind --home`: the chat that redeems the code becomes its tab's home channel. */
  wantsHome(db: Database, code: string): boolean {
    return Settings.get(db, `bind-home:${code}`) === "1";
  },
  setWantsHome(db: Database, code: string): void {
    Settings.set(db, `bind-home:${code}`, "1");
  },
  purgeExpired(db: Database, now = Date.now()): void {
    db.query("DELETE FROM pending_binds WHERE expires_at < ?").run(now);
    db.query("DELETE FROM settings WHERE key LIKE 'bind-home:%' AND substr(key, 11) NOT IN (SELECT code FROM pending_binds)").run();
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
