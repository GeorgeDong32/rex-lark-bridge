import { Chat, type Message, type Thread } from "chat";
import { createMemoryState } from "@chat-adapter/state-memory";
import { createLarkChannel } from "@larksuite/channel";
import { createLarkAdapter } from "@larksuite/vercel-chat-adapter";
import { renderCard } from "./cards.tsx";
import { createResourceFetcher, type ResourceRef } from "./lark-resources.ts";
import { createUploader } from "./lark-upload.ts";
import { createLarkRest } from "./lark-rest.ts";
import type { InboundHandler, InboundMessage, Transport } from "./transport.ts";

/** The SDK's thread grammar: `lark:{chatId}:{rootIdOrMessageId}`, an empty root meaning a top-level post. */
function threadId(chatId: string, rootId: string): string {
  return `lark:${chatId}:${rootId}`;
}

function parseThreadId(id: string): { chatId: string; rootId: string } | null {
  const parts = id.split(":");
  if (parts.length !== 3 || parts[0] !== "lark" || !parts[1]) return null;
  return { chatId: parts[1]!, rootId: parts[2]! };
}

/** Strip the channel's placeholders for resources (`![image](key)`, `<file key=… name=…/>`) from the text. */
export function stripResourcePlaceholders(text: string): string {
  return text
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/<(?:file|audio|video|img|media)[^>]*\/>/g, "")
    .replace(/\s{2,}/g, " ")
    .trim();
}

export interface LarkTransportOptions {
  /** The bot identity this connection serves; only used to tell the instances apart in logs. */
  profile: string;
  appId: string;
  appSecret: string;
  domain: "feishu" | "lark";
  userName: string;
  inboxDir: string;
  inboxMaxBytes?: number;
  log: (msg: string) => void;
}

/**
 * Feishu via the Chat SDK adapter. A chat (group or direct message) is bound 1:1 to one terminal, so
 * every message in it must arrive, not only @mentions: the channel layer defaults to requireMention,
 * which the adapter's public config cannot change, so its `channelFactory` hook is used (versions
 * are pinned).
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
  const rest = createLarkRest(opts);
  const chatLabels = new Map<string, { label: string; at: number }>();
  const uploader = createUploader({ rest });
  const resources = createResourceFetcher({
    rest,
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
      chatId: parsed.chatId,
      messageId: message.id,
      replyTo: parsed.rootId,
      text: stripResourcePlaceholders(message.text),
      authorIsMe: message.author?.isMe === true,
      authorName: authorNameOf(message),
      resources: resourceRefs(message),
      mentions: ((message.raw as { mentions?: { openId?: string; name?: string }[] } | undefined)?.mentions ?? []).map((m) => ({ openId: m.openId, name: m.name })),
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
    async postText(chatId, text, replyTo) {
      await chat.thread(threadId(chatId, replyTo ?? "")).post(text);
    },
    // The adapter keys reactions by message id alone; the chat id is part of this interface for the transports that need it.
    async react(_chatId, messageId, emoji) {
      await adapter.addReaction("", messageId, emoji);
    },
    async removeReact(_chatId, messageId, emoji) {
      await adapter.removeReaction("", messageId, emoji);
    },
    onMessage(handler) {
      onMessage = handler;
    },
    fetchResources: (messageId, refs) => resources.fetch(messageId, refs),
    postFile: (chatId, path) => uploader.send(chatId, path).catch((err) => {
      throw new Error(err instanceof Error ? err.message : String(err));
    }),
    botName: () => rest.botName(),
    async botOpenId() {
      const body = (await (await rest.get("/open-apis/bot/v3/info")).json()) as { bot?: { open_id?: string } };
      return body.bot?.open_id || undefined;
    },
    async chatLabel(chatId) {
      const hit = chatLabels.get(chatId);
      if (hit && Date.now() - hit.at < 10 * 60_000) return hit.label;
      const body = (await (await rest.get(`/open-apis/im/v1/chats/${chatId}`)).json()) as { data?: { chat_mode?: string; name?: string } };
      const label = body.data?.name && body.data.chat_mode !== "p2p" ? body.data.name : "私聊";
      chatLabels.set(chatId, { label, at: Date.now() });
      return label;
    },
  };
}
