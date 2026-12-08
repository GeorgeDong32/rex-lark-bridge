import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
import { cli, startHarness, type CliHarness } from "./cli-harness.ts";
import { BLOCK, BLOCK2, CHAT, CWD, SESSION } from "./harness.ts";
import { PendingBinds } from "../src/db.ts";
import { Home } from "../src/bridge/channels.ts";
import type { InboundMessage } from "../src/bridge/transport.ts";
import { startLocalServer } from "../src/bridge/local-server.ts";
import { listenPause, waitForFreshBridge } from "../src/cli.ts";
import { sockPath } from "../src/config.ts";
import { mkdtempSync, rmSync } from "node:fs";

const HOME_CHAT = "oc_home";
const OTHER_CHAT = "oc_other";
const STREAM_CHAT = "oc_stream";
const tab = (chat: string, block = BLOCK, label = "tab") => ({ profile: "rex", chat_id: chat, block_id: block, session_id: SESSION, path: CWD, label });

let running: CliHarness | null = null;
afterEach(async () => {
  await running?.stop();
  running = null;
});

const inbound = (text: string, over: Partial<InboundMessage> = {}): InboundMessage => ({
  chatId: CHAT,
  messageId: `om_${Math.random().toString(36).slice(2, 10)}`,
  text,
  authorName: "someone",
  authorIsMe: false,
  ...over,
});

async function until(cond: () => boolean, ms = 6000): Promise<void> {
  const deadline = Date.now() + ms;
  while (!cond() && Date.now() < deadline) await Bun.sleep(50);
  expect(cond()).toBe(true);
}

/** `rex-lark listen` as a real child process: its stdout and stderr, line by line, read as they arrive. */
function spawnListen(home: string, args: string[]) {
  const proc = Bun.spawn(["bun", "run", "src/cli.ts", "listen", ...args], {
    env: { ...process.env, REX_LARK_HOME: home, REX_BIN_DIR: home },
    stdout: "pipe",
    stderr: "pipe",
  });
  const out: string[] = [];
  const err: string[] = [];
  const read = (stream: ReadableStream<Uint8Array>, into: string[]) => {
    (async () => {
      const dec = new TextDecoder();
      const reader = stream.getReader();
      let buf = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        for (const line of buf.split("\n")) if (line) into.push(line);
        buf = "";
      }
      if (buf) into.push(buf);
    })();
  };
  read(proc.stdout, out);
  read(proc.stderr, err);
  return { proc, out, err, exited: proc.exited };
}

describe("rex-lark through its command line, against a real bridge", () => {
  test("the entry module does not run on import, and the harness serves the socket the CLI dials", async () => {
    running = await startHarness({ bindings: [tab(CHAT)] });
    expect(existsSync(running.sockPath)).toBe(true);
    const r = await cli(["status"]);
    expect(r.code).toBe(0);
    expect(r.out[0]).toContain("bridge：运行中");
    expect(r.out.join("\n")).toContain(`${CHAT} → tab（终端`);
    const help = await cli(["--help"]);
    expect(help.out.join("\n")).toContain("launchd.log");
    expect(help.out.join("\n")).not.toContain("Library/Logs");
  });

  test("reply from a tab with two channels: --to reaches the bridge, a bad --to is the bridge's refusal, not 'bridge down'", async () => {
    running = await startHarness({ bindings: [tab(HOME_CHAT), tab(OTHER_CHAT)] });
    Home.set(running.db, "rex", BLOCK, HOME_CHAT);
    const env = { REX_BLOCK: BLOCK };
    expect((await cli(["reply", "默认去主渠道", "--to", "bogus"], env)).code).toBe(1);
    const bad = await cli(["reply", "x", "--to", "nope"], env);
    expect(bad.code).toBe(1);
    expect(bad.err.join("\n")).toContain("未发送：");
    expect(bad.err.join("\n")).toContain("不是这个终端的渠道 chat_id");
    expect(bad.err.join("\n")).not.toContain("bridge 未运行");
    expect(bad.err.filter((e) => e.includes("未发送："))).toHaveLength(1);
    const other = await cli(["reply", "去另一个渠道", "--to", OTHER_CHAT], env);
    expect(other.code).toBe(0);
    expect(running.h.byProfile.rex!.cards.at(-1)!.chatId).toBe(OTHER_CHAT);
    const home = await cli(["reply", "回主渠道"], env);
    expect(home.code).toBe(0);
    expect(running.h.byProfile.rex!.cards.at(-1)!.chatId).toBe(HOME_CHAT);
    expect(home.out.join()).toContain(HOME_CHAT);
  });

  test("too many files is a refusal with its reason; an empty text is refused before the socket", async () => {
    running = await startHarness({ bindings: [tab(CHAT)] });
    const files = ["a", "b", "c", "d", "e"].map((n) => {
      const p = join(running!.home, `${n}.png`);
      writeFileSync(p, "x");
      return p;
    });
    const r = await cli(["notify", "x", "--file", files.join(",")], { REX_BLOCK: BLOCK });
    expect(r.code).toBe(1);
    expect(r.err.join("\n")).toContain("未发送：");
    expect(r.err.join("\n")).not.toContain("bridge 未运行");
    expect(running.h.byProfile.rex!.cards).toHaveLength(0);
  });

  test("a stream binding is addressed by --chat even from a tab that has REX_BLOCK; --to does not apply", async () => {
    running = await startHarness({ bindings: [tab(CHAT), { profile: "rex", chat_id: STREAM_CHAT, mode: "stream", label: "daemon" }] });
    const env = { REX_BLOCK: BLOCK };
    const both = await cli(["reply", "x", "--block", BLOCK, "--chat", STREAM_CHAT], env);
    expect(both.code).toBe(1);
    expect(both.err.join()).toContain("只能给一个");
    const withTo = await cli(["reply", "x", "--chat", STREAM_CHAT, "--to", STREAM_CHAT], env);
    expect(withTo.code).toBe(1);
    expect(withTo.err.join()).toContain("没有 --to");
    const r = await cli(["reply", "给守护进程的群", "--chat", STREAM_CHAT], env);
    expect(r.code).toBe(0);
    expect(running.h.byProfile.rex!.cards.at(-1)).toMatchObject({ chatId: STREAM_CHAT });
    expect(running.h.byProfile.rex!.cards.at(-1)!.spec.footer).toContain("stream-");
    const none = await cli(["reply", "x", "--chat", "oc_nobody"], env);
    expect(none.code).toBe(1);
    expect(none.err.join()).toContain("没有 chat oc_nobody 的绑定");
  });

  test("listen: hello then frames on stdout; survives a bridge restart; a second listener exits 3; unbind ends it with 0", async () => {
    running = await startHarness({ bindings: [{ profile: "rex", chat_id: STREAM_CHAT, mode: "stream", label: "daemon" }] });
    const l = spawnListen(running.home, ["--chat", STREAM_CHAT]);
    await until(() => l.out.length >= 1);
    expect(JSON.parse(l.out[0]!)).toMatchObject({ type: "hello", chatId: STREAM_CHAT, buffered: 0 });
    await running.h.emit(inbound("第一行\n第二行", { chatId: STREAM_CHAT }));
    await until(() => l.out.length >= 2);
    expect(JSON.parse(l.out[1]!)).toMatchObject({ type: "message", text: "第一行\n第二行" });
    expect(running.h.byProfile.rex!.reactions.at(-1)).toContain(" OK");

    await running.restart();
    await until(() => l.err.some((e) => e.includes("重连")) || l.err.filter((e) => e.includes("listen：profile")).length >= 2);
    expect(l.err.join("\n")).toContain("流结束（bridge 停止）"); // the end frame reaches the listener before the socket goes
    await running.h.emit(inbound("重启之后", { chatId: STREAM_CHAT }));
    await until(() => l.out.length >= 4);
    expect(JSON.parse(l.out.at(-1)!)).toMatchObject({ type: "message", text: "重启之后" });

    const second = spawnListen(running.home, ["--chat", STREAM_CHAT]);
    expect(await second.exited).toBe(3);
    expect(second.err.join()).toContain("已有监听者");
    const unknown = spawnListen(running.home, ["--chat", "oc_nobody"]);
    expect(await unknown.exited).toBe(2);
    expect(unknown.err.join()).toContain("没有 stream 绑定");

    const rm = await cli(["bindings", "rm", STREAM_CHAT]);
    expect(rm.code).toBe(0);
    expect(await l.exited).toBe(0);
    expect(l.err.join()).toContain("绑定已解除");
  }, 30_000);

  test("bindings add takes --block as documented; a stream one shows up in status; bind --mode stream prints a code that exists", async () => {
    running = await startHarness({ bindings: [] });
    const add = await cli(["bindings", "add", "--block", BLOCK2, "--session", SESSION, "--chat", "oc_new"]);
    expect(add.code).toBe(0);
    expect(add.out.join()).toContain("已绑定 rex/oc_new");
    const twoIdentities = await cli(["bindings", "add", "--block", BLOCK2, "--session", SESSION, "--chat", "oc_alt", "--profile", "alt"]);
    expect(twoIdentities.code).toBe(1);
    expect(twoIdentities.err.join()).toContain("一个终端只能有一个身份");
    expect(await cli(["bindings", "add", "--chat", "oc_new", "--mode", "stream", "--label", "s"])).toMatchObject({ code: 1 });
    const stream = await cli(["bindings", "add", "--chat", "oc_s2", "--mode", "stream", "--label", "s2"]);
    expect(stream.code).toBe(0);
    const status = await cli(["status"]);
    expect(status.out.join("\n")).toContain("oc_new → rlb-cli-cwd");
    expect(status.out.join("\n")).toContain("oc_s2 → s2：stream · 无监听者");
    const bind = await cli(["bind", "--mode", "stream", "--label", "s3"]);
    expect(bind.code).toBe(0);
    const code = bind.out.join().match(/bind id: ([A-Z0-9]{6})/)?.[1];
    expect(code).toBeDefined();
    expect(PendingBinds.get(running.db, code!)).toMatchObject({ mode: "stream", label: "s3", block_id: null });
    const bad = await cli(["bindings", "add", "--block", "block:00000000-0000-0000-0000-000000000000", "--chat", "oc_x"]);
    expect(bad.code).toBe(1);
    expect(bad.err.join()).toContain("找不到窗格");
    expect(bad.err.join()).not.toContain("    at ");
  });
});

describe("rex-lark launchd restart", () => {
  test("reports the bridge it just started: not the one being replaced, nor the moment with none; one that never comes back is given up on", async () => {
    const askedAt = Date.parse("2026-12-08T15:00:00.000Z");
    const answers: unknown[] = [
      { startedAt: new Date(askedAt - 60_000).toISOString() }, // the old bridge, still answering
      undefined, // neither
      undefined,
      { startedAt: new Date(askedAt + 400).toISOString() },
    ];
    const pauses: number[] = [];
    await waitForFreshBridge(
      async () => answers.shift() as never,
      askedAt,
      10,
      async () => void pauses.push(1),
    );
    expect([answers.length, pauses.length]).toEqual([0, 3]); // asked until the new one answered, waiting between asks
    const old = { startedAt: new Date(askedAt - 60_000).toISOString() };
    let asks = 0;
    await waitForFreshBridge(
      async () => (asks++, old),
      askedAt,
      5,
      async () => {},
    );
    expect(asks).toBe(5); // the caller then reports what is there
  });
});

describe("listen's end semantics", () => {
  test("an end that is not an unbind (the bridge stopping) reconnects; the exit code follows what the reconnect finds", async () => {
    const home = mkdtempSync(join(tmpdir(), "rlb-cli-end-"));
    const prevHome = process.env.REX_LARK_HOME;
    const prevBin = process.env.REX_BIN_DIR;
    process.env.REX_LARK_HOME = home;
    delete process.env.REX_BIN_DIR;
    let calls = 0;
    const server = await startLocalServer({
      sockPath: sockPath(),
      status: () => ({ startedAt: "2026-11-26T00:00:00.000Z", bindings: 0 }),
      send: async () => ({ ok: false, reason: "unused" }),
      inbound: () => {
        if (++calls > 1) return { status: 404, message: "profile rex 下没有 chat oc_x 的绑定" };
        const enc = new TextEncoder();
        const stream = new ReadableStream<Uint8Array>({
          start: (c) => {
            c.enqueue(enc.encode('{"type":"hello","chatId":"oc_x","profile":"rex","buffered":0}\n'));
            c.enqueue(enc.encode('{"type":"end","chatId":"oc_x","profile":"rex","reason":"bridge 停止"}\n'));
            c.close();
          },
        });
        return { status: 200, stream };
      },
    });
    try {
      const l = spawnListen(home, ["--chat", "oc_x"]);
      expect(await l.exited).toBe(2);
      expect(l.err.join("\n")).toContain("流结束（bridge 停止），重连");
      expect(l.err.join("\n")).toContain("没有 stream 绑定");
      expect(calls).toBe(2);
    } finally {
      await server.stop();
      if (prevHome === undefined) delete process.env.REX_LARK_HOME;
      else process.env.REX_LARK_HOME = prevHome;
      if (prevBin !== undefined) process.env.REX_BIN_DIR = prevBin;
      rmSync(home, { recursive: true, force: true });
    }
  });

  test("a stream that lasted is tried again at once and the wait starts over; one that ended quickly is tried again after a wait that doubles up to half a minute", () => {
    expect(listenPause(1000, 10_001)).toEqual({ pauseMs: 0, backoffMs: 1000 });
    expect(listenPause(30_000, 60_000)).toEqual({ pauseMs: 0, backoffMs: 1000 });
    expect(listenPause(1000, 10_000)).toEqual({ pauseMs: 1000, backoffMs: 2000 });
    expect(listenPause(8000, 5)).toEqual({ pauseMs: 8000, backoffMs: 16_000 });
    expect(listenPause(30_000, 5)).toEqual({ pauseMs: 30_000, backoffMs: 30_000 });
  });

  test("listen: a stream that ends as soon as it opens is tried again after a growing wait, and Ctrl-C during a wait ends it at once", async () => {
    const home = mkdtempSync(join(tmpdir(), "rlb-cli-flap-"));
    const prevHome = process.env.REX_LARK_HOME;
    const prevBin = process.env.REX_BIN_DIR;
    process.env.REX_LARK_HOME = home;
    delete process.env.REX_BIN_DIR;
    let calls = 0;
    const enc = new TextEncoder();
    const server = await startLocalServer({
      sockPath: sockPath(),
      status: () => ({ startedAt: "2026-11-26T00:00:00.000Z", bindings: 0 }),
      send: async () => ({ ok: false, reason: "unused" }),
      inbound: () => {
        calls++; // a hello, then the socket goes: as when the bridge is killed under the listener
        return {
          status: 200,
          stream: new ReadableStream<Uint8Array>({
            start: (c) => (c.enqueue(enc.encode('{"type":"hello","chatId":"oc_x","profile":"rex","buffered":0}\n')), void c.close()),
          }),
        };
      },
    });
    try {
      const l = spawnListen(home, ["--chat", "oc_x"]);
      await until(() => calls >= 3, 8000); // two short-lived streams, each followed by a wait of 1 s and 2 s
      const signalled = Date.now();
      l.proc.kill("SIGINT"); // the third wait (4 s) has just begun
      expect(await l.exited).toBe(0);
      expect(Date.now() - signalled).toBeLessThan(2000); // not the 4 s the wait had left
      expect(l.err.join("\n")).toContain("1 s 后重连");
      expect(l.err.join("\n")).toContain("2 s 后重连");
    } finally {
      await server.stop();
      if (prevHome === undefined) delete process.env.REX_LARK_HOME;
      else process.env.REX_LARK_HOME = prevHome;
      if (prevBin !== undefined) process.env.REX_BIN_DIR = prevBin;
      rmSync(home, { recursive: true, force: true });
    }
  }, 30_000);

  test("status says what the bridge knows of itself: each Feishu connection, the Rex event stream, its memory", async () => {
    running = await startHarness({ bindings: [], health: { rex: { connected: true, reconnects: 0 } } });
    const first = (await cli(["status"])).out.join("\n");
    expect(first).toContain("连接：rex ✓ · rex 事件流 ✗ · 内存 ");
    expect(first).toMatch(/内存 \d+ MiB/);
    running.h.health!.rex = { connected: false, reconnects: 2, lastError: "boom" };
    expect((await cli(["status"])).out.join("\n")).toContain("连接：rex ✗（重连 2）（boom） · rex 事件流 ✗ · 内存 ");
  });

  test("status shows a chat's name as soon as the bridge has learned it; a chat Feishu does not name stays an id", async () => {
    running = await startHarness({ bindings: [tab("oc_named", BLOCK, "research"), tab("oc_unnamed", BLOCK2, "other")] });
    running.h.chatLabels.oc_named = "Research";
    const first = await cli(["status"]);
    expect(first.out.join("\n")).toContain("oc_named → research");
    expect(first.out.join("\n")).not.toContain("Research");
    await Bun.sleep(30);
    const second = await cli(["status"]);
    expect(second.out.join("\n")).toContain("Research（oc_named） → research");
    expect(second.out.join("\n")).toContain("oc_unnamed → other");
  });
});
