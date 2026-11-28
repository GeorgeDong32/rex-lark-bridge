import type { CardSpec } from "./cards.ts";
import type { FetchedResource, ResourceRef } from "./lark-resources.ts";

export interface InboundMessage {
  /** `lark:{chatId}:{rootIdOrMessageId}`: replying here nests under the message that triggered us. */
  threadId: string;
  chatId: string;
  messageId: string;
  text: string;
  authorIsMe: boolean;
  authorName?: string;
  /** Images and files the message carries (not downloadable on every transport). */
  resources?: ResourceRef[];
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
  /** Acknowledgement on the message that was injected; taken off again once the agent has answered. */
  react(threadId: string, messageId: string, emoji: string): Promise<void>;
  removeReact(threadId: string, messageId: string, emoji: string): Promise<void>;
  /** Every message in a group the bot is in (the channel is configured not to require @mentions). */
  onMessage(handler: InboundHandler): void;
  /** Download a message's resources to local files; absent when the transport cannot (dry-run). */
  fetchResources?(messageId: string, resources: ResourceRef[]): Promise<FetchedResource[]>;
  /** `rex-lark reply --file`: upload a local file and post it as an image / file message. */
  postFile?(chatId: string, path: string): Promise<{ kind: "image" | "file"; name: string }>;
  /** Bot name as Feishu shows it; absent on transports that cannot look it up. */
  botName?(): Promise<string | undefined>;
}
