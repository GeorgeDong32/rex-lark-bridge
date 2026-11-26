import type { CardSpec } from "./cards.ts";

export interface InboundMessage {
  /** `lark:{chatId}:{rootIdOrMessageId}`: replying here nests under the message that triggered us. */
  threadId: string;
  chatId: string;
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
  /** Card in the group: top-level, or nested under `replyTo` (a message id) when answering a specific message. */
  postCard(chatId: string, spec: CardSpec, replyTo?: string): Promise<void>;
  /** Short reply nested under the message that triggered it (command confirmations, failures). */
  postText(threadId: string, text: string): Promise<void>;
  react(threadId: string, messageId: string, emoji: string): Promise<void>;
  /** Every @bot message in the group arrives here (threads are never subscribed, so this is the only inbound path). */
  onMention(handler: InboundHandler): void;
}
