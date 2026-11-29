import { describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SocketInUseError, isStaleSocketCode, startLocalServer } from "../src/bridge/local-server.ts";
import { createBridgeClient } from "../src/bridge/bridge-client.ts";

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
    const mon = await fetch("http://rex-lark/v1/monitor", { unix: sockPath, method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ on: true }) });
    expect(await mon.json()).toEqual({ delivered: ["a", "b", "c"], skipped: [] });
    const bigMon = await fetch("http://rex-lark/v1/monitor", { unix: sockPath, method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ on: true, pad: "x".repeat(70 * 1024) }) });
    expect(bigMon.status).toBe(413); // the same 64 KiB cap as /v1/send
    expect((await fetch("http://rex-lark/other", { unix: sockPath })).status).toBe(404);
    const health = await fetch("http://rex-lark/v1/status", { unix: sockPath });
    expect(await health.json()).toEqual({ ok: true, pid: process.pid, startedAt: "2026-11-26T00:00:00.000Z", bindings: 2, botName: "Rex on Air" });
    await server.stop();
  });
});
