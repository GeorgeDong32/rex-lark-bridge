import { Chat, type Message, type Thread } from "chat";
import { createMemoryState } from "@chat-adapter/state-memory";
import { createLarkAdapter } from "@larksuite/vercel-chat-adapter";
import { renderCard } from "./cards.tsx";
import { parseThreadId, threadId } from "./commands.ts";
import type { InboundHandler, InboundMessage, Transport } from "./transport.ts";

export interface LarkTransportOptions {
  appId: string;
  appSecret: string;
  domain: "feishu" | "lark";
  userName: string;
  log: (msg: string) => void;
}

export const OK_EMOJI = "OK"; // Lark emoji_type for ✅

/**
 * Feishu via the Chat SDK adapter only. The channel layer drops group messages that do not
 * @mention the bot (requireMention defaults to true), so inbound replies carry a mention.
 */
export function createLarkTransport(opts: LarkTransportOptions): Transport {
  const adapter = createLarkAdapter({ appId: opts.appId, appSecret: opts.appSecret, domain: opts.domain });
  const chat = new Chat({
    userName: opts.userName,
    adapters: { lark: adapter },
    state: createMemoryState(),
    // Default "drop" would discard a reply that arrives while the previous one is being injected.
    concurrency: "concurrent",
  });

  let mention: InboundHandler = async () => {};
  let subscribed: InboundHandler = async () => {};

  const toInbound = (thread: Thread, message: Message): InboundMessage | null => {
    const parsed = parseThreadId(thread.id);
    if (!parsed) return null;
    return {
      threadId: thread.id,
      chatId: parsed.chatId,
      rootId: parsed.rootId,
      messageId: message.id,
      text: message.text,
      isMention: message.isMention === true,
      authorIsMe: message.author?.isMe === true,
      authorName: message.author?.userName || message.author?.fullName || undefined,
    };
  };

  chat.onNewMention((thread, message) => {
    const msg = toInbound(thread, message);
    return msg ? mention(msg) : undefined;
  });
  chat.onSubscribedMessage((thread, message) => {
    const msg = toInbound(thread, message);
    return msg ? subscribed(msg) : undefined;
  });

  return {
    start: async () => {
      await chat.initialize();
    },
    stop: async () => {
      await chat.shutdown();
    },
    async postRoot(chatId, spec) {
      // Empty root id: the adapter posts a top-level message, which then becomes the thread root.
      const sent = await chat.thread(threadId(chatId, "")).post(renderCard(spec));
      const tid = threadId(chatId, sent.id);
      await chat.thread(tid).subscribe();
      return { rootMessageId: sent.id, threadId: tid };
    },
    async postCard(tid, spec) {
      await chat.thread(tid).post(renderCard(spec));
    },
    async postText(tid, text) {
      await chat.thread(tid).post(text);
    },
    async react(tid, messageId, emoji) {
      await adapter.addReaction(tid, messageId, emoji);
    },
    async resubscribe(tid) {
      await chat.thread(tid).subscribe();
    },
    onMention(handler) {
      mention = handler;
    },
    onSubscribedMessage(handler) {
      subscribed = handler;
    },
  };
}
