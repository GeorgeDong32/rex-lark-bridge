import { describe, expect, test } from "bun:test";
import { mkdtempSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { RexCli } from "../src/bridge/rex-cli.ts";
import { createRexTerminal, workspaceRoot } from "../src/bridge/rex-terminal.ts";

const SESSION = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
const BLOCK = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2";
const BLOCK2 = "block:01a1976e-0ddc-0ddc-8396-019bd8dd86d2";
const CWD = "/tmp/rlb-rex-terminal/repo";

/** Three behaviours matter to injection: is the tab there, who owns the prompt, what is on screen. */
function fakeCli(over: { screen?: () => string; ownerPid?: number | null; alive?: boolean } = {}) {
  const sent: string[] = [];
  const keys: string[] = [];
  const cli = {
    inspectBlock: async () => (over.alive === false ? null : { session_id: SESSION, block: { block_id: BLOCK, label: "shell", flavor: "t", window_id: "w" } }),
    programStatus: async () => ({
      records: [
        { state: "idle", updated_at: "2026-11-25T10:00:00.000000+08:00", owner: { pid: over.ownerPid === null ? undefined : (over.ownerPid ?? 4242) } },
      ],
    }),
    blockProcess: async () => ({ foreground: { pid: 4242, name: "node", argv0: "pi", cwd: CWD }, child: null, ancestors: [] }),
    capture: async () => over.screen?.() ?? "",
    send: async (_b: string, _s: string, text: string) => void sent.push(text),
    sendKey: async (_b: string, _s: string, key: string) => void keys.push(key),
  } as unknown as RexCli;
  return { cli, sent, keys };
}

const terminal = (cli: RexCli) => createRexTerminal(cli, { submitDelayMs: 1, submitVerifyMs: 30, log: () => {} });

describe("RexTerminal.inject", () => {
  test("types one line of printable text: newlines and tabs become spaces, control characters and mentions never land", async () => {
    const f = fakeCli({ screen: () => "❯ " });
    const t = terminal(f.cli);
    expect(await t.inject(BLOCK, SESSION, "a\nb")).toEqual({ ok: true });
    expect(f.sent).toEqual(["a b"]);
    await t.inject(BLOCK, SESSION, "a\tb");
    expect(f.sent.at(-1)).toBe("a b");
    expect(await t.inject(BLOCK, SESSION, "\u0003\u001b\n\t")).toEqual({ ok: false, reason: "没有可注入的文字" });
    expect(f.sent).toHaveLength(2);
  });

  test("presses Enter again once when the draft is still in the input box", async () => {
    let screen = "❯ hello stuck";
    let enters = 0;
    const f = fakeCli({ screen: () => screen });
    const cli = {
      ...f.cli,
      sendKey: async (_b: string, _s: string, key: string) => {
        f.keys.push(key);
        if (++enters === 2) screen = "done";
      },
    } as unknown as RexCli;
    expect(await terminal(cli).inject(BLOCK, SESSION, "hello stuck")).toEqual({ ok: true });
    expect(f.keys).toEqual(["enter", "enter"]);
  });

  test("gives up with a clear reason when the draft survives two Enters", async () => {
    const f = fakeCli({ screen: () => "❯ hello stuck" });
    const r = await terminal(f.cli).inject(BLOCK, SESSION, "hello stuck");
    expect(r).toEqual({ ok: false, reason: "按了两次回车，输入框里仍有文字（可能未提交），请到终端看一眼" });
    expect(f.keys).toEqual(["enter", "enter"]);
  });

  test("refuses when the 7501 owner is no longer the foreground process", async () => {
    const f = fakeCli({ ownerPid: 999 });
    expect(await terminal(f.cli).inject(BLOCK, SESSION, "rm -rf /")).toEqual({ ok: false, reason: "agent 已退出，未注入" });
    expect(f.sent).toEqual([]);
  });

  test("a gone tab is reported as such", async () => {
    const f = fakeCli({ alive: false });
    expect(await terminal(f.cli).inject(BLOCK, SESSION, "hi")).toEqual({ ok: false, reason: "终端已退出", gone: true });
  });

  test("injections into one tab run in order: the second is typed only after the first was submitted", async () => {
    const order: string[] = [];
    const f = fakeCli({ screen: () => "" });
    const cli = {
      ...f.cli,
      send: async (_b: string, _s: string, text: string) => void order.push(`send ${text}`),
      sendKey: async () => void order.push("enter"),
    } as unknown as RexCli;
    const t = terminal(cli);
    await Promise.all([t.inject(BLOCK, SESSION, "first"), t.inject(BLOCK, SESSION, "second")]);
    expect(order).toEqual(["send first", "enter", "send second", "enter"]);
  });
});

describe("RexTerminal.workspace", () => {
  test("the nearest directory with .git, labelled by its basename", async () => {
    const root = join(mkdtempSync(join(tmpdir(), "rlb-ws-")), "repo");
    mkdirSync(join(root, "packages", "a"), { recursive: true });
    mkdirSync(join(root, ".git"));
    const f = fakeCli();
    const cli = { ...f.cli, blockProcess: async () => ({ foreground: { pid: 1, name: "zsh", cwd: join(root, "packages", "a") } }) } as unknown as RexCli;
    expect(await terminal(cli).workspace(BLOCK, SESSION)).toEqual({ path: root, label: "repo" });
    expect(workspaceRoot(tmpdir())).toBe(tmpdir()); // no .git anywhere above: the cwd itself
  });

  test("the state moving on the event stream confirms the submission: nothing is spawned beyond the Enter", async () => {
    const f = fakeCli({ screen: () => "❯ hello" });
    let statuses = 0;
    let captures = 0;
    let t: ReturnType<typeof createRexTerminal>;
    const cli = {
      ...f.cli,
      programStatus: (...args: Parameters<RexCli["programStatus"]>) => (statuses++, f.cli.programStatus(...args)),
      capture: (...args: Parameters<RexCli["capture"]>) => (captures++, f.cli.capture(...args)),
      sendKey: async (...args: Parameters<RexCli["sendKey"]>) => {
        await f.cli.sendKey(...args);
        setTimeout(() => t.notifyState(BLOCK, "working"), 2); // the agent picks the message up
      },
    } as unknown as RexCli;
    t = createRexTerminal(cli, { submitDelayMs: 1, submitVerifyMs: 5000, log: () => {} });
    expect(await t.inject(BLOCK, SESSION, "hello")).toEqual({ ok: true });
    expect(statuses).toBe(1); // the check before typing
    expect(captures).toBe(0);
  });

  test("with no word from the stream the poll asks the light question first, and reads the screen only while the state stands still", async () => {
    const f = fakeCli({ screen: () => "❯ hello" }); // the draft never leaves the box
    let statuses = 0;
    let captures = 0;
    const cli = {
      ...f.cli,
      programStatus: async (..._args: Parameters<RexCli["programStatus"]>) => {
        statuses++;
        return { records: [{ state: statuses >= 3 ? "working" : "idle", updated_at: "2026-11-25T10:00:00.000000+08:00", owner: { pid: 4242 } }] };
      },
      capture: (...args: Parameters<RexCli["capture"]>) => (captures++, f.cli.capture(...args)),
    } as unknown as RexCli;
    const t = createRexTerminal(cli, { submitDelayMs: 1, submitVerifyMs: 5000, log: () => {} });
    expect(await t.inject(BLOCK, SESSION, "hello")).toEqual({ ok: true });
    expect(statuses).toBe(3); // before typing, on the first poll, on the second
    expect(captures).toBe(1); // the second poll never got as far as the screen
    expect(f.keys).toEqual(["enter"]);
  }, 10_000);

  test("another tab's state, or the same state again, is not the answer", async () => {
    const f = fakeCli({ screen: () => "done" });
    let statuses = 0;
    let t: ReturnType<typeof createRexTerminal>;
    const cli = {
      ...f.cli,
      programStatus: (...args: Parameters<RexCli["programStatus"]>) => (statuses++, f.cli.programStatus(...args)),
      sendKey: async (...args: Parameters<RexCli["sendKey"]>) => {
        await f.cli.sendKey(...args);
        t.notifyState("block:somewhere-else", "working");
        t.notifyState(BLOCK, "idle");
      },
    } as unknown as RexCli;
    t = createRexTerminal(cli, { submitDelayMs: 1, submitVerifyMs: 5000, log: () => {} });
    expect(await t.inject(BLOCK, SESSION, "hello")).toEqual({ ok: true }); // the poll found the draft gone
    expect(statuses).toBe(2);
  }, 10_000);

  test("two tabs injected at once each wait for their own state: neither polls, whichever is answered first", async () => {
    const f = fakeCli({ screen: () => "❯ hello" });
    const statuses: Record<string, number> = {};
    let t: ReturnType<typeof createRexTerminal>;
    const cli = {
      ...f.cli,
      programStatus: (blockId: string, sessionId: string) => ((statuses[blockId] = (statuses[blockId] ?? 0) + 1), f.cli.programStatus(blockId, sessionId)),
      capture: () => {
        throw new Error("the screen must not be read when the stream answers");
      },
      sendKey: async (...args: Parameters<RexCli["sendKey"]>) => {
        await f.cli.sendKey(...args);
        await Bun.sleep(5); // both tabs are waiting by now
        if (args[0] === BLOCK2) t.notifyState(BLOCK2, "working");
        else setTimeout(() => t.notifyState(BLOCK, "working"), 20);
      },
    } as unknown as RexCli;
    t = createRexTerminal(cli, { submitDelayMs: 1, submitVerifyMs: 5000, log: () => {} });
    expect(t.queued()).toBe(0);
    const both = Promise.all([t.inject(BLOCK, SESSION, "to the first"), t.inject(BLOCK2, SESSION, "to the second")]);
    expect(t.queued()).toBe(2);
    expect(await both).toEqual([{ ok: true }, { ok: true }]);
    expect(statuses).toEqual({ [BLOCK]: 1, [BLOCK2]: 1 }); // each asked once, before typing: the stream did the rest
    expect(t.queued()).toBe(0);
  }, 10_000);
});
