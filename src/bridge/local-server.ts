/**
 * Unix-socket HTTP endpoint so `rex-lark reply/notify` (run by an agent inside a tab) can hand a
 * message to the running bridge, which owns the single Feishu connection.
 */
import { unlinkSync } from "node:fs";

export interface LocalServerOptions {
  sockPath: string;
  /** Served on GET /v1/status so `rex-lark status` can tell whether a bridge owns the socket. */
  status: () => { bindings: number; startedAt: string; botName?: string };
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
      if (url.pathname !== "/v1/send") return new Response("not found\n", { status: 404 });
      if (req.method !== "POST") return new Response("method not allowed\n", { status: 405 });
      let body: unknown;
      try {
        body = await req.json();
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
