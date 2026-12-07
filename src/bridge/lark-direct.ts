import { Domain, EventDispatcher, LoggerLevel, WSClient } from "@larksuiteoapi/node-sdk";
import { chatLabelFrom, createChatLabels } from "./channels.ts";
import { toInboundMessage, cardMessage, postMessageContent } from "./lark-events.ts";
import { toLarkEmojiType } from "./lark-emoji.ts";
import { createResourceFetcher } from "./lark-resources.ts";
import { createLarkRest } from "./lark-rest.ts";
import { createUploader } from "./lark-upload.ts";
import type { InboundHandler, Transport, TransportHealth } from "./transport.ts";

export interface LarkTransportOptions {
  appId: string;
  appSecret: string;
  domain: "feishu" | "lark";
  userName: string;
  inboxDir: string;
  inboxMaxBytes?: number;
  log: (msg: string) => void;
}

/**
 * What the official client takes for `domain`: its own enum for the two brands, which is not the same as the brand's
 * name (a bare "feishu" would be used as a URL and every request would fail), or a base URL as the tests pass.
 */
export function sdkDomain(domain: string): Domain | string {
  return domain === "lark" ? Domain.Lark : domain === "feishu" ? Domain.Feishu : domain;
}

/** Events Feishu redelivers are recognised by message id; the newest are kept so a long-lived bridge stays bounded. */
const SEEN_MAX = 5000;

/**
 * Feishu on the official long connection for inbound events and on this bridge's own REST adapter for everything
 * outbound. A chat (group or direct message) is bound 1:1 to one terminal, so every message in it must arrive,
 * which a long connection gives without any mention setting.
 */
export function createLarkDirectTransport(opts: LarkTransportOptions): Transport {
  const rest = createLarkRest(opts);
  const uploader = createUploader({ rest });
  const resources = createResourceFetcher({ rest, dir: opts.inboxDir, onError: (m) => opts.log(`附件下载失败: ${m}`) });
  let onMessage: InboundHandler = async () => {};
  const seen = new Set<string>();
  type BotInfo = { open_id?: string; app_name?: string };
  let bot: BotInfo | undefined;
  let ws: WSClient | undefined;
  const health: TransportHealth = { connected: false, reconnects: 0 };

  /** The data of an answer Feishu accepted; anything else is an error with Feishu's code and words. */
  const accepted = async <T>(res: Response, what: string): Promise<T> => {
    const body = (await res.json().catch(() => ({}))) as { code?: number; msg?: string; data?: T };
    if (!res.ok || body.code !== 0) throw new Error(`${what}：${body.code ?? res.status} ${body.msg ?? ""}`.trim());
    return (body.data ?? {}) as T;
  };
  const messagePath = (messageId: string) => `/open-apis/im/v1/messages/${encodeURIComponent(messageId)}`;

  const dispatcher = new EventDispatcher({ loggerLevel: LoggerLevel.error }).register({
    "im.message.receive_v1": async (event: unknown) => {
      health.lastActivityAt = Date.now();
      const msg = await toInboundMessage(event, { botOpenId: bot?.open_id, fetchSubMessages });
      if (!msg || seen.has(msg.messageId)) return;
      seen.add(msg.messageId);
      if (seen.size > SEEN_MAX) seen.delete(seen.values().next().value!);
      await onMessage(msg);
    },
  });

  const botInfo = async (): Promise<BotInfo> => {
    if (bot) return bot;
    const res = await rest.get("/open-apis/bot/v3/info");
    const body = (await res.json().catch(() => ({}))) as { code?: number; msg?: string; bot?: BotInfo };
    if (!res.ok || body.code !== 0) throw new Error(`取机器人身份：${body.code ?? res.status} ${body.msg ?? ""}`.trim());
    return (bot = body.bot ?? {});
  };

  /** The messages a merged forward carries, as `im.v1.message.get` lists them. */
  const fetchSubMessages = async (messageId: string): Promise<unknown[]> => {
    const data = await accepted<{ items?: unknown[] }>(await rest.get(messagePath(messageId)), "读取合并转发消息");
    return data.items ?? [];
  };

  const send = async (chatId: string, replyTo: string | undefined, msg_type: string, content: string): Promise<void> => {
    if (!chatId) throw new Error("Invalid Lark thread ID: lark::. Expected format: lark:{chatId}:{rootId}");
    const res = replyTo
      ? await rest.postJson(`${messagePath(replyTo)}/reply`, { content, msg_type })
      : await rest.postJson("/open-apis/im/v1/messages?receive_id_type=chat_id", { receive_id: chatId, msg_type, content });
    await accepted(res, "发消息");
  };

  return {
    async start() {
      await botInfo(); // own messages are recognised by this id
      await new Promise<void>((resolve, reject) => {
        let ready = false;
        const client = new WSClient({
          appId: opts.appId,
          appSecret: opts.appSecret,
          domain: sdkDomain(opts.domain),
          loggerLevel: LoggerLevel.error,
          onReady: () => {
            ready = true;
            health.connected = true;
            health.lastActivityAt = Date.now();
            opts.log(`飞书长连接已建立（${opts.domain}）`);
            resolve();
          },
          onError: (err) => {
            if (!ready) return reject(err instanceof Error ? err : new Error(String(err)));
            health.connected = false;
            health.lastError = err instanceof Error ? err.message : String(err);
            opts.log(`飞书长连接出错且未能重连，重启 bridge 前收不到消息：${health.lastError}`);
          },
          onReconnecting: () => {
            health.connected = false;
            opts.log("飞书长连接断开，重连中");
          },
          onReconnected: () => {
            health.connected = true;
            health.reconnects++;
            health.lastActivityAt = Date.now();
            opts.log("飞书长连接已恢复");
          },
        });
        ws = client;
        client.start({ eventDispatcher: dispatcher }).catch((err: unknown) => reject(err instanceof Error ? err : new Error(String(err))));
      });
    },
    async stop() {
      ws?.close({ force: true });
      health.connected = false;
    },
    health: () => ({ ...health }),
    async postCard(chatId, spec, replyTo) {
      const { msg_type, content } = cardMessage(spec);
      await send(chatId, replyTo, msg_type, content);
    },
    async postText(chatId, text, replyTo) {
      await send(chatId, replyTo, "post", postMessageContent(text));
    },
    async react(_chatId, messageId, emoji) {
      await accepted(await rest.postJson(`${messagePath(messageId)}/reactions`, { reaction_type: { emoji_type: toLarkEmojiType(emoji) } }), "添加表情回执");
    },
    async removeReact(_chatId, messageId, emoji) {
      const emojiType = toLarkEmojiType(emoji);
      const list = await accepted<{ items?: { reaction_id?: string; operator?: { operator_type?: string } }[] }>(
        await rest.get(`${messagePath(messageId)}/reactions?reaction_type=${encodeURIComponent(emojiType)}&page_size=50`),
        "列出表情回执",
      );
      const mine = (list.items ?? []).find((it) => it.operator?.operator_type === "app");
      if (!mine?.reaction_id) throw new Error(`No reaction of type "${emojiType}" added by this bot on message ${messageId}`);
      await accepted(await rest.delete(`${messagePath(messageId)}/reactions/${encodeURIComponent(mine.reaction_id)}`), "移除表情回执");
    },
    onMessage(handler) {
      onMessage = handler;
    },
    fetchResources: (messageId, refs) => resources.fetch(messageId, refs),
    postFile: (chatId, path, meta) =>
      uploader.send(chatId, path, meta).catch((err) => {
        throw new Error(err instanceof Error ? err.message : String(err));
      }),
    botName: async () => (await botInfo()).app_name || undefined,
    botOpenId: async () => (await botInfo()).open_id || undefined,
    chatLabel: createChatLabels(async (chatId) => {
      const body = (await (await rest.get(`/open-apis/im/v1/chats/${chatId}`)).json()) as { code?: number; data?: { chat_mode?: string; name?: string } };
      return chatLabelFrom(body, chatId);
    }),
  };
}
