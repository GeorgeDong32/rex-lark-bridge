import { afterEach, describe, expect, test } from "bun:test";
import { Database } from "bun:sqlite";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Bindings, BlockState, Monitor, Outbox, OUTBOX_LIFETIME_MS, PendingBinds, Settings, openDb } from "../src/db.ts";
import { Home } from "../src/bridge/channels.ts";

/** The schema every database written before profiles had, verbatim from a production backup. */
const V1_SCHEMA = `
CREATE TABLE bindings (
      chat_id   TEXT PRIMARY KEY,
      block_id  TEXT NOT NULL,
      session_id TEXT NOT NULL,
      path      TEXT NOT NULL,
      label     TEXT,
      bound_at  INTEGER NOT NULL
    );
CREATE TABLE block_state (
      block_id         TEXT PRIMARY KEY,
      session_id       TEXT NOT NULL,
      last_state       TEXT,
      last_status_at   TEXT,
      last_notified_at TEXT,
      updated_at       INTEGER NOT NULL
    );
CREATE TABLE pending_binds (
      code      TEXT PRIMARY KEY,
      block_id  TEXT NOT NULL,
      session_id TEXT NOT NULL,
      path      TEXT NOT NULL,
      label     TEXT,
      created_at INTEGER NOT NULL,
      expires_at INTEGER NOT NULL
    );
CREATE TABLE settings (
      key   TEXT PRIMARY KEY,
      value TEXT NOT NULL
    );
CREATE INDEX idx_bindings_block ON bindings(block_id);
`;

const dirs: string[] = [];
afterEach(() => Bun.spawnSync(["rm", "-rf", ...dirs]));
const tmpDb = () => {
  const dir = mkdtempSync(join(tmpdir(), "rlb-db-"));
  dirs.push(dir);
  return join(dir, "state.db");
};

function v1Db(path: string, { monitoredColumn = false } = {}) {
  const db = new Database(path, { create: true });
  db.exec(V1_SCHEMA);
  db.exec("CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT); CREATE TABLE block_threads (chat_id TEXT, root_id TEXT);");
  if (monitoredColumn) db.exec("ALTER TABLE bindings ADD COLUMN monitored INTEGER NOT NULL DEFAULT 1");
  const s = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
  const insert = db.query("INSERT INTO bindings (chat_id, block_id, session_id, path, label, bound_at) VALUES (?, ?, ?, ?, ?, ?)");
  insert.run("oc_a", "block:aaa", s, "/repo/alpha", "alpha", 1000);
  insert.run("oc_b", "block:bbb", s, "/repo/beta", null, 2000);
  insert.run("oc_c", "block:ccc", s, "/repo/gamma", "gamma", 3000);
  db.query("INSERT INTO pending_binds VALUES (?, ?, ?, ?, ?, ?, ?)").run("K7Q2XF", "block:ddd", s, "/repo/delta", "delta", 1, 10 ** 12);
  db.query("INSERT INTO block_state VALUES (?, ?, ?, ?, ?, ?)").run("block:aaa", s, "blocked", "2026-11-29T10:00:00Z", null, 1);
  db.query("INSERT INTO settings VALUES (?, ?)").run("monitor", "off");
  db.query("INSERT INTO settings VALUES (?, ?)").run("something.else", "kept");
  db.close();
}

const userVersion = (path: string) => (new Database(path).query("PRAGMA user_version").get() as { user_version: number }).user_version;
const tables = (path: string) =>
  (new Database(path).query("SELECT name FROM sqlite_master WHERE type = 'table'").all() as { name: string }[]).map((t) => t.name).sort();

describe("schema migration (v1 → v4: profiles, then the delivery mode, then the outbox)", () => {
  test("a v1 database migrates in place: every binding and pending bind becomes profile rex, nothing else changes", () => {
    const path = tmpDb();
    v1Db(path);
    expect(userVersion(path)).toBe(0);
    const db = openDb(path);
    const bindings = Bindings.list(db);
    expect(bindings.map((b) => [b.profile, b.chat_id, b.block_id, b.label, b.bound_at])).toEqual([
      ["rex", "oc_a", "block:aaa", "alpha", 1000],
      ["rex", "oc_b", "block:bbb", null, 2000],
      ["rex", "oc_c", "block:ccc", "gamma", 3000],
    ]);
    expect(Bindings.byChat(db, "rex", "oc_a")?.path).toBe("/repo/alpha");
    expect(Bindings.byBlock(db, "block:bbb")?.chat_id).toBe("oc_b");
    expect(PendingBinds.list(db).map((p) => [p.profile, p.code, p.block_id, p.label])).toEqual([["rex", "K7Q2XF", "block:ddd", "delta"]]);
    expect(Monitor.get(db)).toBe(false);
    expect(Settings.get(db, "something.else")).toBe("kept");
    expect(BlockState.get(db, "block:aaa")?.last_state).toBe("blocked");
    expect(userVersion(path)).toBe(4);
    expect(tables(path)).toEqual(["bindings", "block_state", "outbox", "pending_binds", "settings"]);
    const pk = (db.query("SELECT sql FROM sqlite_master WHERE name = 'bindings'").get() as { sql: string }).sql;
    expect(pk).toContain("PRIMARY KEY (profile, chat_id)");
    expect(bindings.every((b) => b.mode === "inject")).toBe(true);
    expect(db.query("SELECT 1 FROM sqlite_master WHERE name = 'idx_bindings_block'").get() as { n: number } | null).not.toBeNull();
    db.close();
  });

  test("the few-hours `monitored` column variant migrates the same way", () => {
    const path = tmpDb();
    v1Db(path, { monitoredColumn: true });
    const db = openDb(path);
    expect(Bindings.list(db)).toHaveLength(3);
    expect(Bindings.list(db).every((b) => b.profile === "rex")).toBe(true);
    expect((db.query("PRAGMA table_info(bindings)").all() as { name: string }[]).map((c) => c.name)).not.toContain("monitored");
    db.close();
  });

  test("after migration one chat can carry two profiles, and rebinding under the same profile replaces", () => {
    const path = tmpDb();
    v1Db(path);
    const db = openDb(path);
    const s = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
    expect(Bindings.bind(db, { profile: "alt", chat_id: "oc_a", block_id: "block:ppp", session_id: s, path: "/repo/alt", label: "alt" }).ok).toBe(true);
    expect(Bindings.byChat(db, "alt", "oc_a")?.block_id).toBe("block:ppp");
    expect(Bindings.byChat(db, "rex", "oc_a")?.block_id).toBe("block:aaa");
    expect(Bindings.bind(db, { profile: "rex", chat_id: "oc_a", block_id: "block:new", session_id: s, path: "/repo/new", label: "new" }).ok).toBe(true);
    expect(Bindings.byChat(db, "rex", "oc_a")?.block_id).toBe("block:new");
    expect(Bindings.list(db).filter((b) => b.chat_id === "oc_a")).toHaveLength(2);
    expect(Bindings.remove(db, "alt", "oc_a")).toBe(true);
    expect(Bindings.remove(db, "alt", "oc_a")).toBe(false);
    expect(Bindings.byChat(db, "rex", "oc_a")).not.toBeNull();
    expect(Bindings.remove(db, "rex", "oc_a")).toBe(true);
    expect(Bindings.list(db).map((b) => b.chat_id)).toEqual(["oc_b", "oc_c"]);
    db.close();
  });

  test("reopening a migrated database changes nothing; a fresh one is created at the current version", () => {
    const path = tmpDb();
    v1Db(path);
    openDb(path).close();
    const db = openDb(path);
    expect(Bindings.list(db).map((b) => b.chat_id)).toEqual(["oc_a", "oc_b", "oc_c"]);
    expect(userVersion(path)).toBe(4);
    db.close();
    const fresh = tmpDb();
    const f = openDb(fresh);
    expect(userVersion(fresh)).toBe(4);
    expect(tables(fresh)).toEqual(["bindings", "block_state", "outbox", "pending_binds", "settings"]);
    expect(Bindings.list(f)).toEqual([]);
    f.close();
  });

  test("a database from a newer rex-lark is refused, not downgraded", () => {
    const path = tmpDb();
    v1Db(path);
    new Database(path).exec("PRAGMA user_version = 5");
    expect(() => openDb(path)).toThrow(/schema v5/);
    expect(userVersion(path)).toBe(5);
  });
});

function v2Db(path: string) {
  const db = new Database(path, { create: true });
  db.exec(`CREATE TABLE bindings (profile TEXT NOT NULL DEFAULT 'rex', chat_id TEXT NOT NULL, block_id TEXT NOT NULL, session_id TEXT NOT NULL, path TEXT NOT NULL, label TEXT, bound_at INTEGER NOT NULL, PRIMARY KEY (profile, chat_id));
    CREATE INDEX idx_bindings_block ON bindings(block_id);
    CREATE TABLE pending_binds (code TEXT PRIMARY KEY, profile TEXT NOT NULL DEFAULT 'rex', block_id TEXT NOT NULL, session_id TEXT NOT NULL, path TEXT NOT NULL, label TEXT, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
    CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
    CREATE TABLE block_state (block_id TEXT PRIMARY KEY, session_id TEXT NOT NULL, last_state TEXT, last_status_at TEXT, last_notified_at TEXT, updated_at INTEGER NOT NULL);
    PRAGMA user_version = 2;`);
  const s = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
  db.query("INSERT INTO bindings VALUES (?, ?, ?, ?, ?, ?, ?)").run("rex", "oc_a", "block:aaa", s, "/repo/alpha", "alpha", 1000);
  db.query("INSERT INTO bindings VALUES (?, ?, ?, ?, ?, ?, ?)").run("alt", "oc_a", "block:aaa", s, "/repo/alpha", "alpha", 1001);
  db.query("INSERT INTO bindings VALUES (?, ?, ?, ?, ?, ?, ?)").run("rex", "oc_b", "block:bbb", s, "/repo/beta", null, 2000);
  db.query("INSERT INTO pending_binds VALUES (?, ?, ?, ?, ?, ?, ?, ?)").run("K7Q2XF", "rex", "block:ddd", s, "/repo/delta", "delta", 1, 10 ** 12);
  db.query("INSERT INTO settings VALUES (?, ?)").run("home:alt:block:aaa", "oc_a");
  db.close();
}

describe("schema migration (v2 → v4: the delivery mode, then the outbox)", () => {
  test("every v2 row becomes an inject binding; home settings and the index survive; the version is 4", () => {
    const path = tmpDb();
    v2Db(path);
    const db = openDb(path);
    const all = Bindings.list(db);
    expect(all.map((b) => [b.profile, b.chat_id, b.mode, b.block_id])).toEqual([
      ["alt", "oc_a", "inject", "block:aaa"],
      ["rex", "oc_a", "inject", "block:aaa"],
      ["rex", "oc_b", "inject", "block:bbb"],
    ]);
    expect(Bindings.byBlock(db, "block:aaa")?.profile).toBe("alt");
    expect(Bindings.listByBlock(db, "block:aaa").map((b) => b.profile)).toEqual(["rex", "alt"]);
    expect(Home.get(db, "alt", "block:aaa")).toBe("oc_a");
    expect(PendingBinds.list(db).map((p) => [p.mode, p.code, p.block_id])).toEqual([["inject", "K7Q2XF", "block:ddd"]]);
    expect(userVersion(path)).toBe(4);
    expect((db.query("SELECT sql FROM sqlite_master WHERE name = 'idx_bindings_block'").get() as { sql: string }).sql).toContain("WHERE block_id IS NOT NULL");
    db.close();
  });

  test("a stream binding has no tab, is invisible to tab lookups, and the CHECK refuses other modes", () => {
    const path = tmpDb();
    v2Db(path);
    const db = openDb(path);
    expect(Bindings.bind(db, { profile: "rex", chat_id: "oc_s", mode: "stream", label: "daemon" }).ok).toBe(true);
    const stream = Bindings.byChat(db, "rex", "oc_s");
    expect(stream).toMatchObject({ mode: "stream", block_id: null, session_id: null, path: "", label: "daemon" });
    expect(Bindings.byBlock(db, "oc_s")).toBeNull();
    expect(Bindings.listByBlock(db, "block:bbb").map((b) => b.chat_id)).toEqual(["oc_b"]);
    expect(() => db.exec("INSERT INTO bindings (profile, chat_id, mode, bound_at) VALUES ('rex', 'oc_x', 'carrier', 1)")).toThrow(/CHECK/);
    expect(Bindings.remove(db, "rex", "oc_s")).toBe(true);
    db.close();
  });
});

describe("Bindings.bind: the rules every write path shares", () => {
  const s = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
  const tab = (profile: string, chat_id: string, block_id: string) => ({
    profile,
    chat_id,
    block_id,
    session_id: s,
    path: `/repo/${block_id}`,
    label: block_id,
  });

  test("a chat changes delivery mode only through unbind; a tab has one identity; nothing is written on a refusal", () => {
    const db = openDb(":memory:");
    expect(Bindings.bind(db, tab("rex", "oc_a", "block:aaa")).ok).toBe(true);
    const toStream = Bindings.bind(db, { profile: "rex", chat_id: "oc_a", mode: "stream", label: "daemon" });
    expect(toStream).toMatchObject({ ok: false, reason: expect.stringContaining("先 unbind") });
    expect(Bindings.byChat(db, "rex", "oc_a")).toMatchObject({ mode: "inject", block_id: "block:aaa" });
    const twoIdentities = Bindings.bind(db, tab("alt", "oc_b", "block:aaa"));
    expect(twoIdentities).toMatchObject({ ok: false, reason: expect.stringContaining("一个终端只能有一个身份") });
    expect(Bindings.byChat(db, "alt", "oc_b")).toBeNull();
    expect(Bindings.bind(db, { profile: "rex", chat_id: "oc_s", mode: "stream", label: "d" }).ok).toBe(true);
    expect(Bindings.bind(db, tab("rex", "oc_s", "block:bbb"))).toMatchObject({ ok: false, reason: expect.stringContaining("先 unbind") });
    const otherProfileOnOtherTab = Bindings.bind(db, tab("alt", "oc_a", "block:zzz"));
    expect(otherProfileOnOtherTab.ok).toBe(true);
    expect(Bindings.listByBlock(db, "block:aaa").map((b) => b.profile)).toEqual(["rex"]);
  });

  test("rebinding a chat to another tab takes the old tab's home mark with it", () => {
    const db = openDb(":memory:");
    expect(Bindings.bind(db, tab("rex", "oc_a", "block:aaa")).ok).toBe(true);
    Home.set(db, "rex", "block:aaa", "oc_a");
    expect(Bindings.bind(db, tab("rex", "oc_a", "block:bbb")).ok).toBe(true);
    expect(Home.get(db, "rex", "block:aaa")).toBeNull();
    expect(Home.get(db, "rex", "block:bbb")).toBeNull();
  });
});

describe("openDb", () => {
  test("a writer from another process waits for the lock instead of failing at once", () => {
    const db = openDb(join(mkdtempSync(join(tmpdir(), "rlb-db-")), "state.db"));
    expect(db.query("PRAGMA busy_timeout").get()).toEqual({ timeout: 5000 });
    db.close();
  });
});

describe("BlockState.markNotified", () => {
  test("records the notification alone: the state and its time stay as the latest event left them", () => {
    const db = openDb(":memory:");
    BlockState.upsert(db, { blockId: "b1", sessionId: "s", lastState: "working", lastStatusAt: "t2" });
    BlockState.markNotified(db, "b1", "t1");
    expect(BlockState.get(db, "b1")).toMatchObject({ last_state: "working", last_status_at: "t2", last_notified_at: "t1" });
  });

  test("never moves the time back: a card kept in the outbox and sent late does not undo a newer notification", () => {
    const db = openDb(":memory:");
    BlockState.upsert(db, { blockId: "b1", sessionId: "s", lastState: "done", lastStatusAt: "2026-11-25T10:04:00.000000+08:00" });
    BlockState.markNotified(db, "b1", "2026-11-25T10:04:00.000000+08:00");
    BlockState.markNotified(db, "b1", "2026-11-25T10:00:00.000000+08:00"); // the blocked card from before, delivered late
    expect(BlockState.get(db, "b1")?.last_notified_at).toBe("2026-11-25T10:04:00.000000+08:00");
    BlockState.markNotified(db, "b1", "2026-11-25T10:09:00.000000+08:00");
    expect(BlockState.get(db, "b1")?.last_notified_at).toBe("2026-11-25T10:09:00.000000+08:00");
  });
});

describe("Bindings.bind as one write", () => {
  test("when the write is refused, the home mark cleared on the way is still there afterwards", () => {
    const db = openDb(":memory:");
    expect(Bindings.bind(db, { profile: "rex", chat_id: "oc_a", block_id: "block:aaa", session_id: "s", path: "/repo/a", label: "a" }).ok).toBe(true);
    Home.set(db, "rex", "block:aaa", "oc_a");
    db.exec("CREATE TRIGGER refuse BEFORE INSERT ON bindings BEGIN SELECT RAISE(ABORT, 'refused'); END;");
    // moving the chat to another tab clears the old tab's home mark on the way to the write
    const moved = { profile: "rex", chat_id: "oc_a", block_id: "block:bbb", session_id: "s", path: "/repo/b", label: "b" };
    expect(() => Bindings.bind(db, moved)).toThrow("refused");
    expect(Home.get(db, "rex", "block:aaa")).toBe("oc_a");
    expect(Bindings.byChat(db, "rex", "oc_a")?.block_id).toBe("block:aaa");
    expect(db.inTransaction).toBe(false);
  });
});

describe("PendingBinds.remove", () => {
  test("takes the code's home wish with it; nothing is left for the next purge", () => {
    const db = openDb(":memory:");
    PendingBinds.add(db, { code: "AB2345", profile: "rex", mode: "inject", block_id: "b", session_id: "s", path: "/p", label: null, expires_at: 1 });
    PendingBinds.setWantsHome(db, "AB2345");
    expect(PendingBinds.remove(db, "AB2345")).toBe(true);
    expect(PendingBinds.get(db, "AB2345")).toBeNull();
    expect(Settings.get(db, "bind-home:AB2345")).toBeNull();
  });
});

describe("schema migration (v3 → v4: the outbox)", () => {
  test("a v3 database gains an empty outbox, keeps every binding and state row, and is at version 4", () => {
    const path = tmpDb();
    const v3 = openDb(path);
    expect(Bindings.bind(v3, { profile: "rex", chat_id: "oc_a", block_id: "block:aaa", session_id: "session:aaa", path: "/tmp/a", label: "a" }).ok).toBe(true);
    BlockState.upsert(v3, { blockId: "block:aaa", sessionId: "session:aaa", lastState: "blocked", lastStatusAt: "2026-11-25T10:00:00.000000+08:00" });
    v3.exec("DROP TABLE outbox; PRAGMA user_version = 3;");
    v3.close();
    const db = openDb(path);
    expect(Outbox.due(db, Date.now())).toEqual([]);
    expect(Bindings.list(db).map((b) => b.chat_id)).toEqual(["oc_a"]);
    expect(BlockState.get(db, "block:aaa")?.last_state).toBe("blocked");
    expect(userVersion(path)).toBe(4);
    db.close();
  });
});

describe("Outbox", () => {
  test("an item is due at once, later after a failed try, gone once sent; one that outlived its half hour is not due and is swept", () => {
    const db = openDb(":memory:");
    const id = Outbox.add(
      db,
      {
        profile: "rex",
        chatId: "oc_a",
        spec: { title: "⛔ blocked · permission", paragraphs: ["apply?"] },
        log: "已发送 blocked → oc_a",
        blockId: "block:aaa",
        updatedAt: "2026-11-25T10:00:00.000000+08:00",
      },
      1_000,
    );
    expect(Outbox.due(db, 1_000)).toMatchObject([
      {
        id,
        profile: "rex",
        chatId: "oc_a",
        attempts: 0,
        spec: { title: "⛔ blocked · permission" },
        log: "已发送 blocked → oc_a",
        blockId: "block:aaa",
        updatedAt: "2026-11-25T10:00:00.000000+08:00",
      },
    ]);
    Outbox.failed(db, id, 16_000);
    expect(Outbox.due(db, 15_999)).toEqual([]);
    expect(Outbox.due(db, 16_000)).toMatchObject([{ id, attempts: 1 }]);
    Outbox.remove(db, id);
    expect(Outbox.due(db, 1e12)).toEqual([]);
    const old = Outbox.add(db, { profile: "rex", chatId: "oc_a", spec: { paragraphs: ["late"] }, log: "l" }, 1_000);
    expect(Outbox.due(db, 1_000 + OUTBOX_LIFETIME_MS - 1)).toMatchObject([{ id: old }]);
    expect(Outbox.due(db, 1_000 + OUTBOX_LIFETIME_MS)).toMatchObject([{ id: old }]); // alive to the last millisecond
    expect(Outbox.due(db, 1_001 + OUTBOX_LIFETIME_MS)).toEqual([]);
    expect(Outbox.dropExpired(db, 1_001 + OUTBOX_LIFETIME_MS)).toBe(1);
    expect(Outbox.pending(db)).toBe(0);
    expect(Outbox.dropExpired(db, 1_001 + OUTBOX_LIFETIME_MS)).toBe(0);
    db.close();
  });

  test("an item survives the database being closed and opened again", () => {
    const path = tmpDb();
    const first = openDb(path);
    Outbox.add(first, { profile: "alt", chatId: "oc_b", spec: { title: "T", paragraphs: [] }, log: "l" });
    first.close();
    const again = openDb(path);
    expect(Outbox.due(again, Date.now())).toMatchObject([{ profile: "alt", chatId: "oc_b", spec: { title: "T", paragraphs: [] } }]);
    again.close();
  });
});
