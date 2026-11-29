import { describe, expect, test } from "bun:test";
import { openDb, Bindings, Monitor, PendingBinds } from "../src/db.ts";
import { DEFAULT_CONFIG } from "../src/config.ts";
import { Bridge } from "../src/bridge/bridge.ts";
import type { CardSpec } from "../src/bridge/cards.ts";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { basename, join } from "node:path";
import type { InboundHandler, InboundMessage, Transport } from "../src/bridge/transport.ts";
import type { RexCli } from "../src/bridge/rex-cli.ts";
import type { ProgramState } from "../src/types.ts";
import { formatTime } from "../src/bridge/capture-clean.ts";
import { describeStatus } from "../src/bridge/status.ts";

const CWD = "/tmp/rlb-bridge-test/repo";
const SESSION = "session:01a1976e-ae2a-7660-8d9a-ddfe14f8f04d";
const BLOCK = "block:01a1976e-ae2a-776a-8396-019bd8dd86d2";
const CHAT = "oc_test";
const MSG_THREAD = `lark:${CHAT}:om_user_1`; // the message that triggered us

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
  posted: { cards: { chatId: string; spec: CardSpec; replyTo?: string }[]; texts: string[]; reactions: string[]; unreacts: string[]; files: { chatId: string; path: string }[] };
  sent: string[];
  keys: string[];
  fetched: { messageId: string; keys: string[] }[];
  emit: (msg: InboundMessage) => Promise<void>;
}

function recordingTransport(h: Harness): Transport {
  let mention: InboundHandler = async () => undefined;
  h.emit = (msg) => mention(msg);
  return {
    start: async () => undefined,
    stop: async () => undefined,
    postCard: async (chatId, spec, replyTo) => void h.posted.cards.push({ chatId, spec, replyTo }),
    postText: async (threadId, text) => void h.posted.texts.push(`${threadId} ${text}`),
    react: async (threadId, messageId, emoji) => void h.posted.reactions.push(`${threadId} ${messageId} ${emoji}`),
    removeReact: async (threadId, messageId, emoji) => void h.posted.unreacts.push(`${threadId} ${messageId} ${emoji}`),
    postFile: async (chatId, path) => {
      h.posted.files.push({ chatId, path });
      return { kind: path.endsWith(".png") ? "image" : "file", name: basename(path) };
    },
    onMessage: (fn) => void (mention = fn),
    fetchResources: async (messageId, refs) => {
      h.fetched.push({ messageId, keys: refs.map((r) => r.fileKey) });
      return refs.map((r, i) => ({ path: `/tmp/inbox/${messageId}-${i + 1}.png`, kind: r.type }));
    },
  };
}

async function setup(cliOverrides: Record<string, unknown> = {}, configOver: Partial<typeof DEFAULT_CONFIG> = {}, bound = true, monitored = false) {
  const h: Harness = {
    posted: { cards: [], texts: [], reactions: [], unreacts: [], files: [] },
    sent: [],
    keys: [],
    fetched: [],
    emit: async () => undefined,
  };
  const cli = fakeCli({
    send: async (_b: string, _s: string, text: string) => void h.sent.push(text),
    sendKey: async (_b: string, _s: string, key: string) => void h.keys.push(key),
    ...cliOverrides,
  });
  const db = openDb(":memory:");
  if (bound) Bindings.add(db, { chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "rlb-bridge-test" });
  if (monitored) Monitor.set(db, true);
  const transport = recordingTransport(h);
  const bridge = new Bridge({ db, config: { ...DEFAULT_CONFIG, hostLabel: "rlb-test-host", debounceMs: 30, submitDelayMs: 5, submitVerifyMs: 60, ...configOver }, cli, transport, log: () => {} });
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
  threadId: MSG_THREAD,
  chatId: CHAT,
  messageId: "om_user_1",
  text,
  authorIsMe: false,
  ...over,
});

describe("Bridge outbound (bound tabs only, blocked by default)", () => {
  test("blocked -> root post + one card in the bound chat", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    const card = h.posted.cards[0]!;
    expect(card.chatId).toBe(CHAT);
    expect(card.spec.title).toBe("⛔ blocked · permission");
    expect(card.spec.footer).toBe(`> rlb-bridge-test · shell-dd86d2 on rlb-test-host · ${formatTime("2026-11-25T10:00:00.000000+08:00")}`);
    expect(card.spec.paragraphs).toEqual(["**probe**：m-blocked"]);
    expect(card.spec.code).not.toContain("╭────╮");
    expect(card.spec.code).toContain("> approve?");
    await bridge.stop();
  });

  test("done is a one-line card without a screen capture", async () => {
    const { h, bridge } = await setup({ capture: async () => {
      throw new Error("must not capture for done");
    } }, {}, true, true);
    await bridge.handle(status("done", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.title).toBe("✅ Done");
    expect(h.posted.cards[0]!.spec.code).toBeUndefined();
    expect(h.posted.cards[0]!.spec.footer).toBe(`> rlb-bridge-test · shell-dd86d2 on rlb-test-host · ${formatTime("2026-11-25T10:00:00.000000+08:00")}`);
    await bridge.stop();
  });

  test("a live bind code still on the terminal screen never reaches the card", async () => {
    let screen = "❯ working";
    const { h, bridge } = await setup({ capture: async () => screen });
    const req = await bridge.createBindRequest(BLOCK, SESSION);
    screen = `待确认的 bind id：\n  ${req.code} → repo（终端 dd86d2，10 分钟后过期）\n❯ approve?`;
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.code).not.toContain(req.code);
    expect(h.posted.cards[0]!.spec.code).toContain("▪▪▪▪▪▪ → repo");
    expect(h.posted.cards[0]!.spec.code).toContain("❯ approve?");
    await bridge.stop();
  });

  test("done right after an agent reply is suppressed so cards do not stack", async () => {
    const { h, bridge } = await setup({}, { doneSuppressAfterReplyMs: 1000 }, true, true);
    await bridge.sendFromAgent(BLOCK, "改好了", "reply");
    await bridge.handle(status("done", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1); // only the reply
    await bridge.stop();
  });

  test("done long after an agent reply still goes out", async () => {
    const { h, bridge } = await setup({}, { doneSuppressAfterReplyMs: 20 }, true, true);
    await bridge.sendFromAgent(BLOCK, "改好了", "reply");
    await sleep(40);
    await bridge.handle(status("done", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards.at(-1)!.spec.title).toBe("✅ Done");
    await bridge.stop();
  });

  test("a locally started turn is silent by default; a Feishu-started turn gets its Done", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("working", "2026-11-25T10:00:00.000000+08:00")); // typed at the keyboard
    await bridge.handle(status("done", "2026-11-25T10:00:05.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    await h.emit(inbound("跑一下测试")); // injected: the next working is a remote turn
    await bridge.handle(status("done", "2026-11-25T10:00:06.000000+08:00"));
    await bridge.handle(status("working", "2026-11-25T10:00:07.000000+08:00"));
    await bridge.handle(status("done", "2026-11-25T10:00:20.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.title).toBe("✅ Done");
    await bridge.stop();
  });

  test("monitor on (machine-wide) sends Done for local turns too; blocked is never gated", async () => {
    const { h, bridge, db } = await setup({}, { remoteTurnWindowMs: 40 });
    await h.emit(inbound("monitor on"));
    expect(Monitor.get(db)).toBe(true);
    expect(h.posted.texts.some((t) => t.includes("monitor on"))).toBe(true);
    expect(h.sent).toHaveLength(1); // the broadcast line
    expect(describeStatus(db, { credentials: "ok" })).toContain("monitor：on");
    await bridge.handle(status("working", "2026-11-25T10:00:00.000000+08:00"));
    await bridge.handle(status("done", "2026-11-25T10:00:05.000000+08:00")); // ack of the broadcast: muted
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.handle(status("working", "2026-11-25T10:00:06.000000+08:00"));
    await bridge.handle(status("done", "2026-11-25T10:00:09.000000+08:00")); // a real local turn: Done
    await sleep(90);
    expect(h.posted.cards.at(-1)!.spec.title).toBe("✅ Done");
    await h.emit(inbound("monitor off"));
    await sleep(60); // past the remote window: what follows is typed at the keyboard
    await bridge.handle(status("working", "2026-11-25T10:05:00.000000+08:00"));
    await bridge.handle(status("blocked", "2026-11-25T10:05:05.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards.at(-1)!.spec.title).toBe("⛔ blocked · permission"); // blocked always goes out
    await bridge.handle(status("done", "2026-11-25T10:05:06.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards.at(-1)!.spec.title).toBe("⛔ blocked · permission"); // local done stays silent
    await bridge.stop();
  });

  test("monitor on broadcasts one line to the bound terminal and mutes the Done of that acknowledgement", async () => {
    const { h, bridge, db } = await setup();
    await h.emit(inbound("monitor on"));
    expect(Monitor.get(db)).toBe(true);
    expect(h.sent).toEqual([
      "【rex-lark 系统提示】用户已离开（monitor on），无需回复这条。之后每轮结束用 rex-lark reply 把结果摘要发到本群；需要用户决定的事也发飞书。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要。",
    ]);
    expect(h.posted.texts.at(-1)).toContain("已通知 1 个终端");
    await bridge.handle(status("working", "2026-11-25T10:00:00.000000+08:00"));
    await bridge.handle(status("done", "2026-11-25T10:00:05.000000+08:00")); // the agent acknowledging
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.handle(status("working", "2026-11-25T10:01:00.000000+08:00"));
    await bridge.handle(status("done", "2026-11-25T10:02:00.000000+08:00")); // a real local turn afterwards
    await sleep(90);
    expect(h.posted.cards.at(-1)!.spec.title).toBe("✅ Done");
    await h.emit(inbound("monitor off"));
    expect(h.sent).toHaveLength(1); // coming back is silent: the user just talks to the agents
    expect(Monitor.get(db)).toBe(false);
    await bridge.stop();
  });

  test("a closed bound terminal is skipped by the broadcast", async () => {
    const { h, bridge } = await setup({ inspectBlock: async () => null });
    const r = await bridge.broadcastMonitor();
    expect(r.delivered).toEqual([]);
    expect(r.skipped[0]).toContain("已关闭");
    expect(h.sent).toEqual([]);
    await bridge.stop();
  });

  test("error is silent with the default config", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("error", "2026-11-25T10:00:00.000000+08:00"));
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
    const { h, bridge } = await setup({}, { notifyStates: ["blocked", "done"] }, true, true);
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
    expect(h.posted.cards).toHaveLength(0);
    await bridge.stop();
  });

  test("block closed posts a farewell and removes the binding", async () => {
    const { h, bridge, db } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    await bridge.handle({ type: "closed", sessionId: SESSION, blockId: BLOCK });
    expect(h.posted.cards.at(-1)!.spec.title).toContain("终端已退出，绑定已解除");
    expect(Bindings.byBlock(db, BLOCK)).toBeNull();
    await bridge.stop();
  });
});

describe("Bridge inbound", () => {
  test("any message in the bound group is injected with the Feishu prefix and acknowledged", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("@rex-mini   yes \n please"));
    expect(h.sent).toEqual(["【rex-lark 飞书投递】（默认用 rex-lark reply 回复）yes please"]);
    expect(h.keys).toEqual(["enter"]);
    expect(h.posted.reactions).toEqual([`${MSG_THREAD} om_user_1 OK`]);
    await bridge.stop();
  });

  test("images are downloaded and their local paths injected instead of the placeholder", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("![image](img_v3_abc) 看看这张", { resources: [{ type: "image", fileKey: "img_v3_abc" }] }));
    expect(h.fetched).toEqual([{ messageId: "om_user_1", keys: ["img_v3_abc"] }]);
    expect(h.sent[0]).toBe(
      "【rex-lark 飞书投递】（默认用 rex-lark reply 回复）看看这张（附件 1 个：/tmp/inbox/om_user_1-1.png，用 read 查看）",
    );
    await bridge.stop();
  });

  test("an image-only message still carries text", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("![image](img_k)", { resources: [{ type: "image", fileKey: "img_k" }] }));
    expect(h.sent[0]).toMatch(/^【rex-lark 飞书投递】（默认用 rex-lark reply 回复）发了 1 个附件（附件 1 个：\/tmp\/inbox\/om_user_1-1\.png/);
    await bridge.stop();
  });

  test("control characters and newlines never reach the terminal", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("rm -rf \u0003 /tmp\n reboot \u001b[2J"));
    expect(h.sent[0]).toMatch(/^【rex-lark 飞书投递】（默认用 rex-lark reply 回复）rm -rf \/tmp reboot \[2J/);
    const r = await bridge.injectText(BLOCK, SESSION, "a\nb");
    expect(r.ok).toBe(true);
    expect(h.sent.at(-1)).toMatch(/a b$/);
    await bridge.injectText(BLOCK, SESSION, "a\tb"); // a tab would be a completion keypress
    expect(h.sent.at(-1)).toMatch(/a b$/);
    expect(await bridge.injectText(BLOCK, SESSION, "\u0003")).toEqual({ ok: false, reason: "没有可注入的文字" });
    await bridge.stop();
  });

  test("the author name is part of the prefix", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("@rex-mini status?", { authorName: "George" }));
    expect(h.sent).toEqual(["【rex-lark 飞书投递·George】（默认用 rex-lark reply 回复）status?"]);
    await h.emit(inbound("hi", { authorName: "George\tX" })); // a display name is user-controlled too
    expect(h.sent.at(-1)).toMatch(/^【rex-lark 飞书投递·George X】（默认用 rex-lark reply 回复）hi$/);
    await bridge.stop();
  });

  test("from an unbound chat only bind (and help) are honoured; monitor/status/unbind are refused without side effects", async () => {
    const { h, bridge, db } = await setup({}, {}, false);
    await h.emit(inbound("monitor on"));
    expect(Monitor.get(db)).toBe(false);
    expect(h.sent).toEqual([]); // nothing was injected into any terminal
    expect(h.posted.cards).toEqual([]);
    expect(h.posted.texts.at(-1)).toContain("本群未绑定");
    await h.emit(inbound("status"));
    expect(h.posted.texts.at(-1)).toContain("本群未绑定");
    expect(h.posted.texts.at(-1)).not.toContain("monitor：");
    await h.emit(inbound("unbind"));
    expect(h.posted.texts.at(-1)).toContain("本群未绑定");
    await bridge.stop();
  });

  test("messages from other chats or our own are ignored", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("hi", { chatId: "oc_other" }));
    await h.emit(inbound("hi", { authorIsMe: true }));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([]);
    await bridge.stop();
  });

  test("an Enter the TUI dropped is pressed again once the draft is still on screen", async () => {
    let screen = "❯ hello stuck";
    let enters = 0;
    const { h, bridge } = await setup({
      capture: async () => screen,
      sendKey: async (_b: string, _s: string, key: string) => {
        h.keys.push(key);
        if (++enters === 2) screen = "done"; // the TUI dropped the first Enter
      },
    });
    const r = await bridge.injectText(BLOCK, SESSION, "hello stuck");
    expect(r).toEqual({ ok: true });
    expect(h.keys).toEqual(["enter", "enter"]);
    await bridge.stop();
  });

  test("gives up with a clear reason when the draft survives two Enters", async () => {
    const { h, bridge } = await setup({ capture: async () => "❯ hello stuck" });
    const r = await bridge.injectText(BLOCK, SESSION, "hello stuck");
    expect(r.ok).toBe(false);
    expect(h.keys).toEqual(["enter", "enter"]);
    await bridge.stop();
  });

  test("refuses to inject when the 7501 owner is no longer the foreground process", async () => {
    const { h, bridge } = await setup({
      blockProcess: async () => ({ foreground: { pid: 999, name: "zsh", cwd: CWD }, child: null, ancestors: [] }),
    });
    await h.emit(inbound("rm -rf /"));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([`${MSG_THREAD} 注入失败：agent 已退出，未注入`]);
    await bridge.stop();
  });

  test("a closed terminal is reported and forgotten", async () => {
    const { h, bridge, db } = await setup({ inspectBlock: async () => null });
    await h.emit(inbound("hello"));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([`${MSG_THREAD} 注入失败：终端已退出`]);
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
    await h.emit(inbound(`@rex-mini bind ${req.code.toLowerCase()}`));
    expect(Bindings.byChat(db, CHAT)?.block_id).toBe(BLOCK);
    expect(PendingBinds.get(db, req.code)).toBeNull();
    expect(h.posted.texts[0]).toContain("已绑定 repo（终端 dd86d2）→ 本群");
    await bridge.stop();
  });

  test("expired or unknown codes are rejected without binding", async () => {
    const { h, bridge, db } = await setup({}, {}, false);
    await h.emit(inbound("@rex-mini bind NOPE00"));
    expect(Bindings.byChat(db, CHAT)).toBeNull();
    expect(h.posted.texts[0]).toContain("无效或已过期");
    const req = await bridge.createBindRequest(BLOCK, SESSION, -1);
    await h.emit(inbound(`@rex-mini bind ${req.code}`));
    expect(Bindings.byChat(db, CHAT)).toBeNull();
    await bridge.stop();
  });

  test("unbind drops a card already queued for the old terminal", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00")); // inside the debounce window
    await h.emit(inbound("unbind"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    expect(h.posted.texts.at(-1)).toContain("已解除");
    await bridge.stop();
  });

  test("unbind removes the binding; status lists it", async () => {
    const { h, bridge, db } = await setup();
    await h.emit(inbound("@rex-mini status"));
    expect(h.posted.texts[0]).toContain("rlb-bridge-test");
    const req = await bridge.createBindRequest(BLOCK, SESSION);
    await h.emit(inbound("status"));
    const chatStatus = h.posted.texts.at(-1)!;
    expect(chatStatus).toContain("本群绑定：");
    expect(chatStatus).toContain("待确认的 bind id：1 个");
    expect(chatStatus).not.toContain(req.code); // chat output never carries a live bind code
    expect(describeStatus(db, { credentials: "ok" })).toContain(req.code); // the operator CLI still does
    PendingBinds.remove(db, req.code);
    await h.emit(inbound("@rex-mini unbind"));
    expect(Bindings.byChat(db, CHAT)).toBeNull();
    expect(h.posted.texts.at(-1)).toContain("已解除");
    await bridge.stop();
  });
});

describe("agent -> Feishu (rex-lark reply / notify)", () => {
  test("posts the agent's text as a top-level card in the bound group", async () => {
    const { h, bridge } = await setup();
    const r = await bridge.sendFromAgent(BLOCK, "改好了，**请验收**", "reply");
    expect(r).toEqual({ ok: true, chatId: CHAT, files: { sent: [], failed: [] } });
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.title).toBeUndefined();
    expect(h.posted.cards[0]!.spec.paragraphs).toEqual(["改好了，**请验收**"]);
    expect(h.posted.cards[0]!.replyTo).toBeUndefined(); // nothing to answer yet: top-level
    await bridge.stop();
  });

  test("--file: the card goes top-level and each file follows; bad paths are reported per file", async () => {
    const { h, bridge } = await setup();
    const png = join(mkdtempSync(join(tmpdir(), "rlb-file-")), "shot.png");
    writeFileSync(png, Buffer.alloc(10));
    await h.emit(inbound("@rex-mini 看图"));
    const r = await bridge.sendFromAgent(BLOCK, "结果见图", "reply", [png, "/tmp/does-not-exist.png", "relative.png"]);
    expect(r).toEqual({ ok: true, chatId: CHAT, files: { sent: ["shot.png"], failed: [expect.stringContaining("does-not-exist.png：文件不存在"), "relative.png：路径必须是绝对路径"] } });
    expect(h.posted.cards.at(-1)!.replyTo).toBeUndefined(); // top-level so the image sits right under it
    expect(h.posted.files).toEqual([{ chatId: CHAT, path: png }]);
    expect(h.posted.unreacts).toHaveLength(0); // not an answer to a specific message any more
    const only = await bridge.sendFromAgent(BLOCK, "", "notify", [png]);
    expect(only.ok).toBe(true);
    expect(h.posted.files).toHaveLength(2);
    expect(await bridge.sendFromAgent(BLOCK, "", "reply", ["/nope"])).toMatchObject({ ok: false });
    expect(await bridge.sendFromAgent(BLOCK, "x", "reply", [png, png, png, png, png])).toMatchObject({ ok: true, files: { sent: ["shot.png", "shot.png", "shot.png", "shot.png"], failed: [expect.stringContaining("最多 4 个")] } });
    await bridge.stop();
  });

  test("a reply after an inbound @bot message nests under that message; notify stays top-level", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("@rex-mini 进展如何？"));
    expect(h.sent[0]).toMatch(/^【rex-lark 飞书投递】（默认用 rex-lark reply 回复）进展如何？/);
    await bridge.sendFromAgent(BLOCK, "快好了", "reply");
    expect(h.posted.cards.at(-1)!.replyTo).toBe("om_user_1");
    expect(h.posted.unreacts).toEqual([`${MSG_THREAD} om_user_1 OK`]); // answered: the ✅ comes off
    await bridge.sendFromAgent(BLOCK, "顺便说一句", "notify");
    expect(h.posted.cards.at(-1)!.replyTo).toBeUndefined();
    expect(h.posted.cards.at(-1)!.spec.title).toBe("📢 通知");
    expect(h.posted.unreacts).toHaveLength(1); // notify touches nothing
    await bridge.stop();
  });

  test("refuses when the tab is not bound", async () => {
    const { bridge } = await setup({}, {}, false);
    const r = await bridge.sendFromAgent(BLOCK, "hello", "notify");
    expect(r.ok).toBe(false);
    await bridge.stop();
  });
});
