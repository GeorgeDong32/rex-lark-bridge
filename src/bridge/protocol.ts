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
}

export interface StatusResponse extends BridgeStatus {
  ok: true;
  pid: number;
}

/** `rex-lark reply | notify [--file]` as the CLI hands it over. */
export interface SendRequest {
  /** The sender's tab, or for a stream binding the chat it serves (exactly one of the two). */
  blockId?: string;
  chatId?: string;
  profile?: string;
  text: string;
  kind: "reply" | "notify";
  files?: string[];
  /** Where to send when the tab is bound to several chats: "home" or a chat id. Not for stream bindings. */
  to?: string;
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
