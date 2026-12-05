import { describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SocketInUseError, isStaleSocketCode, startLocalServer } from "../src/bridge/local-server.ts";
import { createBridgeClient } from "../src/bridge/bridge-client.ts";
import { ROUTES, parseSendRequest, type SendRequest, type SendResponse } from "../src/bridge/protocol.ts";

const opts = (sockPath: string) => ({
  sockPath,
  status: () => ({ startedAt: "2026-11-26T00:00:00.000Z", bindings: 0 }),
  send: async () => ({ ok: true as const, chatId: "oc" }),
});

describe("local server", () => {
  test("the CLI client and the server agree on every route; nothing listening means null", async () => {
    const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-sock-")), "bridge.sock");
    expect(await createBridgeClient(sockPath).status()).toBeNull();
    const server = await startLocalServer({
      sockPath,
      status: () => ({ startedAt: "2026-11-26T00:00:00.000Z", bindings: 1, botName: "Rex" }),
      monitor: async (on) => (on ? { delivered: ["a"], skipped: ["b：已关闭"] } : null),
      send: async (b) => (b.text === "no" ? { ok: false, reason: "nope" } : { ok: true, chatId: "oc", files: { sent: [], failed: [] } }),
    });
    const client = createBridgeClient(sockPath);
    expect(await client.status()).toEqual({ ok: true, pid: process.pid, startedAt: "2026-11-26T00:00:00.000Z", bindings: 1, botName: "Rex" });
    expect(await client.send({ blockId: "block:1", text: "hi", kind: "reply" })).toEqual({ ok: true, chatId: "oc", files: { sent: [], failed: [] } });
    expect(await client.send({ blockId: "block:1", text: "no", kind: "notify" })).toEqual({ ok: false, reason: "nope" });
    expect(await client.monitor(true)).toEqual({ reached: true, broadcast: { delivered: ["a"], skipped: ["b：已关闭"] } });
    expect(await client.monitor(false)).toEqual({ reached: true, broadcast: null });
    await server.stop();
    expect(await client.status()).toBeNull();
    expect(await createBridgeClient(sockPath).monitor(true)).toEqual({ reached: false });
  });

  test("only a missing, non-socket or refused listener counts as stale; anything uncertain is not touched", () => {
    expect(isStaleSocketCode("ENOENT")).toBe(true); // no file (or same-process stale)
    expect(isStaleSocketCode("ENOTSOCK")).toBe(true); // a plain file where the socket should be
    expect(isStaleSocketCode("ECONNREFUSED")).toBe(true); // a listener that died without cleanup
    expect(isStaleSocketCode("unknown")).toBe(false); // e.g. a probe timeout: a live bridge may be stuck
    expect(isStaleSocketCode("EACCES")).toBe(false);
  });

  test("refuses to replace a socket another bridge answers on, and leaves it working", async () => {
    const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-sock-")), "bridge.sock");
    const first = await startLocalServer(opts(sockPath));
    expect(await startLocalServer(opts(sockPath)).catch((e: unknown) => e)).toBeInstanceOf(SocketInUseError);
    // The first server still owns the socket: its file was not unlinked, its status still answers.
    expect(await (await fetch("http://rex-lark/v1/status", { unix: sockPath })).json()).toMatchObject({ ok: true, pid: process.pid });
    await first.stop();
  });

  test("replaces a stale socket nobody listens on", async () => {
    const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-sock-")), "bridge.sock");
    const dead = Bun.serve({ unix: sockPath, fetch: () => new Response("gone") });
    dead.stop(true); // the file stays, the listener is gone
    const server = await startLocalServer(opts(sockPath));
    expect(await (await fetch("http://rex-lark/v1/status", { unix: sockPath })).json()).toMatchObject({ ok: true });
    await server.stop();
  });

  test("routes /v1/send to the handler over the unix socket and reports failures as 409", async () => {
    const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-sock-")), "bridge.sock");
    const seen: unknown[] = [];
    const server = await startLocalServer({
      sockPath,
      status: () => ({ startedAt: "2026-11-26T00:00:00.000Z", bindings: 2, botName: "Rex on Air" }),
      monitor: async (on) => (on ? { delivered: ["a", "b", "c"], skipped: [] } : null),
      send: async (b) => {
        seen.push(b);
        return b.text === "fail" ? { ok: false, reason: "no binding" } : { ok: true, chatId: "oc" };
      },
    });
    const post = (body: unknown) =>
      fetch("http://rex-lark/v1/send", { unix: sockPath, method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });
    const ok = await post({ blockId: "block:1", text: "hello", kind: "reply" });
    expect(ok.status).toBe(200);
    expect(await ok.json()).toEqual({ ok: true, chatId: "oc" });
    const fail = await post({ blockId: "block:1", text: "fail", kind: "notify" });
    expect(fail.status).toBe(409);
    expect(await fail.json()).toEqual({ ok: false, reason: "no binding" });
    expect(seen).toEqual([
      { blockId: "block:1", text: "hello", kind: "reply", files: [] },
      { blockId: "block:1", text: "fail", kind: "notify", files: [] },
    ]);
    expect((await post({ text: "x" })).status).toBe(400);
    expect((await post({ blockId: "block:1", text: "", kind: "reply" })).status).toBe(400); // nothing to send
    expect((await post({ blockId: "block:1", text: "", kind: "reply", files: ["a", "b", "c", "d", "e"] })).status).toBe(400); // too many files
    const fileOnly = await post({ blockId: "block:1", text: "", kind: "reply", files: ["/tmp/a.png"] });
    expect(fileOnly.status).toBe(200);
    expect(seen.at(-1)).toEqual({ blockId: "block:1", text: "", kind: "reply", files: ["/tmp/a.png"] });
    const big = await post({ blockId: "block:1", text: "x".repeat(70 * 1024) });
    expect(big.status).toBe(413);
    const mon = await fetch("http://rex-lark/v1/monitor", {
      unix: sockPath,
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ on: true }),
    });
    expect(await mon.json()).toEqual({ delivered: ["a", "b", "c"], skipped: [] });
    const bigMon = await fetch("http://rex-lark/v1/monitor", {
      unix: sockPath,
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ on: true, pad: "x".repeat(70 * 1024) }),
    });
    expect(bigMon.status).toBe(413); // the same 64 KiB cap as /v1/send
    expect((await fetch("http://rex-lark/other", { unix: sockPath })).status).toBe(404);
    const health = await fetch("http://rex-lark/v1/status", { unix: sockPath });
    expect(await health.json()).toEqual({ ok: true, pid: process.pid, startedAt: "2026-11-26T00:00:00.000Z", bindings: 2, botName: "Rex on Air" });
    await server.stop();
  });
});

describe("stream routes", () => {
  test.skipIf(!process.env.REX_LARK_SLOW)(
    "a listener left idle for 13 s still gets the next frame",
    async () => {
      const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-sock-")), "bridge.sock");
      let ctrl: ReadableStreamDefaultController<Uint8Array> | null = null;
      const server = await startLocalServer({
        ...opts(sockPath),
        inbound: () => ({
          status: 200,
          stream: new ReadableStream<Uint8Array>({ start: (c) => ((ctrl = c), void c.enqueue(new TextEncoder().encode('{"type":"hello"}\n'))) }),
        }),
      });
      const ac = new AbortController();
      const res = await createBridgeClient(sockPath).inbound("rex", ["oc_a"], ac.signal);
      const reader = res.body!.getReader();
      await reader.read();
      await Bun.sleep(13_000);
      ctrl!.enqueue(new TextEncoder().encode('{"type":"late"}\n'));
      expect(JSON.parse(new TextDecoder().decode((await reader.read()).value)).type).toBe("late");
      ac.abort();
      await server.stop();
    },
    30_000,
  );

  test("send takes exactly one of blockId or chatId; listen answers 200 / 404 / 409 and streams ndjson; unbind reaches the bridge", async () => {
    const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-sock-")), "bridge.sock");
    const enc = new TextEncoder();
    const dec = new TextDecoder();
    let listener: ReadableStreamDefaultController<Uint8Array> | null = null;
    const unbound: string[] = [];
    const server = await startLocalServer({
      sockPath,
      status: () => ({ startedAt: "2026-11-26T00:00:00.000Z", bindings: 0 }),
      send: async (b): Promise<SendResponse> => (b.chatId !== undefined ? { ok: true, chatId: b.chatId } : { ok: true, chatId: "oc" }),
      inbound: (profile, chats) => {
        if (chats.includes("oc_missing")) return { status: 404, message: `profile ${profile} 下没有 chat oc_missing 的绑定` };
        if (chats.includes("oc_busy")) return { status: 409, message: "chat oc_busy 已有监听者" };
        // like the bridge: the first frame goes out at once, which is also what flushes the headers
        const stream = new ReadableStream<Uint8Array>({
          start: (c) => ((listener = c), void c.enqueue(enc.encode('{"type":"hello","chatId":"oc_a","profile":"alt","buffered":0}\n'))),
        });
        return { status: 200, stream };
      },
      unbind: async (profile, chatId) => {
        unbound.push(`${profile}:${chatId}`);
        return { ok: true, chatId };
      },
    });
    const client = createBridgeClient(sockPath);
    const post = (body: unknown) => fetch(`http://rex-lark${ROUTES.send}`, { unix: sockPath, method: "POST", body: JSON.stringify(body) });
    expect(await client.send({ blockId: "block:1", text: "hi", kind: "reply" })).toMatchObject({ ok: true });
    expect(await client.send({ chatId: "oc", profile: "alt", text: "hi", kind: "reply" })).toMatchObject({ ok: true, chatId: "oc" });
    expect((await post({ blockId: "block:1", chatId: "oc", text: "x" })).status).toBe(400);
    expect((await post({ text: "x" })).status).toBe(400);
    expect((await post({ chatId: "oc", text: "x", to: "oc" })).status).toBe(400);
    const ac = new AbortController();
    const busy = await client.inbound("rex", ["oc_busy"], ac.signal);
    expect(busy.status).toBe(409);
    expect(busy.message).toContain("已有监听者");
    expect((await client.inbound("rex", ["oc_missing"], ac.signal)).status).toBe(404);
    expect((await fetch(`http://rex-lark${ROUTES.inbound}?profile=rex`, { unix: sockPath })).status).toBe(400);
    const live = await client.inbound("alt", ["oc_a", "oc_b"], ac.signal);
    expect(live.status).toBe(200);
    listener!.enqueue(enc.encode('{"type":"end","chatId":"oc_a","profile":"alt","reason":"unbind"}\n'));
    const reader = live.body!.getReader();
    expect(JSON.parse(dec.decode((await reader.read()).value))).toEqual({ type: "hello", chatId: "oc_a", profile: "alt", buffered: 0 });
    expect(JSON.parse(dec.decode((await reader.read()).value))).toMatchObject({ type: "end", reason: "unbind" });
    expect(await client.unbind("alt", "oc_a")).toEqual({ ok: true, chatId: "oc_a" });
    expect(unbound).toEqual(["alt:oc_a"]);
    ac.abort();
    await server.stop();
  });
});

describe("parseSendRequest", () => {
  test("accepts a tab (with or without a channel) or a chat (with its profile), and refuses every other shape with the reason", () => {
    expect(parseSendRequest({ blockId: "b", text: "hi", kind: "reply" })).toEqual({
      ok: true,
      req: { blockId: "b", to: undefined, text: "hi", kind: "reply", files: [] },
    });
    expect(parseSendRequest({ blockId: "b", text: "hi", kind: "notify", to: "home", files: ["a.png"] })).toMatchObject({
      ok: true,
      req: { blockId: "b", to: "home", kind: "notify", files: ["a.png"] },
    });
    expect(parseSendRequest({ chatId: "oc", profile: "alt", text: "hi", kind: "reply" })).toMatchObject({ ok: true, req: { chatId: "oc", profile: "alt" } });
    expect(parseSendRequest({ blockId: "b", chatId: "oc", text: "hi" })).toMatchObject({ ok: false, reason: "exactly one of blockId or chatId required" });
    expect(parseSendRequest({ text: "hi" })).toMatchObject({ ok: false });
    expect(parseSendRequest({ chatId: "oc", text: "hi", to: "home" })).toMatchObject({ ok: false, reason: expect.stringContaining("stream binding has one") });
    expect(parseSendRequest({ blockId: "b", text: "" })).toMatchObject({ ok: false, reason: "text or files required" });
    expect(parseSendRequest({ blockId: "b", text: "hi", files: ["1", "2", "3", "4", "5"] })).toMatchObject({ ok: false, reason: "files: at most 4 paths" });
    expect(parseSendRequest(null)).toMatchObject({ ok: false });
  });

  test("the type itself refuses both addresses at once", () => {
    // @ts-expect-error chatId may not accompany blockId
    const both: SendRequest = { blockId: "b", chatId: "oc", text: "hi", kind: "reply" };
    // @ts-expect-error to may not accompany chatId
    const withTo: SendRequest = { chatId: "oc", to: "home", text: "hi", kind: "reply" };
    expect([both, withTo].length).toBe(2);
  });
});
