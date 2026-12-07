import { describe, expect, test } from "bun:test";
import { REST_RETRY_WAITS_MS, createLarkRest } from "../src/bridge/lark-rest.ts";

/** A fetch stand-in: the token endpoint answers, every other path goes through `answer`. */
function fakeFetch(answer: (path: string, attempt: number) => Response | Promise<Response> | never) {
  const calls: { path: string; attempt: number }[] = [];
  const counts = new Map<string, number>();
  const prev = globalThis.fetch;
  globalThis.fetch = (async (url: string | URL | Request) => {
    const path = new URL(String(url)).pathname;
    if (path.endsWith("/tenant_access_token/internal"))
      return Response.json({ code: 0, tenant_access_token: `t-${(counts.set("token", (counts.get("token") ?? 0) + 1), counts.get("token"))}`, expire: 3600 });
    const attempt = (counts.set(path, (counts.get(path) ?? 0) + 1), counts.get(path)!);
    calls.push({ path, attempt });
    return answer(path, attempt);
  }) as typeof fetch;
  return {
    calls,
    tokenRequests: () => counts.get("token") ?? 0,
    restore: () => {
      globalThis.fetch = prev;
    },
  };
}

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

  test("calls that start together while the token is missing share one token request", async () => {
    const fake = fakeFetch(() => Response.json({ code: 0 }));
    try {
      const rest = createLarkRest(creds);
      await Promise.all(Array.from({ length: 5 }, (_, i) => rest.get(`/open-apis/im/v1/chats/oc_${i}`).then((r) => r.json())));
      expect(fake.tokenRequests()).toBe(1);
    } finally {
      fake.restore();
    }
  });

  test("the retry waits are 0.5 s, 1.5 s, 4 s, a fifth either way with the roll of the dice", async () => {
    expect(REST_RETRY_WAITS_MS).toEqual([500, 1500, 4000]);
    const real = Bun.sleep;
    const waits: number[] = [];
    const rolls = [0, 1, 0.5];
    Math.random = () => rolls.shift() ?? 0.5;
    (Bun as unknown as { sleep: (ms: number) => Promise<unknown> }).sleep = (ms: number) => {
      waits.push(ms);
      return Promise.resolve();
    };
    try {
      const fake = fakeFetch((_path, attempt) => (attempt < 4 ? new Response("", { status: 503 }) : Response.json({ code: 0 })));
      try {
        await (await createLarkRest(creds).get("/open-apis/im/v1/chats/oc_x")).json();
        expect(fake.calls.map((c) => c.attempt)).toEqual([1, 2, 3, 4]);
        expect(waits).toEqual([400, 1800, 4000]); // the lowest, the highest and the middle roll: a fifth either way
      } finally {
        fake.restore();
      }
    } finally {
      (Bun as unknown as { sleep: typeof real }).sleep = real;
      Math.random = (() => {
        let s = 12345;
        return () => (s = (s * 16807) % 2147483647) / 2147483647;
      })();
    }
  });

  test("a connection failure, a 429 and a 5xx each get three more tries, then the last answer is the caller's", async () => {
    const fake = fakeFetch((_path, attempt) => {
      if (attempt === 1) throw new TypeError("Unable to connect");
      if (attempt === 2) return new Response("", { status: 429 });
      if (attempt === 3) return new Response("", { status: 502 });
      return Response.json({ code: 0, data: { name: "ok" } });
    });
    try {
      const rest = createLarkRest(creds, { retryWaitsMs: [0, 0, 0] });
      expect(await (await rest.get("/open-apis/im/v1/chats/oc_x")).json()).toEqual({ code: 0, data: { name: "ok" } });
      expect(await (await rest.postJson("/open-apis/im/v1/messages", {})).json()).toEqual({ code: 0, data: { name: "ok" } });
      const always = fakeFetch(() => new Response("", { status: 500 }));
      try {
        const res = await createLarkRest(creds, { retryWaitsMs: [0, 0, 0] }).get("/open-apis/im/v1/chats/oc_x");
        expect(res.status).toBe(500);
        expect(always.calls).toHaveLength(4);
      } finally {
        always.restore();
      }
    } finally {
      fake.restore();
    }
  });

  test("a dead token is replaced and the call made once more; a token that stays dead is not chased", async () => {
    const dead = fakeFetch((_path, attempt) =>
      attempt === 1 ? Response.json({ code: 99991663, msg: "Invalid access token" }, { status: 400 }) : Response.json({ code: 0, data: { ok: true } }),
    );
    try {
      const body = await (await createLarkRest(creds, { retryWaitsMs: [0, 0, 0] }).get("/open-apis/bot/v3/info")).json();
      expect(body).toEqual({ code: 0, data: { ok: true } });
      expect(dead.calls).toHaveLength(2);
      expect(dead.tokenRequests()).toBe(2);
    } finally {
      dead.restore();
    }
    const stillDead = fakeFetch(() => Response.json({ code: 99991663, msg: "Invalid access token" }, { status: 400 }));
    try {
      const res = await createLarkRest(creds, { retryWaitsMs: [0, 0, 0] }).get("/open-apis/bot/v3/info");
      expect(res.status).toBe(400);
      expect(stillDead.calls).toHaveLength(2);
      expect(stillDead.tokenRequests()).toBe(2);
    } finally {
      stillDead.restore();
    }
  });

  test("an upload is not retried: a second 60 MB attempt is the sender's decision, not the bridge's", async () => {
    const fake = fakeFetch(() => new Response("", { status: 503 }));
    try {
      const form = new FormData();
      form.set("file", new Blob(["x"]), "x.txt");
      form.set("file_type", "opus");
      const res = await createLarkRest(creds, { retryWaitsMs: [0, 0, 0] }).postForm("/open-apis/im/v1/files", form);
      expect(res.status).toBe(503);
      expect(fake.calls).toHaveLength(1);
    } finally {
      fake.restore();
    }
  });
});
