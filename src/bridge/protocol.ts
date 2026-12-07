/**
 * What the running bridge serves on its Unix socket and what the CLI sends: routes and shapes live
 * here once, so `local-server.ts` (the server) and `bridge-client.ts` (the CLI) cannot drift apart.
 */

export const ROUTES = {
  status: "/v1/status",
  send: "/v1/send",
  monitor: "/v1/monitor",
  /** `rex-lark listen`: a long-lived response of newline-delimited frames for stream bindings. */
  inbound: "/v1/inbound",
  /** `rex-lark bindings rm` with the bridge up: the same path as the chat's `unbind`. */
  unbind: "/v1/unbind",
} as const;

/** Served on GET status: whether a bridge owns the socket, and which. */
/** A chat bound to a stream, as `rex-lark status` shows it. */
export interface StreamStatus {
  profile: string;
  chatId: string;
  label: string | null;
  listening: boolean;
  buffered: number;
  dropped: number;
}

export interface BridgeStatus {
  startedAt: string;
  bindings: number;
  botName?: string;
  /** Each connected identity and the bot name Feishu shows for it. */
  profiles?: { name: string; botName?: string }[];
  streams?: StreamStatus[];
  /** The names of the bound chats the bridge has learned, by `profile:chatId`; a chat missing here is the CLI's to ask for. */
  chatLabels?: Record<string, string>;
  /** What the bridge knows of itself: its memory, whether the Rex event stream is up, each Feishu connection. */
  rssBytes?: number;
  rexEventsConnected?: boolean;
  health?: Record<string, import("./transport.ts").TransportHealth>;
}

export interface StatusResponse extends BridgeStatus {
  ok: true;
  pid: number;
}

/** `rex-lark reply | notify [--file]` as the CLI hands it over. */
/** Where a send goes: the sender's tab (with an optional channel), or the chat a stream binding serves — never both. */
export type SendTarget = { blockId: string; to?: string; chatId?: never; profile?: never } | { chatId: string; profile?: string; blockId?: never; to?: never };

export type SendRequest = SendTarget & {
  text: string;
  kind: "reply" | "notify";
  files?: string[];
};

/** The socket's JSON as a `SendRequest`, or the reason it is not one; the only place the shape is checked. */
export function parseSendRequest(body: unknown): { ok: true; req: SendRequest } | { ok: false; reason: string } {
  const no = (reason: string): { ok: false; reason: string } => ({ ok: false, reason });
  const b = (body ?? {}) as Record<string, unknown>;
  if (typeof b.text !== "string") return no("text required");
  const files = Array.isArray(b.files) ? b.files : [];
  const byChat = typeof b.chatId === "string" && b.chatId.length > 0 && b.chatId.length <= 128;
  const byBlock = typeof b.blockId === "string" && b.blockId.length > 0;
  if (byChat === byBlock) return no("exactly one of blockId or chatId required");
  if (byChat && b.profile !== undefined && (typeof b.profile !== "string" || b.profile.length > 64)) return no("profile: at most 64 characters");
  if (byChat && b.to !== undefined) return no("to is for a tab with several channels; a stream binding has one");
  if (!b.text && files.length === 0) return no("text or files required");
  if (files.length > MAX_AGENT_FILES || files.some((f) => typeof f !== "string")) return no(`files: at most ${MAX_AGENT_FILES} paths`);
  if (b.to !== undefined && (typeof b.to !== "string" || b.to.length > 128)) return no("to: a chat id or home, at most 128 characters");
  const target: SendTarget = byChat
    ? { chatId: b.chatId as string, profile: b.profile as string | undefined }
    : { blockId: b.blockId as string, to: b.to as string | undefined };
  return { ok: true, req: { ...target, text: b.text, kind: b.kind === "notify" ? "notify" : "reply", files: files as string[] } };
}

/** Files per `rex-lark reply --file`. */
export const MAX_AGENT_FILES = 4;

/** The bridge always reports `files` on success; the CLI reads it optionally so older bridges stay compatible. */
export type SendResponse = { ok: true; chatId: string; channel?: string; files?: { sent: string[]; failed: string[] } } | { ok: false; reason: string };

/** `monitor on` through the bridge: what the broadcast did. `off` only flips the switch. */
export interface MonitorBroadcast {
  delivered: string[];
  skipped: string[];
}
