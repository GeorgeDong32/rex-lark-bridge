import { describe, expect, test } from "bun:test";
import { createLarkRest } from "../src/bridge/lark-rest.ts";

const creds = { appId: "cli_app", appSecret: "secret", domain: "feishu" as const };

describe("createLarkRest", () => {
  test("the bearer is a tenant token, fetched once and reused", async () => {
    const calls: { url: string; auth: string | null }[] = [];
    const prev = globalThis.fetch;
    globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
      calls.push({ url: String(url), auth: new Headers(init?.headers).get("authorization") });
      return Response.json(String(url).endsWith("/tenant_access_token/internal") ? { code: 0, tenant_access_token: "t-1", expire: 3600 } : { code: 0 });
    }) as typeof fetch;
    try {
      const rest = createLarkRest(creds);
      await (await rest.get("/open-apis/im/v1/chats/oc_x")).json();
      await (await rest.postJson("/open-apis/im/v1/messages", {})).json();
      expect(calls.map((c) => c.auth)).toEqual([null, "Bearer t-1", "Bearer t-1"]);
      expect(calls[0]!.url).toBe("https://open.feishu.cn/open-apis/auth/v3/tenant_access_token/internal");
    } finally {
      globalThis.fetch = prev;
    }
  });

  test("a call that never answers gives up after its timeout, instead of hanging the bridge", async () => {
    const server = Bun.serve({
      port: 0,
      fetch(req) {
        if (new URL(req.url).pathname.endsWith("/tenant_access_token/internal")) return Response.json({ code: 0, tenant_access_token: "t-1", expire: 3600 });
        return new Promise<Response>(() => {}); // headers never arrive
      },
    });
    const signals: AbortSignal[] = [];
    const prev = globalThis.fetch;
    const real = prev;
    globalThis.fetch = ((url: unknown, init?: RequestInit) => {
      signals.push(init!.signal as AbortSignal);
      return real(`http://127.0.0.1:${server.port}${new URL(String(url)).pathname}`, init);
    }) as typeof fetch;
    try {
      const rest = createLarkRest(creds, { requestMs: 50, uploadMs: 60 });
      const t0 = Date.now();
      await expect(rest.get("/open-apis/im/v1/chats/oc_x")).rejects.toThrow();
      expect(Date.now() - t0).toBeLessThan(2_000);
      expect(signals.at(-1)!.aborted).toBe(true); // the stalled request's own signal gave up
    } finally {
      globalThis.fetch = prev;
      await server.stop(true);
    }
  });

  test("a body that stops arriving is cut off too", async () => {
    let served = 0;
    const server = Bun.serve({
      port: 0,
      async fetch(req) {
        served++;
        if (new URL(req.url).pathname.endsWith("/tenant_access_token/internal")) return Response.json({ code: 0, tenant_access_token: "t-1", expire: 3600 });
        return new Response(new ReadableStream({ start: (c) => void c.enqueue(new TextEncoder().encode('{"code":0,"data":')) }), {
          headers: { "content-type": "application/json" },
        });
      },
    });
    const prev = globalThis.fetch;
    const real = prev;
    globalThis.fetch = ((url: unknown, init?: RequestInit) => {
      const target = new URL(String(url));
      return real(`http://127.0.0.1:${server.port}${target.pathname}`, init);
    }) as typeof fetch;
    try {
      const rest = createLarkRest(creds, { requestMs: 100, uploadMs: 150 });
      const t0 = Date.now();
      await expect((await rest.get("/open-apis/im/v1/chats/oc_x")).json()).rejects.toThrow();
      expect(Date.now() - t0).toBeLessThan(2_000);
      expect(served).toBe(2);
    } finally {
      globalThis.fetch = prev;
      await server.stop(true);
    }
  });
});
