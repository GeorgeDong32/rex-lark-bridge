import { threadId } from "./commands.ts";
import { specToText, type CardSpec } from "./cards.ts";
import type { InboundHandler, Transport } from "./transport.ts";

/** `--dry-run`: exercises the whole outbound pipeline and prints what would be sent. */
export function createConsoleTransport(print: (s: string) => void = console.log): Transport {
  let seq = 0;
  const card = (head: string, spec: CardSpec) => print(`\n[dry-run] ${head}\n${specToText(spec)}\n`);
  return {
    start: async () => print("[dry-run] bridge 启动（不连飞书）"),
    stop: async () => print("[dry-run] bridge 停止"),
    async postRoot(chatId, spec) {
      const id = `root-${++seq}`;
      card(`ROOT → chat ${chatId}`, spec);
      return { rootMessageId: id, threadId: threadId(chatId, id) };
    },
    async postCard(threadId, spec) {
      card(`CARD → thread ${threadId}`, spec);
    },
    async postText(threadId, text) {
      print(`[dry-run] TEXT → thread ${threadId}: ${text}`);
    },
    async react(threadId, messageId, emoji) {
      print(`[dry-run] REACT ${emoji} on ${messageId} (${threadId})`);
    },
    async resubscribe(threadId) {
      print(`[dry-run] SUBSCRIBE ${threadId}`);
    },
    onMention(_handler: InboundHandler) {},
    onSubscribedMessage(_handler: InboundHandler) {},
  };
}
