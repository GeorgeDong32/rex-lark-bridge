/**
 * Inbound messages for chats bound to a stream: queued per binding until a listener takes them. One
 * listener per binding; while nobody listens, the most recent messages wait within bounds. Nothing
 * here touches Feishu or Rex; the bridge decides what goes in.
 */
import type { ResourceRef } from "./lark-resources.ts";

export type StreamResource = { type: ResourceRef["type"]; fileKey: string; fileName?: string; path?: string; error?: string };

export type InboundFrame =
  | { type: "hello"; chatId: string; profile: string; buffered: number }
  | {
      type: "message";
      chatId: string;
      profile: string;
      messageId: string;
      replyTo?: string;
      text: string;
      authorName?: string;
      resources: StreamResource[];
      at: number;
    }
  | { type: "end"; chatId: string; profile: string; reason: string };

export const STREAM_BUFFER_MAX = 50;
export const STREAM_BUFFER_TTL_MS = 30 * 60_000;

export type Sink = (frame: InboundFrame) => void;

interface Slot {
  sink: Sink | null;
  buffer: Extract<InboundFrame, { type: "message" }>[];
  dropped: number;
}

export interface StreamRegistry {
  /** Queue a message; true when a listener took it live. */
  push(profile: string, chatId: string, msg: Omit<Extract<InboundFrame, { type: "message" }>, "type" | "chatId" | "profile">): boolean;
  /** Take the binding's listener slot synchronously; the caller then replays `buffered` through the sink. */
  attach(profile: string, chatId: string, sink: Sink): { ok: true; buffered: Extract<InboundFrame, { type: "message" }>[] } | { ok: false; status: 409 };
  detach(profile: string, chatId: string, sink: Sink): void;
  /** Tell the listener why and close the slot; false when nobody was listening. */
  end(profile: string, chatId: string, reason: string): boolean;
  stats(profile: string, chatId: string): { listening: boolean; buffered: number; dropped: number };
  forget(profile: string, chatId: string): void;
  endAll(reason: string): void;
}

const key = (profile: string, chatId: string) => `${profile}:${chatId}`;

export function createStreamRegistry(opts: { max?: number; ttlMs?: number; now?: () => number } = {}): StreamRegistry {
  const max = opts.max ?? STREAM_BUFFER_MAX;
  const ttl = opts.ttlMs ?? STREAM_BUFFER_TTL_MS;
  const now = opts.now ?? (() => Date.now());
  const slots = new Map<string, Slot>();
  const slot = (profile: string, chatId: string) => slots.get(key(profile, chatId)) ?? { sink: null, buffer: [], dropped: 0 };

  const trim = (s: Slot) => {
    const cutoff = now() - ttl;
    while (s.buffer.length && (s.buffer[0]!.at < cutoff || s.buffer.length > max)) {
      s.buffer.shift();
      s.dropped++;
    }
  };

  /** A sink that throws has lost its listener: the frame goes back into the buffer. */
  const deliver = (s: Slot, frame: InboundFrame): boolean => {
    if (!s.sink) return false;
    try {
      s.sink(frame);
      return true;
    } catch {
      s.sink = null;
      return false;
    }
  };

  const save = (k: string, s: Slot) => slots.set(k, s);

  return {
    push(profile, chatId, msg) {
      const k = key(profile, chatId);
      const s = slot(profile, chatId);
      trim(s);
      const frame: InboundFrame = { type: "message", chatId, profile, ...msg };
      if (!deliver(s, frame)) {
        s.buffer.push(frame);
        trim(s);
      }
      save(k, s);
      return s.sink !== null;
    },
    attach(profile, chatId, sink) {
      const k = key(profile, chatId);
      const s = slot(profile, chatId);
      if (s.sink) return { ok: false, status: 409 };
      trim(s);
      s.sink = sink;
      const buffered = s.buffer;
      s.buffer = [];
      save(k, s);
      return { ok: true, buffered };
    },
    detach(profile, chatId, sink) {
      const k = key(profile, chatId);
      const s = slots.get(k);
      if (s && s.sink === sink) s.sink = null;
    },
    end(profile, chatId, reason) {
      const k = key(profile, chatId);
      const s = slots.get(k);
      const was = deliver(s ?? { sink: null, buffer: [], dropped: 0 }, { type: "end", chatId, profile, reason });
      slots.delete(k);
      return was;
    },
    stats(profile, chatId) {
      const s = slot(profile, chatId);
      trim(s);
      return { listening: s.sink !== null, buffered: s.buffer.length, dropped: s.dropped };
    },
    forget(profile, chatId) {
      slots.delete(key(profile, chatId));
    },
    endAll(reason) {
      // oxlint-disable-next-line unicorn/no-useless-spread -- end() deletes from the map while it is iterated
      for (const k of [...slots.keys()]) {
        const [profile, chatId] = [k.slice(0, k.indexOf(":")), k.slice(k.indexOf(":") + 1)];
        this.end(profile, chatId, reason);
      }
    },
  };
}
