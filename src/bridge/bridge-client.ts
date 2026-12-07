/**
 * The CLI's side of the bridge's Unix socket: `rex-lark status / reply / notify / monitor` run in
 * another process (often inside an agent's tab) and hand the work to the running bridge.
 */
import { ROUTES, type MonitorBroadcast, type SendRequest, type SendResponse, type StatusResponse } from "./protocol.ts";

export type MonitorOutcome = { reached: true; broadcast: MonitorBroadcast | null } | { reached: false };

export interface BridgeClient {
  /** Null when nothing answers on the socket (the bridge is not running). */
  status(): Promise<StatusResponse | null>;
  /** Throws when nothing answers; a refusal from the bridge comes back as `ok: false`. */
  send(req: SendRequest): Promise<SendResponse>;
  /** `reached: false` when nothing answers or the call failed; the broadcast may take a while (one injection per terminal). */
  monitor(on: boolean): Promise<MonitorOutcome>;
  /** `rex-lark listen`: a refusal comes back as a status; `body` is then null. Throws when nothing answers. */
  inbound(profile: string, chats: string[], signal: AbortSignal): Promise<{ status: number; body: ReadableStream<Uint8Array> | null; message: string }>;
  /** `rex-lark bindings rm` with the bridge up: the chat's `unbind` without the chat reply. */
  unbind(profile: string, chatId: string): Promise<SendResponse>;
}

export function createBridgeClient(sockPath: string, timeoutMs = 1500): BridgeClient {
  const post = async <T>(route: string, body: unknown, timeout: number): Promise<T | null> => {
    try {
      const res = await fetch(`http://rex-lark${route}`, {
        unix: sockPath,
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(body),
        signal: AbortSignal.timeout(timeout),
      });
      return res.ok ? ((await res.json()) as T) : null;
    } catch {
      return null;
    }
  };
  return {
    async status() {
      try {
        const res = await fetch(`http://rex-lark${ROUTES.status}`, { unix: sockPath, signal: AbortSignal.timeout(timeoutMs) });
        return res.ok ? ((await res.json()) as StatusResponse) : null;
      } catch {
        return null;
      }
    },
    async send(req) {
      const res = await fetch(`http://rex-lark${ROUTES.send}`, {
        unix: sockPath,
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(req),
      });
      if (res.ok) return (await res.json()) as SendResponse;
      const reason = await res.text().catch(() => "");
      try {
        return JSON.parse(reason) as SendResponse;
      } catch {
        return { ok: false, reason: reason.trim() || `bridge 回了 ${res.status}` };
      }
    },
    async monitor(on) {
      const r = await post<MonitorBroadcast | { ok: true }>(ROUTES.monitor, { on }, 120_000);
      return r === null ? { reached: false } : { reached: true, broadcast: "delivered" in r ? r : null };
    },
    async inbound(profile, chats, signal) {
      const q = new URLSearchParams({ profile });
      for (const c of chats) q.append("chat", c);
      const res = await fetch(`http://rex-lark${ROUTES.inbound}?${q}`, { unix: sockPath, signal });
      return { status: res.status, body: res.ok ? res.body : null, message: res.ok ? "" : await res.text().catch(() => "") };
    },
    unbind(profile, chatId) {
      return post<SendResponse>(ROUTES.unbind, { profile, chatId }, 10_000).then((r) => r ?? { ok: false, reason: "bridge 没有应答" });
    },
  };
}

/** Fail here, before a second Feishu connection is opened; `startLocalServer` is the authority on the socket itself. */
export async function bridgeIsRunning(sockPath: string): Promise<boolean> {
  return (await createBridgeClient(sockPath).status()) !== null;
}
