import { describe, expect, test } from "bun:test";
import { openDb, Bindings, PendingBinds, Threads } from "../src/db.ts";
import { DEFAULT_CONFIG } from "../src/config.ts";
import { Bridge } from "../src/bridge/bridge.ts";
import type { CardSpec } from "../src/bridge/cards.ts";
import type { InboundHandler, InboundMessage, Transport } from "../src/bridge/transport.ts";
import type { RexCli } from "../src/bridge/rex-cli.ts";
import type { ProgramState } from "../src/types.ts";

const CWD = "/tmp/rlb-bridge-test/repo";
const SESSION = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
const BLOCK = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2";
const CHAT = "oc_test";
const THREAD = `lark:${CHAT}:om_root`;

function fakeCli(overrides: Record<string, unknown> = {}): RexCli {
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

interface Harness {
  posted: { roots: CardSpec[]; cards: { threadId: string; spec: CardSpec }[]; texts: string[]; reactions: string[]; subscribed: string[] };
  sent: string[];
  keys: string[];
  emit: (msg: InboundMessage) => Promise<void>;
  emitMention: (msg: InboundMessage) => Promise<void>;
}

function recordingTransport(h: Harness): Transport {
  const handlers: { mention: InboundHandler; subscribed: InboundHandler } = {
    mention: async () => undefined,
    subscribed: async () => undefined,
  };
  h.emit = (msg) => handlers.subscribed(msg);
  h.emitMention = (msg) => handlers.mention(msg);
  return {
    start: async () => undefined,
    stop: async () => undefined,
    postRoot: async (chatId, spec) => {
      h.posted.roots.push(spec);
      return { rootMessageId: "om_root", threadId: `lark:${chatId}:om_root` };
    },
    postCard: async (threadId, spec) => void h.posted.cards.push({ threadId, spec }),
    postText: async (threadId, text) => void h.posted.texts.push(`${threadId} ${text}`),
    react: async (threadId, messageId, emoji) => void h.posted.reactions.push(`${threadId} ${messageId} ${emoji}`),
    resubscribe: async (threadId) => void h.posted.subscribed.push(threadId),
    onMention: (fn) => void (handlers.mention = fn),
    onSubscribedMessage: (fn) => void (handlers.subscribed = fn),
  };
}

async function setup(cliOverrides: Record<string, unknown> = {}, configOver: Partial<typeof DEFAULT_CONFIG> = {}, bound = true) {
  const h: Harness = {
    posted: { roots: [], cards: [], texts: [], reactions: [], subscribed: [] },
    sent: [],
    keys: [],
    emit: async () => undefined,
    emitMention: async () => undefined,
  };
  const cli = fakeCli({
    send: async (_b: string, _s: string, text: string) => void h.sent.push(text),
    sendKey: async (_b: string, _s: string, key: string) => void h.keys.push(key),
    ...cliOverrides,
  });
  const db = openDb(":memory:");
  if (bound) Bindings.add(db, { chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "rlb-bridge-test" });
  const transport = recordingTransport(h);
  const bridge = new Bridge({ db, config: { ...DEFAULT_CONFIG, debounceMs: 30, ...configOver }, cli, transport, log: () => {} });
  bridge.bindInbound();
  return { h, bridge, db };
}

const status = (state: ProgramState, at: string, reason = "report") => ({
  type: "status" as const,
  sessionId: SESSION,
  blockId: BLOCK,
  reason,
  record: { state, updated_at: at, kind: "permission", app: "probe", msg: `m-${state}` },
});

const sleep = (ms: number) => Bun.sleep(ms);

const inbound = (text: string, over: Partial<InboundMessage> = {}): InboundMessage => ({
  threadId: THREAD,
  chatId: CHAT,
  rootId: "om_root",
  messageId: "om_user_1",
  text,
  isMention: true,
  authorIsMe: false,
  ...over,
});

describe("Bridge outbound (bound tabs only, blocked by default)", () => {
  test("blocked -> root post + one card in the bound chat", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.roots).toHaveLength(1);
    expect(h.posted.cards).toHaveLength(1);
    const card = h.posted.cards[0]!;
    expect(card.threadId).toBe(THREAD);
    expect(card.spec.title).toBe("⛔ blocked · permission");
    expect(card.spec.subtitle).toBe("rlb-bridge-test · shell · dd86d2");
    expect(card.spec.paragraphs).toEqual(["**probe**：m-blocked"]);
    expect(card.spec.code).not.toContain("╭────╮");
    expect(card.spec.code).toContain("> approve?");
    await bridge.stop();
  });

  test("done is silent with the default config", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("done", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.stop();
  });

  test("working inside the debounce window cancels the blocked card; a later blocked is fresh", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await bridge.handle(status("working", "2026-11-25T10:00:00.300000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.handle(status("blocked", "2026-11-25T10:00:02.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    await bridge.stop();
  });

  test("a pending done survives a removal; the same status is not sent twice on resync", async () => {
    const { h, bridge } = await setup({}, { notifyStates: ["blocked", "done"] });
    await bridge.handle(status("done", "2026-11-25T10:00:00.000000+08:00"));
    await bridge.handle({ type: "removed", sessionId: SESSION, blockId: BLOCK, ids: [""] });
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    await bridge.handle(status("done", "2026-11-25T10:00:00.000000+08:00", "resync"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    await bridge.stop();
  });

  test("a pending blocked is cancelled by removal (agent exited before the card went out)", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await bridge.handle({ type: "removed", sessionId: SESSION, blockId: BLOCK, ids: [""] });
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.stop();
  });

  test("an unbound tab produces nothing", async () => {
    const { h, bridge } = await setup({}, {}, false);
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.roots).toHaveLength(0);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.stop();
  });

  test("block closed posts a farewell and removes the binding", async () => {
    const { h, bridge, db } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    await bridge.handle({ type: "closed", sessionId: SESSION, blockId: BLOCK });
    expect(h.posted.texts).toEqual([`${THREAD} 终端已退出，绑定已解除`]);
    expect(Threads.list(db)).toHaveLength(0);
    expect(Bindings.byBlock(db, BLOCK)).toBeNull();
    await bridge.stop();
  });
});

describe("Bridge inbound", () => {
  test("@bot message anywhere in the group is injected with the Feishu prefix and acknowledged", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("@rex-mini   yes \n please", { rootId: "", threadId: `lark:${CHAT}:` }));
    expect(h.sent).toEqual(["【飞书】 yes please"]);
    expect(h.keys).toEqual(["enter"]);
    expect(h.posted.reactions).toEqual([`lark:${CHAT}: om_user_1 OK`]);
    await bridge.stop();
  });

  test("the author name is part of the prefix", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("@rex-mini status?", { authorName: "George" }));
    expect(h.sent).toEqual(["【飞书·George】 status?"]);
    await bridge.stop();
  });

  test("messages without a mention, from other chats, or our own are ignored", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("hi", { isMention: false }));
    await h.emit(inbound("hi", { chatId: "oc_other" }));
    await h.emit(inbound("hi", { authorIsMe: true }));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([]);
    await bridge.stop();
  });

  test("refuses to inject when the 7501 owner is no longer the foreground process", async () => {
    const { h, bridge } = await setup({
      blockProcess: async () => ({ foreground: { pid: 999, name: "zsh", cwd: CWD }, child: null, ancestors: [] }),
    });
    await h.emit(inbound("rm -rf /"));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([`${THREAD} 注入失败：agent 已退出，未注入`]);
    await bridge.stop();
  });

  test("a closed terminal is reported and forgotten", async () => {
    const { h, bridge, db } = await setup({ inspectBlock: async () => null });
    await h.emit(inbound("hello"));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([`${THREAD} 注入失败：终端已退出`]);
    expect(Bindings.byBlock(db, BLOCK)).toBeNull();
    await bridge.stop();
  });
});

describe("bind id flow", () => {
  test("rex-lark bind mints a code for the tab; @bot bind <code> binds the chat to that tab", async () => {
    const { h, bridge, db } = await setup({}, {}, false);
    const req = await bridge.createBindRequest(BLOCK, SESSION);
    expect(req.code).toMatch(/^[A-HJ-NP-Z2-9]{6}$/);
    expect(req.path).toBe(CWD); // no .git in the fixture path: the cwd itself
    expect(req.label).toBe("repo");
    await h.emitMention(inbound(`@rex-mini bind ${req.code.toLowerCase()}`, { rootId: "", threadId: `lark:${CHAT}:` }));
    expect(Bindings.byChat(db, CHAT)?.block_id).toBe(BLOCK);
    expect(PendingBinds.get(db, req.code)).toBeNull();
    expect(h.posted.texts[0]).toContain("已绑定 repo（终端 dd86d2）→ 本群");
    await bridge.stop();
  });

  test("expired or unknown codes are rejected without binding", async () => {
    const { h, bridge, db } = await setup({}, {}, false);
    await h.emitMention(inbound("@rex-mini bind NOPE00", { rootId: "", threadId: `lark:${CHAT}:` }));
    expect(Bindings.byChat(db, CHAT)).toBeNull();
    expect(h.posted.texts[0]).toContain("无效或已过期");
    const req = await bridge.createBindRequest(BLOCK, SESSION, -1);
    await h.emitMention(inbound(`@rex-mini bind ${req.code}`));
    expect(Bindings.byChat(db, CHAT)).toBeNull();
    await bridge.stop();
  });

  test("unbind removes the binding; status lists it", async () => {
    const { h, bridge, db } = await setup();
    await h.emitMention(inbound("@rex-mini status"));
    expect(h.posted.texts[0]).toContain("rlb-bridge-test");
    await h.emitMention(inbound("@rex-mini unbind"));
    expect(Bindings.byChat(db, CHAT)).toBeNull();
    expect(h.posted.texts[1]).toContain("已解除");
    await bridge.stop();
  });
});

describe("agent -> Feishu (rex-lark reply / notify)", () => {
  test("posts the agent's text as a card in the bound thread, creating the root post if needed", async () => {
    const { h, bridge } = await setup();
    const r = await bridge.sendFromAgent(BLOCK, "改好了，**请验收**", "reply");
    expect(r).toEqual({ ok: true, threadId: THREAD });
    expect(h.posted.roots).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.title).toBe("💬 回复");
    expect(h.posted.cards[0]!.spec.paragraphs).toEqual(["改好了，**请验收**"]);
    await bridge.stop();
  });

  test("refuses when the tab is not bound", async () => {
    const { bridge } = await setup({}, {}, false);
    const r = await bridge.sendFromAgent(BLOCK, "hello", "notify");
    expect(r.ok).toBe(false);
    await bridge.stop();
  });
});
