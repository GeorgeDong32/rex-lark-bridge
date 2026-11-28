import { Chat, type Message, type Thread } from "chat";
import { createMemoryState } from "@chat-adapter/state-memory";
import { createLarkChannel } from "@larksuite/channel";
import { createLarkAdapter } from "@larksuite/vercel-chat-adapter";
import { renderCard } from "./cards.tsx";
import { parseThreadId, threadId } from "./commands.ts";
import { createResourceFetcher, type ResourceRef } from "./lark-resources.ts";
import { createUploader } from "./lark-upload.ts";
import type { InboundHandler, InboundMessage, Transport } from "./transport.ts";

export interface LarkTransportOptions {
  appId: string;
  appSecret: string;
  domain: "feishu" | "lark";
  userName: string;
  inboxDir: string;
  inboxMaxBytes?: number;
  log: (msg: string) => void;
}

export const OK_EMOJI = "OK"; // Lark emoji_type for ✅

/**
 * Feishu via the Chat SDK adapter. A chat (group or direct message) is bound 1:1 to one terminal, so
 * every message in it must arrive, not only @mentions: the channel layer defaults to requireMention
 * and disables DMs, which the adapter's public config cannot change, so its `channelFactory` hook is
 * used (versions are pinned).
 */
export function createLarkTransport(opts: LarkTransportOptions): Transport {
  const adapter = createLarkAdapter({
    appId: opts.appId,
    appSecret: opts.appSecret,
    domain: opts.domain,
    channelFactory: (channelOpts) =>
      createLarkChannel({ ...channelOpts, policy: { ...channelOpts.policy, requireMention: false, dmMode: "open" } }),
  });
  const chat = new Chat({
    userName: opts.userName,
    adapters: { lark: adapter },
    state: createMemoryState(),
    // Default "drop" would discard a reply that arrives while the previous one is being injected.
    concurrency: "concurrent",
  });

  let onMessage: InboundHandler = async () => {};
  const uploader = createUploader({ appId: opts.appId, appSecret: opts.appSecret, domain: opts.domain });
  const resources = createResourceFetcher({
    appId: opts.appId,
    appSecret: opts.appSecret,
    domain: opts.domain,
    dir: opts.inboxDir,
    maxBytes: opts.inboxMaxBytes,
    onError: (m) => opts.log(`附件下载失败: ${m}`),
    onLog: (m) => opts.log(m),
  });
  const resourceRefs = (message: Message): ResourceRef[] | undefined => {
    const nm = message.raw as { resources?: { type: string; fileKey: string; fileName?: string }[] } | undefined;
    const refs = (nm?.resources ?? []).filter((r): r is ResourceRef => (r.type === "image" || r.type === "file") && !!r.fileKey);
    return refs.length ? refs : undefined;
  };

  /** The adapter only resolves names when the channel is given a resolver, which it is not: an unresolved sender arrives as its open_id. */
  const authorNameOf = (message: Message): string | undefined => {
    const raw = message.author?.fullName || message.author?.userName;
    return raw && !/^(ou_|on_|oc_)/.test(raw) ? raw : undefined;
  };

  const toInbound = (thread: Thread, message: Message): InboundMessage | null => {
    const parsed = parseThreadId(thread.id);
    if (!parsed) return null;
    return {
      threadId: thread.id,
      chatId: parsed.chatId,
      messageId: message.id,
      text: message.text,
      authorIsMe: message.author?.isMe === true,
      authorName: authorNameOf(message),
      resources: resourceRefs(message),
    };
  };

  // Mentions go to onNewMention; everything else in an unsubscribed thread falls through to an
  // unfiltered onNewMessage pattern. Both feed the same handler.
  const dispatch = (thread: Thread, message: Message) => {
    const msg = toInbound(thread, message);
    return msg ? onMessage(msg) : undefined;
  };
  chat.onNewMention(dispatch);
  chat.onNewMessage(dispatch);

  return {
    start: async () => {
      await chat.initialize();
    },
    stop: async () => {
      resources.stop();
      await chat.shutdown();
    },
    async postCard(chatId, spec, replyTo) {
      // Empty root id: a top-level message. A message id: the adapter sets replyTo, nesting under it.
      await chat.thread(threadId(chatId, replyTo ?? "")).post(renderCard(spec));
    },
    async postText(tid, text) {
      await chat.thread(tid).post(text);
    },
    async react(tid, messageId, emoji) {
      await adapter.addReaction(tid, messageId, emoji);
    },
    async removeReact(tid, messageId, emoji) {
      await adapter.removeReaction(tid, messageId, emoji);
    },
    onMessage(handler) {
      onMessage = handler;
    },
    fetchResources: (messageId, refs) => resources.fetch(messageId, refs),
    postFile: (chatId, path) => uploader.send(chatId, path).catch((err) => {
      throw new Error(err instanceof Error ? err.message : String(err));
    }),
    botName: () => resources.botName(),
  };
}
