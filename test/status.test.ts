import { describe, expect, test } from "bun:test";
import { seed } from "./harness.ts";
import { openDb, Bindings, Monitor, PendingBinds } from "../src/db.ts";
import { chatStatus, formatLiveBinding, liveBindings, liveStateText, localStatus } from "../src/bridge/status.ts";
import { DEFAULT_PROFILE } from "../src/profiles.ts";
import type { RexCli } from "../src/bridge/rex-cli.ts";

const S = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
const bind = (db: ReturnType<typeof openDb>, chat: string, block: string, label: string) =>
  seed(db, { profile: DEFAULT_PROFILE, chat_id: chat, block_id: `block:${block}`, session_id: S, path: `/repo/${label}`, label });

describe("chatStatus", () => {
  test("shows this chat's binding, the monitor switch and a count; never a code or another chat", () => {
    const db = openDb(":memory:");
    bind(db, "oc_a", "aaa", "alpha");
    bind(db, "oc_b", "bbb", "beta");
    Monitor.set(db, true);
    PendingBinds.add(db, {
      code: "K7Q2XF",
      profile: DEFAULT_PROFILE,
      mode: "inject",
      block_id: "block:aaa",
      session_id: S,
      path: "/repo/alpha",
      label: "alpha",
      expires_at: Date.now() + 60_000,
    });
    PendingBinds.add(db, {
      code: "MMM222",
      profile: DEFAULT_PROFILE,
      mode: "inject",
      block_id: "block:bbb",
      session_id: S,
      path: "/repo/beta",
      label: "beta",
      expires_at: Date.now() + 60_000,
    });
    const text = chatStatus(db, DEFAULT_PROFILE, "oc_a");
    expect(text).toBe(
      [
        "本群绑定（rex）：",
        "  oc_a → alpha（终端 aaa）",
        "monitor：on（本机全局，本地轮次结束也发 ✅ Done）",
        "待确认的 bind id：2 个（码只在本机 rex-lark status 显示）",
      ].join("\n"),
    );
    expect(text).not.toContain("K7Q2XF");
    expect(text).not.toContain("MMM222");
    expect(text).not.toContain("beta");
    expect(text).not.toContain("oc_b");
  });

  test("an unbound chat is told so, and no pending line appears when nothing waits", () => {
    const db = openDb(":memory:");
    const text = chatStatus(db, DEFAULT_PROFILE, "oc_none");
    expect(text).toBe("本群绑定（rex）：无\nmonitor：off（只有飞书发起的轮次结束才发 ✅ Done）");
    expect(text).not.toContain("待确认");
  });
});

describe("localStatus", () => {
  test("lists every binding with the live codes and minutes to expiry, the rex binary and the credentials", () => {
    const db = openDb(":memory:");
    bind(db, "oc_a", "aaa", "alpha");
    bind(db, "oc_b", "bbb", "beta");
    PendingBinds.add(db, {
      code: "K7Q2XF",
      profile: DEFAULT_PROFILE,
      mode: "inject",
      block_id: "block:aaa",
      session_id: S,
      path: "/repo/alpha",
      label: "alpha",
      expires_at: Date.now() + 5 * 60_000,
    });
    const text = localStatus(db, { rexBin: "/x/rex", credentials: "missing", profiles: ["alt", "rex"] });
    expect(text).toContain("绑定（profile · 群 → 终端）：");
    expect(text).toContain("  rex · oc_a → alpha（终端 aaa）");
    expect(text).toContain("  rex · oc_b → beta（终端 bbb）");
    expect(text).toMatch(/K7Q2XF → rex\/alpha（终端 aaa，[45] 分钟后过期）/);
    expect(text).toContain("profile：alt、rex");
    expect(text).toContain("rex: /x/rex");
    expect(text).toContain("凭据：缺少 LARK_APP_ID");
    expect(text).not.toContain("凭据：LARK_APP_ID / LARK_APP_SECRET 已设置");
  });

  test("nothing bound and credentials present", () => {
    const db = openDb(":memory:");
    const text = localStatus(db, { credentials: "ok" });
    expect(text).toContain("绑定：无");
    expect(text).toContain("凭据：LARK_APP_ID / LARK_APP_SECRET 已设置");
  });
});

describe("liveBindings", () => {
  test("live with and without a tab title, gone and failed, in binding order however fast each answers", async () => {
    const db = openDb(":memory:");
    bind(db, "oc_1", "111", "slow");
    bind(db, "oc_2", "222", "titled");
    bind(db, "oc_3", "333", "gone");
    bind(db, "oc_4", "444", "broken");
    const cli = {
      inspectBlock: async (b: string) => {
        if (b.endsWith("111")) await Bun.sleep(20);
        if (b.endsWith("444")) throw new Error("rex 挂了");
        return b.endsWith("333") ? null : { session_id: S, block: { block_id: b, label: b.endsWith("222") ? "pi" : "shell", flavor: "t", window_id: "w" } };
      },
      programStatus: async (b: string) => ({ records: b.endsWith("222") ? [{ state: "working", updated_at: "now", app: "pi" }] : [] }),
      blockProcess: async () => ({ foreground: { pid: 1, name: "zsh", cwd: "/repo" } }),
    } as unknown as RexCli;
    const live = await liveBindings(
      cli,
      Bindings.list(db).filter((b) => b.mode === "inject"),
    );
    expect(live.map((l) => l.kind)).toEqual(["live", "live", "gone", "failed"]);
    expect(live.map(liveStateText)).toEqual(["zsh · 无状态", "pi · working · pi", "终端已关闭", "查询失败 rex 挂了"]);
    expect(formatLiveBinding(live[1]!)).toBe("  rex · titled · 终端 222：pi · working · pi");
    expect(formatLiveBinding(live[2]!)).toBe("  rex · gone · 终端 333：终端已关闭");
  });
});

describe("profiles in status", () => {
  test("one group under two profiles: chat status answers per profile, local status lists both", () => {
    const db = openDb(":memory:");
    seed(db, { profile: "rex", chat_id: "oc_g", block_id: "block:aaa", session_id: S, path: "/repo/alpha", label: "alpha" });
    seed(db, { profile: "alt", chat_id: "oc_g", block_id: "block:bbb", session_id: S, path: "/repo/beta", label: "beta" });
    expect(chatStatus(db, "alt", "oc_g")).toContain("  oc_g → beta（终端 bbb）");
    expect(chatStatus(db, "rex", "oc_g")).toContain("  oc_g → alpha（终端 aaa）");
    expect(chatStatus(db, "alt", "oc_g")).not.toContain("alpha");
    const text = localStatus(db, { credentials: "ok", profiles: ["alt", "rex"] });
    expect(text).toContain("  rex · oc_g → alpha（终端 aaa）");
    expect(text).toContain("  alt · oc_g → beta（终端 bbb）");
    expect(text).toContain("profile：alt、rex");
  });
});
