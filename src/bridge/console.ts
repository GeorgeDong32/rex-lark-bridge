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
    async postText(chatId, text, replyTo) {
      print(`[dry-run] TEXT → chat ${chatId}${replyTo ? ` (reply to ${replyTo})` : ""}: ${text}`);
    },
    async react(chatId, messageId, emoji) {
      print(`[dry-run] REACT ${emoji} on ${messageId} (${chatId})`);
    },
    async removeReact(chatId, messageId, emoji) {
      print(`[dry-run] UNREACT ${emoji} on ${messageId} (${chatId})`);
    },
    onMessage(_handler: InboundHandler) {},
  };
}
