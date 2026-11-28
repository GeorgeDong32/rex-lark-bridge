import { describe, expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { startLocalServer } from "../src/bridge/local-server.ts";

describe("local server", () => {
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
    expect((await fetch("http://rex-lark/other", { unix: sockPath })).status).toBe(404);
    const health = await fetch("http://rex-lark/v1/status", { unix: sockPath });
    expect(await health.json()).toEqual({ ok: true, pid: process.pid, startedAt: "2026-11-26T00:00:00.000Z", bindings: 2, botName: "Rex on Air" });
    await server.stop();
  });
});
