import { basename } from "node:path";
import type { InboundHandler, InboundMessage, Transport } from "../src/bridge/transport.ts";
import type { RexCli } from "../src/bridge/rex-cli.ts";
import type { CardSpec } from "../src/bridge/cards.ts";
import type { TransportHealth } from "../src/bridge/transport.ts";
import type { Database } from "bun:sqlite";
import type { BindInput } from "../src/db.ts";
import type { FetchedResource, ResourceRef } from "../src/bridge/lark-resources.ts";

/** Puts a binding in place without the rules `Bindings.bind` enforces: a fixture, for arranging a state the rules would refuse. */
export function seed(db: Database, b: BindInput): void {
  const stream = b.mode === "stream";
  db.query(
    `INSERT INTO bindings (profile, chat_id, mode, block_id, session_id, path, label, bound_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
     ON CONFLICT(profile, chat_id) DO UPDATE SET mode = excluded.mode, block_id = excluded.block_id, session_id = excluded.session_id,
       path = excluded.path, label = excluded.label, bound_at = excluded.bound_at`,
  ).run(
    b.profile,
    b.chat_id,
    stream ? "stream" : "inject",
    stream ? null : b.block_id,
    stream ? null : b.session_id,
    stream ? "" : b.path,
    b.label,
    Date.now(),
  );
}

/** The fixtures every bridge-level test shares: a tab, a chat, a second tab, a workspace. */
export const CWD = "/tmp/rlb-bridge-test/repo";
export const SESSION = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
export const BLOCK = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2";
export const BLOCK2 = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2e";
export const CHAT = "oc_test";

export function fakeCli(overrides: Record<string, unknown> = {}): RexCli {
  return {
    bin: "rex",
    blockProcess: async () => ({ foreground: { pid: 4242, name: "node", argv0: "pi", cwd: CWD }, child: null, ancestors: [] }),
    inspectBlock: async () => ({ session_id: SESSION, block: { block_id: BLOCK, label: "shell", flavor: "com.superlogical.terminal", window_id: "w" } }),
    listSessions: async () => ({ sessions: [{ session_id: SESSION, label: "pi-cc-core" }] }),
    listBlocks: async () => ({ blocks: [] }),
    capture: async () => "screen line\n╭────╮\n> approve?",
    programStatus: async () => ({
      records: [{ state: "blocked", kind: "permission", updated_at: "2026-11-25T10:00:00.000000+08:00", owner: { pid: 4242, name: "node" } }],
    }),
    send: async () => undefined,
    sendKey: async () => undefined,
    ...overrides,
  } as unknown as RexCli;
}

export interface Harness {
  posted: {
    cards: { chatId: string; spec: CardSpec; replyTo?: string }[];
    texts: string[];
    reactions: string[];
    unreacts: string[];
    files: { chatId: string; path: string }[];
  };
  sent: string[];
  keys: string[];
  fetched: { messageId: string; keys: string[] }[];
  injected: string[];
  logs: string[];
  chatLabels: Record<string, string>;
  labelLookups: string[];
  /** Replaces the recording fetch: the files a message's resources turn into, in the caller's order. */
  fetchResources?: (messageId: string, refs: ResourceRef[]) => Promise<FetchedResource[]>;
  botIds: Record<string, string>;
  /** Given per profile, the recording transport reports this connection to the watchdog and to `status`. */
  health?: Record<string, TransportHealth>;
  byProfile: Record<string, Harness["posted"]>;
  emit: (msg: InboundMessage) => Promise<void>;
  emitAs: (profile: string, msg: InboundMessage) => Promise<void>;
}

export function recordingTransport(h: Harness, profile: string): Transport {
  const posted = (h.byProfile[profile] ??= { cards: [], texts: [], reactions: [], unreacts: [], files: [] });
  let mention: InboundHandler = async () => undefined;
  const prev = h.emitAs;
  h.emitAs = (p, msg) => (p === profile ? mention(msg) : prev(p, msg));
  return {
    start: async () => undefined,
    stop: async () => undefined,
    chatLabel: async (chatId) => {
      h.labelLookups.push(chatId);
      return h.chatLabels[chatId] ?? chatId;
    },
    botOpenId: async () => h.botIds[profile],
    ...(h.health?.[profile] ? { health: () => h.health![profile]! } : {}),
    postCard: async (chatId, spec, replyTo) => void posted.cards.push({ chatId, spec, replyTo }),
    postText: async (chatId, text, replyTo) => void posted.texts.push(`${chatId}${replyTo ? ` ↩${replyTo}` : ""} ${text}`),
    react: async (chatId, messageId, emoji) => void posted.reactions.push(`${chatId} ${messageId} ${emoji}`),
    removeReact: async (chatId, messageId, emoji) => void posted.unreacts.push(`${chatId} ${messageId} ${emoji}`),
    postFile: async (chatId, path) => {
      posted.files.push({ chatId, path });
      return { kind: path.endsWith(".png") ? "image" : "file", name: basename(path) };
    },
    onMessage: (fn) => void (mention = fn),
    fetchResources: async (messageId, refs) => {
      h.fetched.push({ messageId, keys: refs.map((r) => r.fileKey) });
      if (h.fetchResources) return h.fetchResources(messageId, refs);
      return refs.map((r, i) => ({ path: `/tmp/inbox/${messageId}-${i + 1}.png`, kind: r.type, fileKey: r.fileKey, fileName: r.fileName }));
    },
  };
}

export const CLOCK0 = 1_800_000_000_000;

/** Timers the test fires by hand, on a clock it sets; `queue` is what is still armed. */
export function handTimers(clock: { now: number }) {
  const queue: { id: number; fn: () => void; at: number }[] = [];
  let next = 1;
  const timers = {
    set: (fn: () => void, ms: number) => {
      const id = next++;
      queue.push({ id, fn, at: clock.now + ms });
      return id;
    },
    clear: (handle: unknown) =>
      void queue.splice(
        queue.findIndex((t) => t.id === handle),
        1,
      ),
  };
  /** Fire the timer at index `i`, optionally `lateBy` milliseconds: as when the machine slept through it. */
  const fire = async (i = 0, lateBy = 0) => {
    const timer = queue.splice(i, 1)[0]!;
    clock.now = timer.at + lateBy;
    timer.fn();
    for (let k = 0; k < 5; k++) await Promise.resolve();
  };
  return { timers, queue, fire };
}
