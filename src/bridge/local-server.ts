/**
 * Unix-socket HTTP endpoint so `rex-lark reply/notify` (run by an agent inside a tab) can hand a
 * message to the running bridge, which owns the single Feishu connection.
 */
import { rmSync } from "node:fs";
import { MAX_AGENT_FILES, ROUTES, type BridgeStatus, type MonitorBroadcast, type SendRequest, type SendResponse, type StatusResponse } from "./protocol.ts";

const MAX_BODY_BYTES = 64 * 1024;
/** How long whoever owns the socket gets to answer before we refuse to touch the socket file. */
const PROBE_MS = 3000;

export interface LocalServerOptions {
  sockPath: string;
  /** Served on GET status so `rex-lark status` can tell whether a bridge owns the socket. */
  status: () => BridgeStatus;
  /** `rex-lark monitor on` arrives here so the broadcast and its Done suppression run in-process; off only flips the switch. */
  monitor?: (on: boolean) => Promise<MonitorBroadcast | null>;
  send: (body: SendRequest) => Promise<SendResponse>;
}

/** Something answers on the socket, or something is there that neither answers nor is clearly stale: the file is left alone. */
export class SocketInUseError extends Error {}

/**
 * `fetch` error codes that mean "a socket file is here but nobody is listening": no file, a plain file,
 * or a listener that died without cleanup. Anything else (a timeout, EACCES, …) is unknown, and unknown
 * is a refusal: the only way to lose a live bridge's socket is to never touch an uncertain one.
 */
export function isStaleSocketCode(code: string): boolean {
  return code === "ENOENT" || code === "ENOTSOCK" || code === "ECONNREFUSED";
}

/**
 * Two bridges would split the Feishu event stream and double-inject, so the socket's current owner
 * has the last word on who serves it, whatever flag the caller was given.
 */
async function refuseIfOwned(sockPath: string): Promise<void> {
  const probe = await fetch(`http://rex-lark${ROUTES.status}`, { unix: sockPath, signal: AbortSignal.timeout(PROBE_MS) }).then(
    () => "live",
    (err: Error & { code?: string }) => err.code ?? "unknown",
  );
  if (probe === "live") throw new SocketInUseError("socket 已有 bridge 响应");
  if (!isStaleSocketCode(probe)) {
    throw new SocketInUseError(`${sockPath} 存在但 ${PROBE_MS}ms 内无响应（bridge 卡住？），未动它；确认没有 bridge 在跑后删掉它再启动`);
  }
}

/** JSON body under MAX_BODY_BYTES for every POST route; the status code is the response when it fails. */
async function readJsonBody(req: Request): Promise<{ ok: true; body: unknown } | { ok: false; status: 400 | 413 }> {
  const declared = Number(req.headers.get("content-length") ?? Number.NaN);
  if (declared > MAX_BODY_BYTES) return { ok: false, status: 413 };
  try {
    const raw = await req.text();
    if (raw.length > MAX_BODY_BYTES) return { ok: false, status: 413 };
    return { ok: true, body: JSON.parse(raw) };
  } catch {
    return { ok: false, status: 400 };
  }
}

const bodyError = (r: { status: 400 | 413 }) => new Response(r.status === 413 ? "body too large\n" : "invalid json\n", { status: r.status });

export async function startLocalServer(opts: LocalServerOptions): Promise<{ stop(): Promise<void> }> {
  await refuseIfOwned(opts.sockPath);
  rmSync(opts.sockPath, { force: true });
  const server = Bun.serve({
    unix: opts.sockPath,
    async fetch(req) {
      const url = new URL(req.url);
      if (url.pathname === ROUTES.status && req.method === "GET") {
        const status: StatusResponse = { ok: true, pid: process.pid, ...opts.status() };
        return Response.json(status);
      }
      if (url.pathname === ROUTES.monitor && req.method === "POST") {
        if (!opts.monitor) return new Response("monitor not supported\n", { status: 404 });
        const body = await readJsonBody(req);
        if (!body.ok) return bodyError(body);
        if (typeof (body.body as { on?: unknown } | null)?.on !== "boolean") return new Response("on (boolean) required\n", { status: 400 });
        return Response.json((await opts.monitor((body.body as { on: boolean }).on)) ?? { ok: true });
      }
      if (url.pathname !== ROUTES.send) return new Response("not found\n", { status: 404 });
      if (req.method !== "POST") return new Response("method not allowed\n", { status: 405 });
      const body = await readJsonBody(req);
      if (!body.ok) return bodyError(body);
      const b = (body.body ?? {}) as { blockId?: unknown; text?: unknown; kind?: unknown; files?: unknown; to?: unknown };
      const files = Array.isArray(b.files) ? b.files : [];
      if (typeof b.blockId !== "string" || typeof b.text !== "string") return new Response("blockId and text required\n", { status: 400 });
      if (!b.text && files.length === 0) return new Response("text or files required\n", { status: 400 });
      if (files.length > MAX_AGENT_FILES || files.some((f) => typeof f !== "string")) return new Response(`files: at most ${MAX_AGENT_FILES} paths\n`, { status: 400 });
      if (b.to !== undefined && (typeof b.to !== "string" || b.to.length > 128)) return new Response("to: a channel label or chat id, at most 128 characters\n", { status: 400 });
      const kind = b.kind === "notify" ? "notify" : "reply";
      const result = await opts.send({ blockId: b.blockId, text: b.text, kind, files: files as string[], to: b.to });
      return Response.json(result, { status: result.ok ? 200 : 409 });
    },
  });
  return {
    async stop() {
      server.stop(true);
      rmSync(opts.sockPath, { force: true });
    },
  };
}
