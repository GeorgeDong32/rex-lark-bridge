/**
 * What the running bridge serves on its Unix socket and what the CLI sends: routes and shapes live
 * here once, so `local-server.ts` (the server) and `bridge-client.ts` (the CLI) cannot drift apart.
 */

export const ROUTES = {
  status: "/v1/status",
  send: "/v1/send",
  monitor: "/v1/monitor",
} as const;

/** Served on GET status: whether a bridge owns the socket, and which. */
export interface BridgeStatus {
  startedAt: string;
  bindings: number;
  botName?: string;
  /** Each connected identity and the bot name Feishu shows for it. */
  profiles?: { name: string; botName?: string }[];
}

export interface StatusResponse extends BridgeStatus {
  ok: true;
  pid: number;
}

/** `rex-lark reply | notify [--file]` as the CLI hands it over. */
export interface SendRequest {
  blockId: string;
  text: string;
  kind: "reply" | "notify";
  files?: string[];
  /** Where to send when the tab is bound to several chats: "home", a chat id, or a channel label. */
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
