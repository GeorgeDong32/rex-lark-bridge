import type { CardSpec } from "./cards.ts";
import type { UploadMeta } from "./lark-upload.ts";
import type { FetchedResource, ResourceRef } from "./lark-resources.ts";

/** A message that arrived from the chat platform. Platform-neutral: no thread-id grammar, no placeholder syntax. */
export interface InboundMessage {
  chatId: string;
  messageId: string;
  /** The message this one sits under (its own id for a top-level message); answers nest under the same one. */
  replyTo?: string;
  text: string;
  authorIsMe: boolean;
  authorName?: string;
  /** Images and files the message carries (not downloadable on every transport). */
  resources?: ResourceRef[];
  /** Who the message @-names, by open id; a message naming another of our bots is theirs, not ours. */
  mentions?: { openId?: string; name?: string }[];
}

export type InboundHandler = (msg: InboundMessage) => Promise<void>;

/** What the bridge needs from a chat platform; implemented by the Lark transport and the dry-run console. */
/** What a transport knows of its own connection: for the watchdog and `rex-lark status`. */
export interface TransportHealth {
  connected: boolean;
  /** When Feishu last spoke on the connection: an event arrived, or the connection came up. */
  lastActivityAt?: number;
  /** Connections made again after the first one. */
  reconnects: number;
  lastError?: string;
}

export interface Transport {
  start(): Promise<void>;
  stop(): Promise<void>;
  /** Card in the group: top-level, or nested under `replyTo` (a message id) when answering a specific message. */
  postCard(chatId: string, spec: CardSpec, replyTo?: string): Promise<void>;
  /** Short reply in the group, nested under `replyTo` when given (command confirmations, failures). */
  postText(chatId: string, text: string, replyTo?: string): Promise<void>;
  /** Acknowledgement on a message; taken off again once the agent has answered. */
  react(chatId: string, messageId: string, emoji: string): Promise<void>;
  removeReact(chatId: string, messageId: string, emoji: string): Promise<void>;
  /** Every message in a group the bot is in (the channel is configured not to require @mentions). */
  onMessage(handler: InboundHandler): void;
  /** Download a message's resources to local files; absent when the transport cannot (dry-run). */
  fetchResources?(messageId: string, resources: ResourceRef[]): Promise<FetchedResource[]>;
  /** `rex-lark reply --file`: upload a local file and post it as an image / file message. */
  health?(): TransportHealth;
  postFile?(chatId: string, path: string, meta?: UploadMeta): Promise<{ kind: "image" | "file"; name: string }>;
  /** Bot name as Feishu shows it; absent on transports that cannot look it up. */
  botName?(): Promise<string | undefined>;
  /** What to call a chat in agent-facing text: the group's name, or 私聊 for a direct message. */
  chatLabel?(chatId: string): Promise<string>;
  /** This bot's open id, as the platform reports it; absent when the transport has no identity to look up. */
  botOpenId?(): Promise<string | undefined>;
}
