import { chmodSync, existsSync, mkdirSync } from "node:fs";
import { dirname, isAbsolute } from "node:path";
import { Database } from "bun:sqlite";
import type { Binding, BlockStateRow, InjectBinding, PendingBind } from "./types.ts";
import { Home } from "./bridge/channels.ts";
import type { CardSpec } from "./bridge/cards.ts";

/**
 * Schema history: v1 is every database written before profiles existed (one identity, keyed by chat_id);
 * v2 keys bindings by (profile, chat_id) and stamps pending binds with their profile, every existing row
 * becoming `rex`; v3 adds the delivery mode, so a binding may point at no tab at all (a stream); v4 adds the
 * outbox, where a card Feishu could not take waits for a later round.
 */
const SCHEMA_VERSION = 4;

const CURRENT_SCHEMA = `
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
  );
`;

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

const MIGRATE_TO_V3 = `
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
`;

/**
 * Run `fn` as one write, the lock taken up front, so that another process's write waits for it (within
 * `busy_timeout`) instead of landing between its reads and its writes.
 */
function writeTransaction<T>(db: Database, fn: () => T): T {
  db.exec("BEGIN IMMEDIATE");
  try {
    const out = fn();
    db.exec("COMMIT");
    return out;
  } catch (err) {
    db.exec("ROLLBACK");
    throw err;
  }
}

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
    if (!fresh) {
      if (version < 2) db.exec(MIGRATE_TO_V2);
      if (version < 3) db.exec(MIGRATE_TO_V3);
    }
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
  // The bridge and the short-lived CLI commands write the same file: a writer that meets the lock waits instead of failing.
  db.exec("PRAGMA busy_timeout = 5000;");
  migrate(db);
  return db;
}

type Row = Record<string, unknown>;

function toBinding(r: Row): Binding {
  const base = { profile: r.profile as string, chat_id: r.chat_id as string, label: (r.label as string | null) ?? null, bound_at: Number(r.bound_at) };
  return r.mode === "stream"
    ? { ...base, mode: "stream", block_id: null, session_id: null, path: "" }
    : { ...base, mode: "inject", block_id: r.block_id as string, session_id: r.session_id as string, path: r.path as string };
}

function toPending(r: Row): PendingBind {
  return {
    code: r.code as string,
    profile: r.profile as string,
    mode: r.mode === "stream" ? "stream" : "inject",
    block_id: (r.block_id as string | null) ?? null,
    session_id: (r.session_id as string | null) ?? null,
    path: r.path as string,
    label: (r.label as string | null) ?? null,
    created_at: Number(r.created_at),
    expires_at: Number(r.expires_at),
  };
}

export type InjectBindingInput = Omit<InjectBinding, "bound_at" | "mode"> & { mode?: "inject" };
export type StreamBindingInput = { profile: string; chat_id: string; mode: "stream"; label: string | null };
export type BindInput = InjectBindingInput | StreamBindingInput;
export type BindResult = { ok: true; binding: Binding } | { ok: false; reason: string };

export const Bindings = {
  list(db: Database): Binding[] {
    return (db.query("SELECT * FROM bindings ORDER BY profile, bound_at").all() as Row[]).map(toBinding);
  },
  byChat(db: Database, profile: string, chatId: string): Binding | null {
    const row = db.query("SELECT * FROM bindings WHERE profile = ? AND chat_id = ?").get(profile, chatId) as Row | null;
    return row ? toBinding(row) : null;
  },
  byBlock(db: Database, blockId: string): InjectBinding | null {
    const row = db.query("SELECT * FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at DESC LIMIT 1").get(blockId) as Row | null;
    return row ? (toBinding(row) as InjectBinding) : null;
  },
  /** Every chat this tab is bound to, oldest binding first (all under one profile: a tab has one identity). */
  listByBlock(db: Database, blockId: string): InjectBinding[] {
    return (db.query("SELECT * FROM bindings WHERE mode = 'inject' AND block_id = ? ORDER BY bound_at").all(blockId) as Row[]).map(
      (r) => toBinding(r) as InjectBinding,
    );
  },
  /**
   * The one way a binding comes to be, so the chat's `bind` and `rex-lark bindings add` enforce the
   * same rules: a chat has one binding per profile and changes delivery mode only through `unbind`;
   * a tab has one identity. Rebinding a chat to another tab takes the old tab's home mark with it.
   */
  bind(db: Database, b: BindInput): BindResult {
    return writeTransaction(db, () => Bindings.bindUnlocked(db, b));
  },
  /** `bind`, for a caller that already holds the write lock. */
  bindUnlocked(db: Database, b: BindInput): BindResult {
    const stream = b.mode === "stream";
    const existing = Bindings.byChat(db, b.profile, b.chat_id);
    if (existing && (existing.mode === "stream") !== stream) {
      return {
        ok: false,
        reason:
          existing.mode === "inject"
            ? `本群已绑定为终端绑定（${existing.label ?? existing.path}），换成 stream 绑定前先 unbind。`
            : `本群已绑定为 stream 绑定（${existing.label ?? ""}），换成终端绑定前先 unbind。`,
      };
    }
    if (!stream) {
      const elsewhere = Bindings.byBlock(db, b.block_id);
      if (elsewhere && elsewhere.profile !== b.profile) {
        return {
          ok: false,
          reason: `终端已绑定为 profile ${elsewhere.profile}（${elsewhere.label ?? elsewhere.path}），一个终端只能有一个身份：先在那个群 unbind。`,
        };
      }
      if (existing?.mode === "inject" && existing.block_id !== b.block_id && Home.get(db, b.profile, existing.block_id) === b.chat_id)
        Home.clear(db, b.profile, existing.block_id);
    }
    db.query(
      `INSERT INTO bindings (profile, chat_id, mode, block_id, session_id, path, label, bound_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(profile, chat_id) DO UPDATE SET mode = excluded.mode, block_id = excluded.block_id, session_id = excluded.session_id,
         path = excluded.path, label = excluded.label, bound_at = excluded.bound_at`,
    ).run(
      b.profile,
      b.chat_id,
      stream ? "stream" : "inject",
      stream ? null : b.block_id,
      stream ? null : b.session_id,
      stream ? "" : b.path,
      b.label,
      Date.now(),
    );
    return { ok: true, binding: Bindings.byChat(db, b.profile, b.chat_id)! };
  },
  remove(db: Database, profile: string, chatId: string): boolean {
    return db.query("DELETE FROM bindings WHERE profile = ? AND chat_id = ?").run(profile, chatId).changes > 0;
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
    const row = db.query("SELECT * FROM pending_binds WHERE code = ?").get(code) as Row | null;
    return row ? toPending(row) : null;
  },
  add(db: Database, p: Omit<PendingBind, "created_at">): void {
    db.query(
      "INSERT INTO pending_binds (code, profile, mode, block_id, session_id, path, label, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
    ).run(p.code, p.profile, p.mode, p.block_id, p.session_id, p.path, p.label, Date.now(), p.expires_at);
  },
  remove(db: Database, code: string): boolean {
    db.query("DELETE FROM settings WHERE key = ?").run(`bind-home:${code}`);
    return db.query("DELETE FROM pending_binds WHERE code = ?").run(code).changes > 0;
  },
  list(db: Database): PendingBind[] {
    return (db.query("SELECT * FROM pending_binds ORDER BY created_at DESC").all() as Row[]).map(toPending);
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
  upsert(db: Database, row: { blockId: string; sessionId: string; lastState: string | null; lastStatusAt: string | null }): void {
    db.query(
      `INSERT INTO block_state (block_id, session_id, last_state, last_status_at, last_notified_at, updated_at)
       VALUES (?, ?, ?, ?, ?, ?)
       ON CONFLICT(block_id) DO UPDATE SET session_id = excluded.session_id, last_state = excluded.last_state,
         last_status_at = excluded.last_status_at,
         last_notified_at = COALESCE(excluded.last_notified_at, block_state.last_notified_at),
         updated_at = excluded.updated_at`,
    ).run(row.blockId, row.sessionId, row.lastState, row.lastStatusAt, null, Date.now());
  },
  /**
   * A card went out for the state that was current when it was queued. The row's state and status time are left
   * alone: a newer event may have written them while the card was in flight. The time only moves forward: a card
   * kept in the outbox and sent late must not undo the record of a newer one.
   */
  markNotified(db: Database, blockId: string, notifiedAt: string): void {
    const current = BlockState.get(db, blockId)?.last_notified_at;
    if (current && Date.parse(current) >= Date.parse(notifiedAt)) return;
    db.query("UPDATE block_state SET last_notified_at = ?, updated_at = ? WHERE block_id = ?").run(notifiedAt, Date.now(), blockId);
  },
  delete(db: Database, blockId: string): void {
    db.query("DELETE FROM block_state WHERE block_id = ?").run(blockId);
  },
};

/** How long a card Feishu could not take is still worth sending: after that the state it described is history. */
export const OUTBOX_LIFETIME_MS = 30 * 60_000;

export interface OutboxItem {
  id: number;
  profile: string;
  chatId: string;
  spec: CardSpec;
  /** The line the bridge logs once the card is out. */
  log: string;
  blockId: string | null;
  updatedAt: string | null;
  attempts: number;
  nextRetryAt: number;
  createdAt: number;
}

const rowToItem = (row: Record<string, unknown>): OutboxItem =>
  ({
    id: row.id as number,
    profile: row.profile as string,
    chatId: row.chat_id as string,
    spec: JSON.parse(row.payload_json as string) as CardSpec,
    log: row.log as string,
    blockId: (row.block_id as string | null) ?? null,
    updatedAt: (row.updated_at as string | null) ?? null,
    attempts: row.attempts as number,
    nextRetryAt: row.next_retry_at as number,
    createdAt: row.created_at as number,
  }) as OutboxItem;

/** Cards Feishu could not take, in the order they were kept. */
export const Outbox = {
  add(
    db: Database,
    item: { profile: string; chatId: string; spec: CardSpec; log: string; blockId?: string | null; updatedAt?: string | null },
    now = Date.now(),
  ): number {
    const result = db
      .query(
        "INSERT INTO outbox (profile, chat_id, payload_json, log, block_id, updated_at, attempts, next_retry_at, created_at) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)",
      )
      .run(item.profile, item.chatId, JSON.stringify(item.spec), item.log, item.blockId ?? null, item.updatedAt ?? null, now, now);
    return Number(result.lastInsertRowid);
  },
  /** What is to be sent now, oldest first. */
  due(db: Database, now = Date.now()): OutboxItem[] {
    return (
      db.query("SELECT * FROM outbox WHERE next_retry_at <= ? AND created_at >= ? ORDER BY id").all(now, now - OUTBOX_LIFETIME_MS) as Record<string, unknown>[]
    ).map(rowToItem);
  },
  pending(db: Database): number {
    return (db.query("SELECT COUNT(*) AS n FROM outbox").get() as { n: number }).n;
  },
  failed(db: Database, id: number, nextRetryAt: number): void {
    db.query("UPDATE outbox SET attempts = attempts + 1, next_retry_at = ? WHERE id = ?").run(nextRetryAt, id);
  },
  remove(db: Database, id: number): void {
    db.query("DELETE FROM outbox WHERE id = ?").run(id);
  },
  /** Forget what outlived its life; returns how many went. */
  dropExpired(db: Database, now = Date.now()): number {
    return Number(db.query("DELETE FROM outbox WHERE created_at < ?").run(now - OUTBOX_LIFETIME_MS).changes);
  },
};
