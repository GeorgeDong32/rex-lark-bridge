import { specToText, type CardSpec } from "./cards.ts";
import type { InboundHandler, Transport } from "./transport.ts";

/** `--dry-run`: exercises the whole outbound pipeline and prints what would be sent. */
export function createConsoleTransport(print: (s: string) => void = console.log): Transport {
  const card = (head: string, spec: CardSpec) => print(`\n[dry-run] ${head}\n${specToText(spec)}\n`);
  return {
    start: async () => print("[dry-run] bridge 启动（不连飞书）"),
    stop: async () => print("[dry-run] bridge 停止"),
    async postCard(chatId, spec, replyTo) {
      card(`CARD → chat ${chatId}${replyTo ? ` (reply to ${replyTo})` : ""}`, spec);
    },
    async postText(threadId, text) {
      print(`[dry-run] TEXT → thread ${threadId}: ${text}`);
    },
    async react(threadId, messageId, emoji) {
      print(`[dry-run] REACT ${emoji} on ${messageId} (${threadId})`);
    },
    async removeReact(threadId, messageId, emoji) {
      print(`[dry-run] UNREACT ${emoji} on ${messageId} (${threadId})`);
    },
    onMessage(_handler: InboundHandler) {},
  };
}
