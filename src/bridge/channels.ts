import type { Database } from "bun:sqlite";
import { Settings } from "../db.ts";

/** One chat a tab is bound to, as the agent sees it. */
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
  /** Chat ids that are some tab's home. */
  all(db: Database): Set<string> {
    return new Set((db.query("SELECT value FROM settings WHERE key LIKE 'home:%'").all() as { value: string }[]).map((r) => r.value));
  },
};

/** A label lookup never holds up a message: past the cap the chat id stands in. */
export const LABEL_TIMEOUT_MS = 3000;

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
