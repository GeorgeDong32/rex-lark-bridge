import type { Database } from "bun:sqlite";
import { Settings } from "../db.ts";

export interface Channel {
  chatId: string;
  /** The group's name, or 私聊 for a direct message. */
  label: string;
  home: boolean;
}

/**
 * A tab may be bound to several chats under its profile. One of them is its home channel: everything the
 * agent sends without `--to` goes there. Home is a property of the tab, kept in settings as
 * `home:<profile>:<block_id>` → chat_id, so it needs no schema of its own and leaves with the binding.
 */
export const Home = {
  get(db: Database, profile: string, blockId: string): string | null {
    return Settings.get(db, `home:${profile}:${blockId}`);
  },
  set(db: Database, profile: string, blockId: string, chatId: string): void {
    Settings.set(db, `home:${profile}:${blockId}`, chatId);
  },
  clear(db: Database, profile: string, blockId: string): void {
    db.query("DELETE FROM settings WHERE key = ?").run(`home:${profile}:${blockId}`);
  },
  /** No tab keeps a chat as home once that chat is unbound. */
  clearChat(db: Database, chatId: string): void {
    db.query("DELETE FROM settings WHERE key LIKE 'home:%' AND value = ?").run(chatId);
  },
  chatIds(db: Database): Set<string> {
    return new Set((db.query("SELECT value FROM settings WHERE key LIKE 'home:%'").all() as { value: string }[]).map((r) => r.value));
  },
};

/** A label lookup never holds up a message: past the cap the chat id stands in. */
export const LABEL_TIMEOUT_MS = 3000;

/** The first of the two to answer. The timer is cleared afterwards, so a fast answer does not keep a process open for `ms`. */
export async function withinMs<T>(p: Promise<T>, ms: number, fallback: T): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const slow = new Promise<T>((resolve) => {
    timer = setTimeout(() => resolve(fallback), ms);
  });
  try {
    return await Promise.race([p, slow]);
  } finally {
    clearTimeout(timer);
  }
}

/** What the chats API says a chat is called; null when it did not answer, so that a refusal or a limit is never remembered as a name. */
export function chatLabelFrom(
  body: { code?: number; msg?: string; data?: { chat_mode?: string; name?: string } } | null | undefined,
  chatId: string,
): string | null {
  if (!body?.data || (body.code !== undefined && body.code !== 0)) return null;
  return body.data.chat_mode === "p2p" ? "私聊" : body.data.name || chatId;
}

/** A lookup with a ten-minute memory. A lookup that fails is not remembered: the next call asks again. */
export function createChatLabels(
  lookup: (chatId: string) => Promise<string | null>,
  ttlMs = 10 * 60_000,
  now: () => number = () => Date.now(),
): (chatId: string) => Promise<string> {
  const cache = new Map<string, { label: string; at: number }>();
  return async (chatId) => {
    const hit = cache.get(chatId);
    if (hit && now() - hit.at < ttlMs) return hit.label;
    const label = await lookup(chatId);
    if (label === null) return chatId;
    cache.set(chatId, { label, at: now() });
    return label;
  };
}

export const describeChannels = (channels: Channel[]): string => channels.map((c) => `${c.label}${c.home ? "（主渠道）" : ""}（${c.chatId}）`).join("、");

/**
 * Where a message goes: `--to` is a chat id (exactly as `rex-lark status` prints it) or "home". Labels are for
 * people reading, never for addressing: names collide and change, ids do not. Without `--to`, a tab with one
 * channel goes there and a tab with several goes home; several channels and no home is refused, not guessed.
 */
export function pickChannel(channels: Channel[], to: string | undefined, homeChatId: string | null): { channel: Channel } | { error: string } {
  const home = channels.find((c) => c.chatId === homeChatId);
  if (!to) {
    if (channels.length === 1) return { channel: channels[0]! };
    if (home) return { channel: home };
    return { error: `这个终端绑了 ${channels.length} 个渠道，还没设主渠道：在主渠道里发 home，或用 --to <chat_id> 指定（${describeChannels(channels)}）` };
  }
  const want = to.trim();
  if (want === "home") return home ? { channel: home } : { error: `还没设主渠道：在主渠道里发 home（这个终端绑了：${describeChannels(channels)}）` };
  const byId = channels.find((c) => c.chatId === want);
  if (byId) return { channel: byId };
  return { error: `「${want}」不是这个终端的渠道 chat_id：这个终端绑了 ${describeChannels(channels)}（--to 填 chat_id 或 home）` };
}
