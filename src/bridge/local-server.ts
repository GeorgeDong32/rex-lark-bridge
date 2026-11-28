/**
 * Unix-socket HTTP endpoint so `rex-lark reply/notify` (run by an agent inside a tab) can hand a
 * message to the running bridge, which owns the single Feishu connection.
 */
import { unlinkSync } from "node:fs";

const MAX_BODY_BYTES = 64 * 1024;

export interface LocalServerOptions {
  sockPath: string;
  /** Served on GET /v1/status so `rex-lark status` can tell whether a bridge owns the socket. */
  status: () => { bindings: number; startedAt: string; botName?: string };
  /** `rex-lark monitor on` arrives here so the broadcast and its Done suppression run in-process; off only flips the switch. */
  monitor?: (on: boolean) => Promise<{ delivered: string[]; skipped: string[] } | null>;
  send: (body: { blockId: string; text: string; kind: "reply" | "notify" }) => Promise<{ ok: true; chatId: string } | { ok: false; reason: string }>;
}

export async function startLocalServer(opts: LocalServerOptions): Promise<{ stop(): Promise<void> }> {
  try {
    unlinkSync(opts.sockPath);
  } catch {
    // no stale socket
  }
  const server = Bun.serve({
    unix: opts.sockPath,
    async fetch(req) {
      const url = new URL(req.url);
      if (url.pathname === "/v1/status" && req.method === "GET") return Response.json({ ok: true, pid: process.pid, ...opts.status() });
      if (url.pathname === "/v1/monitor" && req.method === "POST") {
        if (!opts.monitor) return new Response("monitor not supported\n", { status: 404 });
        const body = (await req.json().catch(() => null)) as { on?: unknown } | null;
        if (typeof body?.on !== "boolean") return new Response("on (boolean) required\n", { status: 400 });
        return Response.json((await opts.monitor(body.on)) ?? { ok: true });
      }
      if (url.pathname !== "/v1/send") return new Response("not found\n", { status: 404 });
      if (req.method !== "POST") return new Response("method not allowed\n", { status: 405 });
      const declared = Number(req.headers.get("content-length") ?? Number.NaN);
      if (declared > MAX_BODY_BYTES) return new Response("body too large\n", { status: 413 });
      let body: unknown;
      try {
        const raw = await req.text();
        if (raw.length > MAX_BODY_BYTES) return new Response("body too large\n", { status: 413 });
        body = JSON.parse(raw);
      } catch {
        return new Response("invalid json\n", { status: 400 });
      }
      const b = body as { blockId?: unknown; text?: unknown; kind?: unknown };
      if (typeof b.blockId !== "string" || typeof b.text !== "string") return new Response("blockId and text required\n", { status: 400 });
      const kind = b.kind === "notify" ? "notify" : "reply";
      const result = await opts.send({ blockId: b.blockId, text: b.text, kind });
      return Response.json(result, { status: result.ok ? 200 : 409 });
    },
  });
  return {
    async stop() {
      server.stop(true);
      try {
        unlinkSync(opts.sockPath);
      } catch {
        // already gone
      }
    },
  };
}
