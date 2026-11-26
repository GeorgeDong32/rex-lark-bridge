import type { CardSpec } from "./cards.ts";

export interface InboundMessage {
  threadId: string;
  chatId: string;
  rootId: string;
  messageId: string;
  text: string;
  isMention: boolean;
  authorIsMe: boolean;
  authorName?: string;
}

export type InboundHandler = (msg: InboundMessage) => Promise<void>;

/** What the bridge needs from a chat platform; implemented by the Lark transport and the dry-run console. */
export interface Transport {
  start(): Promise<void>;
  stop(): Promise<void>;
  /** New top-level post that becomes a thread root; also subscribes the new thread. */
  postRoot(chatId: string, spec: CardSpec): Promise<{ rootMessageId: string; threadId: string }>;
  postCard(threadId: string, spec: CardSpec): Promise<void>;
  postText(threadId: string, text: string): Promise<void>;
  react(threadId: string, messageId: string, emoji: string): Promise<void>;
  resubscribe(threadId: string): Promise<void>;
  /** Mentions in threads the bot has not subscribed to (top-level @bot commands). */
  onMention(handler: InboundHandler): void;
  /** Every message in subscribed threads (our per-block threads). */
  onSubscribedMessage(handler: InboundHandler): void;
}
