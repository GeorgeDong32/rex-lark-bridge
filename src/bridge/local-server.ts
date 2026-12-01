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
  /** `rex-lark listen --chat …`: takes the listener slots and answers with the stream the frames go into. */
  inbound?: (profile: string, chats: string[]) => { status: 200; stream: ReadableStream<Uint8Array> } | { status: 400 | 404 | 409; message: string };
  /** `rex-lark bindings rm` while the bridge runs, so a stream's listener hears the end of it. */
  unbind?: (profile: string, chatId: string) => Promise<SendResponse>;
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

const bodyError = (r: { status: 400 | 413 }) => refusal(r.status, r.status === 413 ? "body too large" : "invalid json");
/** A refusal the CLI can show as-is: the same shape as a bridge that answered `ok: false`. */
const refusal = (status: 400 | 405 | 413, reason: string): Response => Response.json({ ok: false, reason: reason.trimEnd() }, { status });

/**
 * Bun's default idle timeout (10 s) closes a streaming response that goes quiet, which is exactly what
 * `rex-lark listen` does between messages. On Bun 1.4.5 the per-request `server.timeout(req, 0)` does not
 * prevent that; only the server-level setting does. The socket is owner-only, so an unlimited idle
 * connection costs nothing but a file descriptor.
 */
export const SERVER_IDLE_TIMEOUT_SECONDS = 0;

export async function startLocalServer(opts: LocalServerOptions): Promise<{ stop(): Promise<void> }> {
  await refuseIfOwned(opts.sockPath);
  rmSync(opts.sockPath, { force: true });
  const server = Bun.serve({
    unix: opts.sockPath,
    // bun-types declares idleTimeout for port-bound servers only; the runtime honors it on a unix socket too
    ...({ idleTimeout: SERVER_IDLE_TIMEOUT_SECONDS } as object),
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
      const streamed = streamRoutes(opts, req, url);
      if (streamed) return streamed;
      if (url.pathname !== ROUTES.send) return new Response("not found\n", { status: 404 });
      if (req.method !== "POST") return refusal(405, "method not allowed\n");
      const body = await readJsonBody(req);
      if (!body.ok) return bodyError(body);
      const b = (body.body ?? {}) as { blockId?: unknown; chatId?: unknown; profile?: unknown; text?: unknown; kind?: unknown; files?: unknown; to?: unknown };
      const files = Array.isArray(b.files) ? b.files : [];
      if (typeof b.text !== "string") return refusal(400, "text required\n");
      const byChat = typeof b.chatId === "string" && b.chatId.length > 0 && b.chatId.length <= 128;
      const byBlock = typeof b.blockId === "string" && b.blockId.length > 0;
      if (byChat === byBlock) return refusal(400, "exactly one of blockId or chatId required\n");
      if (byChat && b.profile !== undefined && (typeof b.profile !== "string" || b.profile.length > 64)) return refusal(400, "profile: at most 64 characters\n");
      if (byChat && b.to !== undefined) return refusal(400, "to is for a tab with several channels; a stream binding has one\n");
      if (!b.text && files.length === 0) return refusal(400, "text or files required\n");
      if (files.length > MAX_AGENT_FILES || files.some((f) => typeof f !== "string")) return refusal(400, `files: at most ${MAX_AGENT_FILES} paths\n`);
      if (b.to !== undefined && (typeof b.to !== "string" || b.to.length > 128)) return refusal(400, "to: a channel label or chat id, at most 128 characters\n");
      const kind = b.kind === "notify" ? "notify" : "reply";
      const result = await opts.send({
        ...(byChat ? { chatId: b.chatId as string, profile: b.profile as string | undefined } : { blockId: b.blockId as string }),
        text: b.text,
        kind,
        files: files as string[],
        to: b.to as string | undefined,
      });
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

/** Routes for `rex-lark listen` and `bindings rm`; after the status and monitor routes. */
function streamRoutes(opts: LocalServerOptions, req: Request, url: URL): Response | Promise<Response> | null {
  if (url.pathname === ROUTES.inbound && req.method === "GET") {
    if (!opts.inbound) return new Response("not supported\n", { status: 404 });
    const profile = url.searchParams.get("profile") ?? "rex";
    const chats = url.searchParams.getAll("chat").filter((c) => c.length > 0);
    if (!chats.length || chats.length > 32 || chats.some((c) => c.length > 128)) return new Response("chat: one to 32 chat ids, at most 128 characters each\n", { status: 400 });
    const r = opts.inbound(profile, chats);
    if (!("stream" in r)) return new Response(`${r.message}\n`, { status: r.status });
    return new Response(r.stream, { headers: { "content-type": "application/x-ndjson", "cache-control": "no-store" } });
  }
  if (url.pathname === ROUTES.unbind && req.method === "POST") {
    if (!opts.unbind) return new Response("not supported\n", { status: 404 });
    return readJsonBody(req).then((body) => {
      if (!body.ok) return bodyError(body);
      const b = (body.body ?? {}) as { profile?: unknown; chatId?: unknown };
      if (typeof b.chatId !== "string" || !b.chatId) return new Response("chatId required\n", { status: 400 });
      return opts.unbind!(typeof b.profile === "string" && b.profile ? b.profile : "rex", b.chatId).then(Response.json);
    });
  }
  return null;
}
