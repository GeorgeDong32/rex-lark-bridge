import { specToText, type CardSpec } from "./cards.ts";
import type { InboundHandler, Transport } from "./transport.ts";

/** `--dry-run`: exercises the whole outbound pipeline and prints what would be sent, one per profile. */
export function createConsoleTransport(profile: string, print: (s: string) => void = console.log): Transport {
  const tag = `[dry-run ${profile}]`;
  const card = (head: string, spec: CardSpec) => print(`\n${tag} ${head}\n${specToText(spec)}\n`);
  return {
    start: async () => print(`${tag} bridge 启动（不连飞书）`),
    stop: async () => print("[dry-run] bridge 停止"),
    chatLabel: async (chatId) => chatId,
    async postCard(chatId, spec, replyTo) {
      card(`CARD → chat ${chatId}${replyTo ? ` (reply to ${replyTo})` : ""}`, spec);
    },
    async postText(chatId, text, replyTo) {
      print(`${tag} TEXT → chat ${chatId}${replyTo ? ` (reply to ${replyTo})` : ""}: ${text}`);
    },
    async react(chatId, messageId, emoji) {
      print(`${tag} REACT ${emoji} on ${messageId} (${chatId})`);
    },
    async removeReact(chatId, messageId, emoji) {
      print(`${tag} UNREACT ${emoji} on ${messageId} (${chatId})`);
    },
    onMessage(_handler: InboundHandler) {},
  };
}
