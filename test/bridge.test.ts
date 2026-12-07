import { describe, expect, test } from "bun:test";
import { openDb, Bindings, BlockState, Monitor, Outbox, OUTBOX_LIFETIME_MS, PendingBinds } from "../src/db.ts";
import { DEFAULT_CONFIG } from "../src/config.ts";
import { Bridge, type BridgeDeps } from "../src/bridge/bridge.ts";
import { requestBind } from "../src/bridge/bind.ts";
import { createRexTerminal } from "../src/bridge/rex-terminal.ts";
import { mkdtempSync, writeFileSync } from "node:fs";
import { BLOCK, BLOCK2, CHAT, CWD, SESSION, CLOCK0, fakeCli, recordingTransport, type Harness, seed } from "./harness.ts";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { InboundMessage, Transport, TransportHealth } from "../src/bridge/transport.ts";
import type { ProgramState } from "../src/types.ts";
import { formatTime } from "../src/bridge/capture-clean.ts";
import { localStatus } from "../src/bridge/status.ts";
import { createLineSplitter } from "../src/bridge/rex-cli.ts";
import { DEFAULT_PROFILE } from "../src/profiles.ts";
import { Home } from "../src/bridge/channels.ts";
import type { SendResponse } from "../src/bridge/protocol.ts";
import type { InboundFrame } from "../src/bridge/stream.ts";

async function setup(
  cliOverrides: Record<string, unknown> = {},
  configOver: Partial<typeof DEFAULT_CONFIG> = {},
  bound = true,
  monitored = false,
  profiles: string[] = [DEFAULT_PROFILE],
  clock: { now: number } = { now: CLOCK0 },
  wrap?: (t: Transport, profile: string) => Transport,
  extra: Partial<BridgeDeps> = {},
) {
  const h: Harness = {
    posted: { cards: [], texts: [], reactions: [], unreacts: [], files: [] },
    byProfile: {},
    sent: [],
    keys: [],
    fetched: [],
    injected: [],
    logs: [],
    chatLabels: { oc_group: "Group", oc_dm: "私聊" },
    labelLookups: [],
    botIds: {},
    emit: async () => undefined,
    emitAs: async () => undefined,
  };
  const cli = fakeCli({
    send: async (b: string, _s: string, text: string) => {
      h.injected.push(b);
      h.sent.push(text);
    },
    sendKey: async (_b: string, _s: string, key: string) => void h.keys.push(key),
    ...cliOverrides,
  });
  const db = openDb(":memory:");
  if (bound) seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "rlb-bridge-test" });
  if (monitored) Monitor.set(db, true);
  const transports = new Map(profiles.map((p) => [p, wrap ? wrap(recordingTransport(h, p), p) : recordingTransport(h, p)]));
  h.posted = h.byProfile[DEFAULT_PROFILE]!;
  h.emit = (msg) => h.emitAs(DEFAULT_PROFILE, msg);
  const config = { ...DEFAULT_CONFIG, hostLabel: "rlb-test-host", debounceMs: 30, blockedHoldMs: 40, submitDelayMs: 5, submitVerifyMs: 60, ...configOver };
  const bridge = new Bridge({ db, config, cli, transports, log: (m) => h.logs.push(m), now: () => clock.now, ...extra });
  await bridge.bindInbound();
  return { h, bridge, db, terminal: createRexTerminal(cli, { ...config, log: () => {} }) };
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
  chatId: CHAT,
  messageId: "om_user_1",
  replyTo: "om_user_1", // a top-level message is its own root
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
    const { h, bridge } = await setup(
      {
        capture: async () => {
          throw new Error("must not capture for done");
        },
      },
      {},
      true,
      true,
    );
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
    const { h, bridge, db, terminal } = await setup({ capture: async () => screen });
    const req = await requestBind(db, terminal, BLOCK, SESSION);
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
    expect(localStatus(db, { credentials: "ok" })).toContain("monitor：on");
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

  test("working inside the hold cancels the blocked card; a later blocked that lasts is announced", async () => {
    const { h, bridge } = await setup();
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await bridge.handle(status("working", "2026-11-25T10:00:00.300000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    expect(h.logs.at(-1)).toBe("[dd86d2] blocked 已解除（未满 0s），不通知");
    await bridge.handle(status("blocked", "2026-11-25T10:00:02.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(1);
    await bridge.stop();
  });

  test("a pending blocked survives only while the latest report is still blocked: a resync that says done cancels it", async () => {
    const { h, bridge } = await setup({}, { blockedHoldMs: 300 }, true, true);
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(100);
    await bridge.handle(status("done", "2026-11-25T10:00:00.100000+08:00", "resync"));
    await sleep(600);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.handle(status("done", "2026-11-25T10:00:01.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards.map((c) => c.spec.title)).toEqual(["✅ Done"]);
    await bridge.stop();
  });

  test("a picker the user opens and closes (pi reports it as blocked · question) is not announced; a real wait is", async () => {
    const { h, bridge } = await setup({}, { blockedHoldMs: 400 });
    await bridge.handle({
      type: "status",
      sessionId: SESSION,
      blockId: BLOCK,
      record: { state: "blocked", kind: "question", app: "pi", msg: "Select model profile:", updated_at: "2026-11-25T10:00:00.000000+08:00" },
      reason: "report",
    });
    await sleep(150);
    await bridge.handle(status("working", "2026-11-25T10:00:00.150000+08:00"));
    await sleep(400);
    expect(h.posted.cards).toHaveLength(0);
    await bridge.handle({
      type: "status",
      sessionId: SESSION,
      blockId: BLOCK,
      record: { state: "blocked", kind: "question", app: "pi", msg: "Fix the failing test?", updated_at: "2026-11-25T10:00:01.000000+08:00" },
      reason: "report",
    });
    await sleep(150);
    expect(h.posted.cards).toHaveLength(0);
    await sleep(400);
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.paragraphs.join(" ")).toContain("Fix the failing test?");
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
    expect(h.posted.reactions).toEqual([`${CHAT} om_user_1 OK`]);
    await bridge.stop();
  });

  test("images are downloaded and their local paths injected instead of the placeholder", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("看看这张", { resources: [{ type: "image", fileKey: "img_v3_abc" }] })); // the adapter already stripped the placeholder
    expect(h.fetched).toEqual([{ messageId: "om_user_1", keys: ["img_v3_abc"] }]);
    expect(h.sent[0]).toBe("【rex-lark 飞书投递】（默认用 rex-lark reply 回复）看看这张（附件 1 个：/tmp/inbox/om_user_1-1.png，用 read 查看）");
    await bridge.stop();
  });

  test("an image-only message still carries text", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("", { resources: [{ type: "image", fileKey: "img_k" }] }));
    expect(h.sent[0]).toMatch(/^【rex-lark 飞书投递】（默认用 rex-lark reply 回复）发了 1 个附件（附件 1 个：\/tmp\/inbox\/om_user_1-1\.png/);
    await bridge.stop();
  });

  test("inbound text reaches the terminal as one line without the mention or control characters", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("rm -rf \u0003 /tmp\n reboot \u001b[2J"));
    expect(h.sent).toEqual(["【rex-lark 飞书投递】（默认用 rex-lark reply 回复）rm -rf /tmp reboot [2J"]);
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

  test("refuses to inject when the 7501 owner is no longer the foreground process", async () => {
    const { h, bridge } = await setup({
      blockProcess: async () => ({ foreground: { pid: 999, name: "zsh", cwd: CWD }, child: null, ancestors: [] }),
    });
    await h.emit(inbound("rm -rf /"));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([`${CHAT} ↩om_user_1 注入失败：agent 已退出，未注入`]);
    await bridge.stop();
  });

  test("a closed terminal is reported and forgotten", async () => {
    const { h, bridge, db } = await setup({ inspectBlock: async () => null });
    await h.emit(inbound("hello"));
    expect(h.sent).toEqual([]);
    expect(h.posted.texts).toEqual([`${CHAT} ↩om_user_1 注入失败：终端已退出`]);
    expect(Bindings.byBlock(db, BLOCK)).toBeNull();
    await bridge.stop();
  });
});

describe("bind id flow", () => {
  test("rex-lark bind mints a code for the tab; @bot bind <code> binds the chat to that tab", async () => {
    const { h, bridge, db, terminal } = await setup({}, {}, false);
    const req = await requestBind(db, terminal, BLOCK, SESSION);
    expect(req.code).toMatch(/^[A-HJ-NP-Z2-9]{6}$/);
    expect(req.path).toBe(CWD); // no .git in the fixture path: the cwd itself
    expect(req.label).toBe("repo");
    await h.emit(inbound(`@rex-mini bind ${req.code.toLowerCase()}`));
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)?.block_id).toBe(BLOCK);
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)?.profile).toBe(DEFAULT_PROFILE);
    expect(PendingBinds.get(db, req.code)).toBeNull();
    expect(h.posted.texts[0]).toContain("已绑定 repo（终端 dd86d2）→ 本群");
    await bridge.stop();
  });

  test("expired or unknown codes are rejected without binding", async () => {
    const { h, bridge, db, terminal } = await setup({}, {}, false);
    await h.emit(inbound("@rex-mini bind NOPE00"));
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)).toBeNull();
    expect(h.posted.texts[0]).toContain("无效或已过期");
    const req = await requestBind(db, terminal, BLOCK, SESSION, DEFAULT_PROFILE, -1);
    await h.emit(inbound(`@rex-mini bind ${req.code}`));
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)).toBeNull();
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
    const { h, bridge, db, terminal } = await setup();
    await h.emit(inbound("@rex-mini status"));
    expect(h.posted.texts[0]).toContain("rlb-bridge-test");
    const req = await requestBind(db, terminal, BLOCK, SESSION);
    await h.emit(inbound("status"));
    const chatStatus = h.posted.texts.at(-1)!;
    expect(chatStatus).toContain("本群绑定（rex）：");
    expect(chatStatus).toContain("待确认的 bind id：1 个");
    expect(chatStatus).not.toContain(req.code); // chat output never carries a live bind code
    expect(localStatus(db, { credentials: "ok" })).toContain(req.code); // the operator CLI still does
    PendingBinds.remove(db, req.code);
    await h.emit(inbound("@rex-mini unbind"));
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)).toBeNull();
    expect(h.posted.texts.at(-1)).toContain("已解除");
    await bridge.stop();
  });
});

describe("agent -> Feishu (rex-lark reply / notify)", () => {
  test("posts the agent's text as a top-level card in the bound group", async () => {
    const { h, bridge } = await setup();
    const r = await bridge.sendFromAgent(BLOCK, "改好了，**请验收**", "reply");
    expect(r).toEqual({ ok: true, chatId: CHAT, channel: CHAT, files: { sent: [], failed: [] } });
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
    expect(r).toEqual({
      ok: true,
      chatId: CHAT,
      channel: CHAT,
      files: { sent: ["shot.png"], failed: [expect.stringContaining("does-not-exist.png：文件不存在"), "relative.png：路径必须是绝对路径"] },
    });
    expect(h.posted.cards.at(-1)!.replyTo).toBeUndefined(); // top-level so the image sits right under it
    expect(h.posted.files).toEqual([{ chatId: CHAT, path: png }]);
    expect(h.posted.unreacts).toHaveLength(0); // not an answer to a specific message any more
    const only = await bridge.sendFromAgent(BLOCK, "", "notify", [png]);
    expect(only.ok).toBe(true);
    expect(h.posted.files).toHaveLength(2);
    expect(await bridge.sendFromAgent(BLOCK, "", "reply", ["/nope"])).toMatchObject({ ok: false });
    expect(await bridge.sendFromAgent(BLOCK, "x", "reply", [png, png, png, png, png])).toMatchObject({
      ok: true,
      files: { sent: ["shot.png", "shot.png", "shot.png", "shot.png"], failed: [expect.stringContaining("最多 4 个")] },
    });
    await bridge.stop();
  });

  test("a reply after an inbound @bot message nests under that message; notify stays top-level", async () => {
    const { h, bridge } = await setup();
    await h.emit(inbound("@rex-mini 进展如何？"));
    expect(h.sent[0]).toMatch(/^【rex-lark 飞书投递】（默认用 rex-lark reply 回复）进展如何？/);
    await bridge.sendFromAgent(BLOCK, "快好了", "reply");
    expect(h.posted.cards.at(-1)!.replyTo).toBe("om_user_1");
    expect(h.posted.unreacts).toEqual([`${CHAT} om_user_1 OK`]);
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

describe("Bridge profiles (identity is a property of the binding)", () => {
  const both = ["rex", "alt"];

  test("a message arriving on a profile routes only to that profile's binding, both directions", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, both);
    seed(db, { profile: "rex", chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "rex-tab" });
    seed(db, { profile: "alt", chat_id: CHAT, block_id: BLOCK2, session_id: SESSION, path: CWD, label: "alt-tab" });
    await h.emitAs("alt", inbound("给 alt 的话", { messageId: "om_alt" }));
    await h.emitAs("rex", inbound("给 rex 的话", { messageId: "om_rex" }));
    expect(h.injected).toEqual([BLOCK2, BLOCK]);
    expect(h.sent[0]).toContain("给 alt 的话");
    expect(h.sent[1]).toContain("给 rex 的话");
    expect(h.byProfile.alt!.reactions).toEqual([`${CHAT} om_alt OK`]);
    expect(h.byProfile.rex!.reactions).toEqual([`${CHAT} om_rex OK`]);
    await bridge.stop();
  });

  test("rex-lark reply / notify leave through the binding's own profile", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, both);
    seed(db, { profile: "alt", chat_id: CHAT, block_id: BLOCK2, session_id: SESSION, path: CWD, label: "alt-tab" });
    await h.emitAs("alt", inbound("问题", { messageId: "om_alt_q" }));
    const r = await bridge.sendFromAgent(BLOCK2, "回答", "reply");
    expect(r.ok).toBe(true);
    expect(h.byProfile.alt!.cards).toHaveLength(1);
    expect(h.byProfile.alt!.cards[0]!.replyTo).toBe("om_alt_q");
    expect(h.byProfile.rex!.cards).toHaveLength(0);
    expect(h.byProfile.alt!.unreacts).toEqual([`${CHAT} om_alt_q OK`]);
    await bridge.stop();
  });

  test("a bind id minted for alt is refused on the rex bot and binds on the alt bot", async () => {
    const { h, bridge, db, terminal } = await setup({}, {}, false, false, both);
    const req = await requestBind(db, terminal, BLOCK2, SESSION, "alt");
    expect(req.profile).toBe("alt");
    expect(PendingBinds.get(db, req.code)?.profile).toBe("alt");
    await h.emit(inbound(`bind ${req.code}`));
    expect(Bindings.byChat(db, "rex", CHAT)).toBeNull();
    expect(Bindings.byChat(db, "alt", CHAT)).toBeNull();
    expect(h.posted.texts[0]).toContain("这个 bind id 属于 profile alt");
    await h.emitAs("alt", inbound(`bind ${req.code}`));
    expect(Bindings.byChat(db, "alt", CHAT)?.block_id).toBe(BLOCK2);
    expect(PendingBinds.get(db, req.code)).toBeNull();
    expect(h.byProfile.alt!.texts.at(-1)).toContain("已绑定 repo（终端 d86d2e）→ 本群");
    await bridge.stop();
  });

  test("a tab already bound under another profile is refused: one tab, one identity", async () => {
    const { h, bridge, db, terminal } = await setup({}, {}, true, false, both);
    const req = await requestBind(db, terminal, BLOCK, SESSION, "alt");
    await h.emitAs("alt", inbound(`bind ${req.code}`));
    expect(h.byProfile.alt!.texts[0]).toContain("已绑定为 profile rex");
    expect(Bindings.byChat(db, "alt", CHAT)).toBeNull();
    expect(Bindings.byChat(db, "rex", CHAT)?.block_id).toBe(BLOCK);
    expect(PendingBinds.get(db, req.code)).not.toBeNull();
    await bridge.stop();
  });

  test("unbind from one profile leaves the other profile's binding alone", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, both);
    seed(db, { profile: "rex", chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "rex-tab" });
    seed(db, { profile: "alt", chat_id: CHAT, block_id: BLOCK2, session_id: SESSION, path: CWD, label: "alt-tab" });
    await h.emitAs("alt", inbound("unbind"));
    expect(Bindings.byChat(db, "alt", CHAT)).toBeNull();
    expect(Bindings.byChat(db, "rex", CHAT)?.block_id).toBe(BLOCK);
    expect(h.byProfile.alt!.texts[0]).toContain("在 profile alt 的绑定");
    await h.emit(inbound("status"));
    expect(h.posted.texts[0]).toContain("本群绑定（rex）：");
    expect(h.posted.texts[0]).toContain("rex-tab");
    await bridge.stop();
  });

  test("a profile with no binding logs the message and does nothing else", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, both);
    seed(db, { profile: "rex", chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "rex-tab" });
    await h.emitAs("alt", inbound("有人对 alt 说话"));
    expect(h.injected).toEqual([]);
    expect(h.byProfile.alt!.cards).toHaveLength(0);
    expect(h.byProfile.alt!.reactions).toEqual([]);
    expect(h.logs.some((l) => l.includes("profile alt") && l.includes("已忽略"))).toBe(true);
    expect(h.byProfile.alt!.texts).toEqual([]);
    await bridge.stop();
  });

  test("status and unbound-chat replies name the profile the message arrived on", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, both);
    seed(db, { profile: "alt", chat_id: CHAT, block_id: BLOCK2, session_id: SESSION, path: CWD, label: "alt-tab" });
    await h.emit(inbound("monitor on"));
    expect(h.posted.texts[0]).toContain("本群未绑定");
    await h.emitAs("alt", inbound("status"));
    expect(h.byProfile.alt!.texts[0]).toContain("本群绑定（alt）：");
    expect(h.byProfile.alt!.texts[0]).toContain("alt-tab");
    Monitor.set(db, false);
    await bridge.stop();
  });

  test("a binding whose profile is not connected: replies fail with a reason, cards are logged not sent", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [DEFAULT_PROFILE]);
    seed(db, { profile: "alt", chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "alt-tab" });
    const r = await bridge.sendFromAgent(BLOCK, "回答", "reply");
    expect(r).toEqual({ ok: false, reason: expect.stringContaining("profile alt 未连接") });
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toHaveLength(0);
    expect(h.logs.some((l) => l.includes("profile alt 未连接") && l.includes("blocked"))).toBe(true);
    await bridge.stop();
  });
});

describe("Bridge channels (one tab, several chats: home is the default, --to names another)", () => {
  const ok = (r: SendResponse) => {
    if (!r.ok) throw new Error(r.reason);
    return r;
  };
  const ALT = "alt";
  const twoChannels = (db: ReturnType<typeof openDb>) => {
    seed(db, { profile: ALT, chat_id: "oc_group", block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    seed(db, { profile: ALT, chat_id: "oc_dm", block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    Home.set(db, ALT, BLOCK, "oc_dm");
  };

  test("reply, notify and status cards go home by default; --to takes a chat id or home", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [ALT]);
    twoChannels(db);
    expect(ok(await bridge.sendFromAgent(BLOCK, "a", "reply")).chatId).toBe("oc_dm");
    expect(ok(await bridge.sendFromAgent(BLOCK, "b", "reply", [], "oc_group")).channel).toBe("Group");
    expect(ok(await bridge.sendFromAgent(BLOCK, "e", "notify", [], "home")).chatId).toBe("oc_dm");
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.byProfile.alt!.cards.at(-1)!.chatId).toBe("oc_dm");
    expect(h.logs.some((l) => l.includes("alt/私聊"))).toBe(true);
    await bridge.stop();
  });

  test("a reply without --to answers in the channel the latest message came from; notify still goes home; a stale message falls back to home", async () => {
    const clock = { now: CLOCK0 };
    const { h, bridge, db } = await setup({}, {}, false, false, [ALT], clock);
    twoChannels(db);
    await h.emitAs(ALT, inbound("群里问", { chatId: "oc_group", messageId: "om_g1" }));
    expect(ok(await bridge.sendFromAgent(BLOCK, "答群里", "reply")).chatId).toBe("oc_group");
    expect(h.byProfile.alt!.cards.at(-1)!.replyTo).toBe("om_g1");
    expect(ok(await bridge.sendFromAgent(BLOCK, "公告", "notify")).chatId).toBe("oc_dm");
    await h.emitAs(ALT, inbound("私聊又问", { chatId: "oc_dm", messageId: "om_d1" }));
    expect(ok(await bridge.sendFromAgent(BLOCK, "答私聊", "reply")).chatId).toBe("oc_dm");
    expect(ok(await bridge.sendFromAgent(BLOCK, "群里问", "reply", [], "oc_group")).chatId).toBe("oc_group");
    clock.now += 31 * 60_000;
    expect(ok(await bridge.sendFromAgent(BLOCK, "太久没动静", "reply")).chatId).toBe("oc_dm");
    await bridge.stop();
  });

  test("a --to that is not a chat id of this tab is refused with the id list; nothing is sent", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [ALT]);
    twoChannels(db);
    const r = await bridge.sendFromAgent(BLOCK, "x", "reply", [], "Group");
    expect(r.ok).toBe(false);
    if (!r.ok) expect(r.reason).toContain("Group（oc_group）、私聊（主渠道）（oc_dm）");
    expect(h.byProfile.alt!.cards).toHaveLength(0);
    await bridge.stop();
  });

  test("several channels and no home: reply is refused with the fix, cards go to the newest channel with a log line", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [ALT]);
    seed(db, { profile: ALT, chat_id: "oc_group", block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    seed(db, { profile: ALT, chat_id: "oc_dm", block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    const r = await bridge.sendFromAgent(BLOCK, "x", "reply");
    expect(r.ok).toBe(false);
    if (!r.ok) expect(r.reason).toContain("还没设主渠道");
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.byProfile.alt!.cards.map((c) => c.chatId)).toEqual(["oc_dm"]);
    expect(h.logs.some((l) => l.includes("发到最新绑定的渠道 私聊"))).toBe(true);
    await bridge.stop();
  });

  test("inbound from one of several channels names the channel and the --to hint; a single-channel prefix is unchanged", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [ALT]);
    twoChannels(db);
    await h.emitAs(ALT, inbound("从群里来", { chatId: "oc_group", authorName: "Ada" }));
    await h.emitAs(ALT, inbound("从私聊来", { chatId: "oc_dm" }));
    expect(h.sent[0]).toMatch(
      /^【rex-lark 飞书投递·Ada·Group】（本终端绑了多个渠道：不带 --to 的 reply 回到最近一条消息的渠道，notify 发主渠道；--to <chat_id> 指定）（默认用 rex-lark reply 回复）从群里来$/,
    );
    expect(h.sent[1]).toMatch(/^【rex-lark 飞书投递·私聊】（本终端绑了多个渠道/);
    await bridge.stop();
    const single = await setup();
    await single.h.emit(inbound("只有一个渠道"));
    expect(single.h.sent[0]).toMatch(/^【rex-lark 飞书投递】（默认用 rex-lark reply 回复）只有一个渠道$/);
    await single.bridge.stop();
  });

  test("`home` said in a chat makes it the default; `bind --home` does the same on redemption", async () => {
    const { h, bridge, db, terminal } = await setup({}, {}, false, false, [ALT]);
    twoChannels(db);
    await h.emitAs(ALT, inbound("home", { chatId: "oc_group" }));
    expect(Home.get(db, ALT, BLOCK)).toBe("oc_group");
    expect(h.byProfile.alt!.texts.at(-1)).toContain("已把本群设为 tab（终端 dd86d2）的主渠道");
    expect(ok(await bridge.sendFromAgent(BLOCK, "x", "reply")).chatId).toBe("oc_group");
    await h.emitAs(ALT, inbound("unbind", { chatId: "oc_group" }));
    const req = await requestBind(db, terminal, BLOCK2, SESSION, ALT, 60_000, { home: true });
    await h.emitAs(ALT, inbound(`bind ${req.code}`, { chatId: "oc_group" }));
    expect(Home.get(db, ALT, BLOCK2)).toBe("oc_group");
    expect(h.byProfile.alt!.texts.at(-1)).toContain("并设为该终端的主渠道");
    expect(PendingBinds.list(db)).toEqual([]);
    await bridge.stop();
  });

  test("unbinding the home channel clears home; the remaining single channel becomes the default", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [ALT]);
    twoChannels(db);
    await h.emitAs(ALT, inbound("unbind", { chatId: "oc_dm" }));
    expect(Home.get(db, ALT, BLOCK)).toBeNull();
    expect(Bindings.listByBlock(db, BLOCK).map((b) => b.chat_id)).toEqual(["oc_group"]);
    expect(ok(await bridge.sendFromAgent(BLOCK, "x", "reply")).chatId).toBe("oc_group");
    await bridge.stop();
  });

  test("a closed tab releases every channel and tells each of them", async () => {
    const { h, bridge, db } = await setup({}, { notifyBlockClosed: true }, false, false, [ALT]);
    twoChannels(db);
    await bridge.handle({ type: "closed", sessionId: SESSION, blockId: BLOCK });
    expect(Bindings.listByBlock(db, BLOCK)).toEqual([]);
    expect(Home.get(db, ALT, BLOCK)).toBeNull();
    expect(h.byProfile.alt!.cards.map((c) => c.chatId).sort()).toEqual(["oc_dm", "oc_group"]);
    await bridge.stop();
  });
});

/** Timers a test fires by hand; each is cleared by its own handle, as a real one is. Firing moves the clock to the timer's time. */
function handTimers(clock: { now: number }) {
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

describe("Bridge channels: a tab with one channel behaves exactly as before", () => {
  test("inbound, reply, notify and status cards make no label lookup and keep the plain prefix", async () => {
    const { h, bridge, db } = await setup();
    expect(Bindings.listByBlock(db, BLOCK)).toHaveLength(1);
    await h.emit(inbound("hello"));
    const r = await bridge.sendFromAgent(BLOCK, "answer", "reply");
    expect(r).toMatchObject({ ok: true, chatId: CHAT, channel: CHAT });
    await bridge.sendFromAgent(BLOCK, "notice", "notify");
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.sent[0]).toBe("【rex-lark 飞书投递】（默认用 rex-lark reply 回复）hello");
    expect(h.labelLookups).toEqual([]);
    expect(h.posted.cards.map((c) => c.spec.title)).toEqual([undefined, "📢 通知", "⛔ blocked · permission"]);
    await bridge.stop();
  });

  test("the names the bridge learns for status are the bound chats' and nobody else's: an id is not a name, an unbound chat is forgotten", async () => {
    const { h, bridge } = await setup();
    bridge.warmChatLabels();
    await sleep(5);
    expect(bridge.chatLabels()).toEqual({}); // this harness's chat has no name: the id is not remembered as one
    h.chatLabels[CHAT] = "Group";
    bridge.warmChatLabels();
    expect(bridge.chatLabels()).toEqual({}); // asked for in the background
    await sleep(5);
    expect(bridge.chatLabels()).toEqual({ [`${DEFAULT_PROFILE}:${CHAT}`]: "Group" });
    await bridge.releaseChat(DEFAULT_PROFILE, CHAT);
    bridge.warmChatLabels();
    expect(bridge.chatLabels()).toEqual({});
    await bridge.stop();
  });

  test("with several channels, a label lookup that fails falls back to the chat id and addressing still works", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, ["alt"]);
    delete h.chatLabels.oc_group;
    seed(db, { profile: "alt", chat_id: "oc_group", block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    expect(await bridge.sendFromAgent(BLOCK, "x", "reply", [], "oc_group")).toMatchObject({ ok: true, channel: "oc_group" });
    expect(await bridge.sendFromAgent(BLOCK, "x", "reply", [], "Group")).toMatchObject({ ok: false });
    await bridge.stop();
  });
});

describe("Bridge shared chat (one group, two identities): a message that @-names one bot is that bot's alone", () => {
  test("@-naming the other identity's bot leaves this side alone; naming a user or nobody reaches both", async () => {
    const { h, bridge, db } = await setup({}, {}, true, false, [DEFAULT_PROFILE, "alt"]);
    h.botIds = { [DEFAULT_PROFILE]: "ou_rex", alt: "ou_alt" };
    await bridge.bindInbound();
    seed(db, { profile: "alt", chat_id: CHAT, block_id: BLOCK2, session_id: SESSION, path: CWD, label: "alt-tab" });
    await h.emit(inbound("@alt 查一下", { mentions: [{ openId: "ou_alt", name: "alt" }] }));
    await h.emitAs("alt", inbound("@alt 查一下", { mentions: [{ openId: "ou_alt", name: "alt" }], messageId: "om_2" }));
    await h.emit(inbound("@alt bind 7BNSN2", { mentions: [{ openId: "ou_alt", name: "alt" }], messageId: "om_3" }));
    expect(h.injected).toEqual([BLOCK2]);
    expect(h.logs.filter((l) => l.includes("@ 的是 alt"))).toHaveLength(2);
    await h.emit(inbound("@someone 看看这个", { mentions: [{ openId: "ou_user", name: "someone" }], messageId: "om_4" }));
    await h.emitAs("alt", inbound("@someone 看看这个", { mentions: [{ openId: "ou_user", name: "someone" }], messageId: "om_4" }));
    expect(h.injected.slice(1)).toEqual([BLOCK, BLOCK2]);
    expect(h.logs.filter((l) => l.includes("已忽略"))).toHaveLength(2);
    await bridge.stop();
  });
});

async function pump(stream: ReadableStream<Uint8Array>, frames: InboundFrame[], until: () => boolean, timeoutMs = 2000): Promise<void> {
  const reader = stream.getReader();
  const dec = new TextDecoder();
  const lines = createLineSplitter(64 * 1024);
  const deadline = Date.now() + timeoutMs;
  while (!until() && Date.now() < deadline) {
    const next = await Promise.race([reader.read(), Bun.sleep(deadline - Date.now()).then(() => null)]);
    if (!next || next.done) break;
    for (const line of lines.push(dec.decode(next.value, { stream: true }))) frames.push(JSON.parse(line) as InboundFrame);
  }
  reader.releaseLock();
}

describe("Bridge stream bindings: a process outside any tab serves a chat", () => {
  test("inbound waits for a listener, reaches it as frames (line breaks kept), reacts only when delivered live, and never types into a tab", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, [DEFAULT_PROFILE]);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, mode: "stream", label: "daemon" });
    await h.emit(inbound("第一行\n第二行", { messageId: "om_s1" }));
    expect(h.injected).toEqual([]);
    expect(h.posted.reactions).toEqual([]);
    expect(bridge.streamStatuses()).toEqual([expect.objectContaining({ chatId: CHAT, label: "daemon", listening: false, buffered: 1 })]);
    const res = bridge.attachListener(DEFAULT_PROFILE, [CHAT]);
    expect(res.status).toBe(200);
    const frames: InboundFrame[] = [];
    await pump((res as { stream: ReadableStream<Uint8Array> }).stream, frames, () => frames.length >= 2);
    expect(frames[0]).toMatchObject({ type: "hello", chatId: CHAT, buffered: 1 });
    expect(frames[1]).toMatchObject({ type: "message", messageId: "om_s1", text: "第一行\n第二行", resources: [] });
    await h.emit(inbound("live", { messageId: "om_s2" }));
    await pump((res as { stream: ReadableStream<Uint8Array> }).stream, frames, () => frames.length >= 3);
    expect(frames[2]).toMatchObject({ type: "message", messageId: "om_s2", text: "live" });
    expect(h.posted.reactions).toEqual([`${CHAT} om_s1 OK`, `${CHAT} om_s2 OK`]);
    expect(h.injected).toEqual([]);
    expect(h.labelLookups).toEqual([]);
    expect(bridge.attachListener(DEFAULT_PROFILE, [CHAT]).status).toBe(409);
    expect(bridge.attachListener(DEFAULT_PROFILE, ["oc_none"]).status).toBe(404);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: "oc_tab", block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    expect(bridge.attachListener(DEFAULT_PROFILE, [CHAT, "oc_tab"])).toMatchObject({ status: 400, message: expect.stringContaining("oc_tab") });
    await bridge.stop();
  });

  test("an attachment that fails to download is the one marked failed; the others keep their key, name and path", async () => {
    const { h, bridge, db } = await setup({}, {}, false);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, mode: "stream", label: "daemon" });
    h.fetchResources = async (_messageId, refs) => [{ path: "/tmp/inbox/om_s3-2-b.pdf", kind: "file", fileKey: refs[1]!.fileKey, fileName: refs[1]!.fileName }];
    await h.emit(
      inbound("两个附件", {
        messageId: "om_s3",
        resources: [
          { type: "image", fileKey: "img_a", fileName: "a.png" },
          { type: "file", fileKey: "file_b", fileName: "b.pdf" },
        ],
      }),
    );
    const res = bridge.attachListener(DEFAULT_PROFILE, [CHAT]);
    const frames: InboundFrame[] = [];
    await pump((res as { stream: ReadableStream<Uint8Array> }).stream, frames, () => frames.length >= 2);
    expect(frames[1]).toMatchObject({
      type: "message",
      messageId: "om_s3",
      resources: [
        { type: "image", fileKey: "img_a", fileName: "a.png", error: "下载失败" },
        { type: "file", fileKey: "file_b", fileName: "b.pdf", path: "/tmp/inbox/om_s3-2-b.pdf" },
      ],
    });
    await bridge.stop();
  });

  test("reply --chat sends as the binding's profile, nested under the latest frame, with a stream footer; unbind ends the listener", async () => {
    const { h, bridge, db } = await setup({}, {}, false, false, ["alt"]);
    seed(db, { profile: "alt", chat_id: CHAT, mode: "stream", label: "daemon" });
    const res = bridge.attachListener("alt", [CHAT]);
    const frames: InboundFrame[] = [];
    await h.emitAs("alt", inbound("问", { messageId: "om_q" }));
    await pump((res as { stream: ReadableStream<Uint8Array> }).stream, frames, () => frames.length >= 2);
    expect(await bridge.sendFromAgent({ profile: "alt", chatId: CHAT }, "答", "reply")).toMatchObject({ ok: true, chatId: CHAT, channel: "daemon" });
    const card = h.byProfile.alt!.cards.at(-1)!;
    expect(card.chatId).toBe(CHAT);
    expect(card.replyTo).toBe("om_q");
    expect(card.spec.footer).toContain("daemon");
    expect(card.spec.footer).toContain("stream-");
    expect(h.byProfile[DEFAULT_PROFILE]).toBeUndefined();
    expect(h.byProfile.alt!.unreacts).toEqual([`${CHAT} om_q OK`]);
    expect(await bridge.sendFromAgent({ profile: "alt", chatId: "oc_none" }, "x", "reply")).toMatchObject({ ok: false });
    expect(await bridge.sendFromAgent({ profile: DEFAULT_PROFILE, chatId: CHAT }, "x", "reply")).toMatchObject({
      ok: false,
      reason: expect.stringContaining("没有 chat"),
    });
    expect(await bridge.releaseChat("alt", CHAT)).toEqual({ ok: true, chatId: CHAT });
    await pump((res as { stream: ReadableStream<Uint8Array> }).stream, frames, () => frames.at(-1)?.type === "end");
    expect(frames.at(-1)).toMatchObject({ type: "end", chatId: CHAT, reason: "unbind" });
    expect(Bindings.byChat(db, "alt", CHAT)).toBeNull();
    await bridge.stop();
  });

  test("a code of the other mode is refused where a binding exists; home means nothing to a stream; a stream code redeems with the listen instructions", async () => {
    const { h, bridge, db } = await setup({}, {}, true, false, [DEFAULT_PROFILE]);
    PendingBinds.add(db, {
      code: "STRM01",
      profile: DEFAULT_PROFILE,
      mode: "stream",
      block_id: null,
      session_id: null,
      path: "",
      label: "daemon",
      expires_at: Date.now() + 60_000,
    });
    await h.emit(inbound("bind STRM01", { messageId: "om_c1" }));
    expect(h.posted.texts.at(-1)).toContain("本群已绑定为终端绑定");
    expect(PendingBinds.get(db, "STRM01")).not.toBeNull();
    const req = await requestBind(db, createRexTerminal(fakeCli(), { ...DEFAULT_CONFIG, log: () => {} }), BLOCK, SESSION);
    Bindings.remove(db, DEFAULT_PROFILE, CHAT);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, mode: "stream", label: "daemon" });
    await h.emit(inbound(`bind ${req.code}`, { messageId: "om_c2" }));
    expect(h.posted.texts.at(-1)).toContain("本群已绑定为 stream 绑定");
    await h.emit(inbound("home", { messageId: "om_c3" }));
    expect(h.posted.texts.at(-1)).toContain("stream 绑定只有一个渠道");
    await h.emit(inbound("status", { messageId: "om_c4" }));
    expect(h.posted.texts.at(-1)).toContain(`→ daemon：stream · 无监听者`);
    await h.emit(inbound("bind STRM01", { messageId: "om_c5" }));
    expect(h.posted.texts.at(-1)).toContain(`listen --chat ${CHAT}`);
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)).toMatchObject({ mode: "stream", label: "daemon" });
    expect(h.injected).toEqual([]);
    await bridge.stop();
  });

  test("status lists a stream binding with its listener state", async () => {
    const { bridge, db } = await setup({}, {}, false, false, [DEFAULT_PROFILE]);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, mode: "stream", label: "daemon" });
    const idle = localStatus(db, { credentials: "missing", streams: bridge.streamStatuses() });
    expect(idle).toContain(`${CHAT} → daemon：stream · 无监听者`);
    bridge.attachListener(DEFAULT_PROFILE, [CHAT]);
    expect(localStatus(db, { credentials: "missing", streams: bridge.streamStatuses() })).toContain(`${CHAT} → daemon：stream · 监听中`);
    await bridge.stop();
  });
});

describe("one tab, several chats", () => {
  test("the monitor line goes in once and the tab is resynced once, however many chats are bound to it", async () => {
    const probed: string[] = [];
    const status = fakeCli().programStatus;
    const { h, bridge, db } = await setup({ programStatus: async (b: string, s: string) => (probed.push(b), status(b, s)) });
    seed(db, { profile: DEFAULT_PROFILE, chat_id: "oc_two", block_id: BLOCK, session_id: SESSION, path: CWD, label: "rlb-bridge-test" });
    await bridge.handle({ type: "connected" });
    expect(probed).toEqual([BLOCK]);
    await h.emit(inbound("monitor on"));
    expect(h.sent).toHaveLength(1);
    expect(h.posted.texts.at(-1)).toContain("已通知 1 个终端");
    await bridge.stop();
  });

  test("a status that lands while a card is in flight is not overwritten by the card's own state; the log names the channel it went to", async () => {
    let hooked: Bridge | undefined;
    const { h, db, bridge } = await setup({}, {}, true, false, [DEFAULT_PROFILE], { now: CLOCK0 }, (t) => {
      const post = t.postCard;
      t.postCard = async (chatId, spec, replyTo) => {
        await hooked!.handle(status("working", "2026-11-25T10:00:03.000000+08:00")); // the user answers the dialog while the blocked card is being posted
        return post(chatId, spec, replyTo);
      };
      return t;
    });
    hooked = bridge;
    seed(db, { profile: DEFAULT_PROFILE, chat_id: "oc_two", block_id: BLOCK, session_id: SESSION, path: CWD, label: "rlb-bridge-test" });
    db.query("UPDATE bindings SET bound_at = bound_at + 1000 WHERE chat_id = 'oc_two'").run(); // the newest binding: what byBlock returns
    Home.set(db, DEFAULT_PROFILE, BLOCK, CHAT);
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(120);
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.chatId).toBe(CHAT);
    expect(BlockState.get(db, BLOCK)).toMatchObject({
      last_state: "working",
      last_status_at: "2026-11-25T10:00:03.000000+08:00",
      last_notified_at: "2026-11-25T10:00:00.000000+08:00",
    });
    expect(h.logs.join("\n")).toContain(`已发送 blocked → ${CHAT}`);
    await bridge.stop();
  });

  test("a code whose tab has already exited leaves the chat's binding and home on the other tab alone", async () => {
    let gone = false;
    const alive = fakeCli().inspectBlock;
    const { h, bridge, db, terminal } = await setup({ inspectBlock: async (b: string, s: string) => (gone && b === BLOCK2 ? null : alive(b, s)) });
    Home.set(db, DEFAULT_PROFILE, BLOCK, CHAT);
    const req = await requestBind(db, terminal, BLOCK2, SESSION);
    gone = true; // the tab exits between minting the code and the chat redeeming it
    await h.emit(inbound(`@rex-mini bind ${req.code}`));
    expect(h.posted.texts.at(-1)).toContain("发起 bind 的终端已经退出");
    expect(Bindings.byChat(db, DEFAULT_PROFILE, CHAT)?.block_id).toBe(BLOCK);
    expect(Home.get(db, DEFAULT_PROFILE, BLOCK)).toBe(CHAT);
    expect(PendingBinds.get(db, req.code)).toBeNull();
    await bridge.stop();
  });

  test("a label with markdown characters is escaped in the bind reply, as it is everywhere else", async () => {
    const { h, bridge, db } = await setup({}, {}, false);
    PendingBinds.add(db, {
      code: "AB2345",
      profile: DEFAULT_PROFILE,
      mode: "inject",
      block_id: BLOCK,
      session_id: SESSION,
      path: CWD,
      label: "a*b_c",
      expires_at: Date.now() + 60_000,
    });
    await h.emit(inbound("@rex-mini bind AB2345"));
    expect(h.posted.texts[0]).toContain("已绑定 a&#42;b&#95;c（终端 dd86d2）→ 本群");
    await bridge.stop();
  });

  test("a finished download asks for a sweep, and stopping the bridge stops the sweeper", async () => {
    const calls: string[] = [];
    const inbox = {
      trigger: () => void calls.push("trigger"),
      sweep: async () => {
        calls.push("sweep");
        return { expired: 0, evicted: 0 };
      },
      stop: () => void calls.push("stop"),
    };
    const { h, bridge } = await setup({}, {}, true, false, [DEFAULT_PROFILE], { now: CLOCK0 }, undefined, { inbox });
    h.fetchResources = async () => [{ path: "/tmp/inbox/om_a-1-a.png", kind: "image", fileKey: "img_a" }];
    await h.emit(inbound("see the picture", { messageId: "om_a", resources: [{ type: "image", fileKey: "img_a" }] }));
    await sleep(60);
    expect(calls).toEqual(["trigger"]);
    await bridge.stop();
    expect(calls).toEqual(["trigger", "stop"]);
  });
});

describe("Bridge injection and the event stream", () => {
  test("a status event for the tab, arriving while its injection waits for the Enter to land, is the answer: no second Enter", async () => {
    let afterEnter: () => void = () => undefined;
    let typed: string[] = [];
    const { h, bridge } = await setup({
      send: async (_blockId: string, _sessionId: string, text: string) => {
        typed.push(text);
        h.sent.push(text);
      },
      sendKey: async (blockId: string, sessionId: string, key: string) => {
        h.keys.push(key);
        await afterEnter();
      },
      capture: async () => `❯ ${typed.at(-1) ?? ""}`, // as far as the screen is concerned the draft never leaves
    });
    afterEnter = () => void bridge.handle(status("working", "2026-11-25T10:02:00.000000+08:00"));
    await h.emit(inbound("hello"));
    await sleep(200);
    expect(h.sent).toEqual(["【rex-lark 飞书投递】（默认用 rex-lark reply 回复）hello"]);
    expect(h.keys).toEqual(["enter"]);
    await bridge.stop();
  });
});

describe("Bridge: a released binding is forgotten", () => {
  test("releasing a binding forgets the message a reply would have nested under", async () => {
    const { h, bridge, db } = await setup();
    await h.emit(inbound("hello", { messageId: "om_old" }));
    await sleep(20);
    await bridge.sendFromAgent(BLOCK, "unanswered so far", "notify"); // a notice does not consume the reply target
    expect(h.posted.cards.at(-1)?.replyTo).toBeUndefined();
    await bridge.releaseChat(DEFAULT_PROFILE, CHAT);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "tab" });
    await bridge.sendFromAgent(BLOCK, "later", "reply");
    expect(h.posted.cards.at(-1)?.replyTo).toBeUndefined(); // the binding that would have answered that message is gone
    await bridge.stop();
  });
});

describe("Bridge watchdog", () => {
  test("three looks in a row without the default identity's connection stop the bridge; a secondary identity alone never does; a good look starts the count over", async () => {
    const clock = { now: CLOCK0 };
    const { timers, queue, fire } = handTimers(clock);
    const fatal: string[] = [];
    const down = new Set<string>();
    const health = (profile: string): TransportHealth => ({ connected: !down.has(profile), reconnects: 0 });
    const { h, bridge } = await setup(
      {},
      {},
      true,
      false,
      [DEFAULT_PROFILE, "alt", "plain"],
      clock,
      (t, profile) => (profile === "plain" ? t : { ...t, health: () => health(profile) }),
      { timers, onFatal: (reason) => void fatal.push(reason) },
    );
    expect(queue).toHaveLength(1);
    await fire();
    expect(fatal).toEqual([]);
    down.add("alt");
    for (let i = 0; i < 5; i++) await fire();
    expect(fatal).toEqual([]); // rex is up: the bridge stays
    expect(h.logs.filter((l) => l.startsWith(`飞书连接（alt）`))).toHaveLength(3); // said on each of the first three looks, then not on every one
    down.delete("alt");
    await fire(); // a good look starts the count over
    down.add(DEFAULT_PROFILE);
    await fire();
    await fire();
    expect(fatal).toEqual([]);
    expect(h.logs.at(-1)).toBe(`飞书连接（${DEFAULT_PROFILE}）未就绪，第 2 次检查`);
    await fire();
    expect(fatal).toEqual([`飞书连接（${DEFAULT_PROFILE}）连续 3 次检查未就绪，退出交由 launchd 拉起`]);
    await fire();
    expect(fatal).toHaveLength(1); // said once, not on every look after
    expect(bridge.transportHealth()).toEqual({ rex: { connected: false, reconnects: 0 }, alt: { connected: true, reconnects: 0 } }); // plain has no connection of its own
    expect(h.logs.join("\n")).not.toContain("看门狗检查失败");
    await bridge.stop();
    expect(queue).toHaveLength(0);
  });

  test("a connection still missing is spoken of every quarter of an hour after the third look", async () => {
    const clock = { now: CLOCK0 };
    const { timers, fire } = handTimers(clock);
    const { h, bridge } = await setup(
      {},
      {},
      true,
      false,
      [DEFAULT_PROFILE, "alt"],
      clock,
      (t, profile) => (profile === "alt" ? { ...t, health: () => ({ connected: false, reconnects: 0 }) } : t),
      { timers },
    );
    for (let i = 0; i < 17; i++) await fire();
    expect(h.logs.filter((l) => l.startsWith("飞书连接（alt）")).map((l) => l.slice(-7))).toEqual(["第 1 次检查", "第 2 次检查", "第 3 次检查"]);
    await fire();
    expect(h.logs.filter((l) => l.startsWith("飞书连接（alt）")).at(-1)).toMatch(/第 18 次检查/);
    await bridge.stop();
  });

  test("without a default identity to vouch for the bridge, every connection that is reported missing for three looks is the bridge's end", async () => {
    const clock = { now: CLOCK0 };
    const { timers, fire } = handTimers(clock);
    const fatal: string[] = [];
    await setup(
      {},
      {},
      true,
      false,
      [DEFAULT_PROFILE, "alt"],
      clock,
      (t, profile) => (profile === "alt" ? { ...t, health: () => ({ connected: false, reconnects: 0 }) } : t),
      {
        timers,
        onFatal: (reason) => void fatal.push(reason),
      },
    );
    await fire();
    await fire();
    expect(fatal).toEqual([]);
    await fire();
    expect(fatal).toEqual(["飞书连接（alt）连续 3 次检查未就绪，退出交由 launchd 拉起"]);
  });

  test("a look that comes back more than two minutes late means the Mac slept: the bound tabs are reconciled", async () => {
    const clock = { now: CLOCK0 };
    const { timers, queue, fire } = handTimers(clock);
    const reconciled: string[] = [];
    const { h, bridge } = await setup(
      { programStatus: async (blockId: string) => (reconciled.push(blockId), { records: [] }) },
      {},
      true,
      false,
      [DEFAULT_PROFILE],
      clock,
      undefined,
      { timers },
    );
    const logs = h.logs;
    expect(reconciled).toEqual([]); // the watchdog itself does not reconcile on its first look
    await fire();
    expect(reconciled).toEqual([]);
    await fire(0, 11 * 60_000); // the laptop's lid was closed across twelve looks
    expect(reconciled).toEqual([BLOCK]);
    expect(logs.join("\n")).toContain("时钟跳了 720 秒");
    await bridge.stop();
    expect(queue).toHaveLength(0);
  });

  test("the rex event stream's coming and going is on record for status", async () => {
    const { bridge } = await setup();
    expect(bridge.rexEventsConnected()).toBe(false);
    await bridge.handle({ type: "connected" });
    expect(bridge.rexEventsConnected()).toBe(true);
    await bridge.handle({ type: "disconnected" });
    expect(bridge.rexEventsConnected()).toBe(false);
    await bridge.stop();
  });
});

describe("Bridge outbox", () => {
  test("a blocked card Feishu could not take is kept and sent on the next round, and the state is marked notified only then", async () => {
    const clock = { now: CLOCK0 };
    const { timers, queue, fire } = handTimers(clock);
    let refuseNext = true;
    const { h, bridge, db } = await setup(
      {},
      {},
      true,
      false,
      [DEFAULT_PROFILE],
      clock,
      (t) => ({
        ...t,
        postCard: async (...args: Parameters<Transport["postCard"]>) => {
          if (refuseNext) {
            refuseNext = false;
            throw new Error("发消息：503 system busy");
          }
          return t.postCard(...args);
        },
      }),
      { timers },
    );
    await bridge.handle(status("blocked", "2026-11-25T10:00:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toEqual([]);
    expect(h.logs.join("\n")).toContain("blocked 卡片未发出，已排队补发：发消息：503 system busy");
    const kept = Outbox.due(db, clock.now);
    expect(kept).toHaveLength(1);
    expect(kept[0]).toMatchObject({ profile: DEFAULT_PROFILE, chatId: CHAT, blockId: BLOCK, updatedAt: "2026-11-25T10:00:00.000000+08:00" });
    expect(kept[0]!.spec.title).toContain("⛔ blocked");
    expect(BlockState.get(db, BLOCK)?.last_notified_at).toBeNull();
    expect(queue).toHaveLength(2); // the watchdog's look, and the round that will try the card again
    await fire(1); // fifteen seconds later
    expect(h.posted.cards).toHaveLength(1);
    expect(h.posted.cards[0]!.spec.title).toContain("⛔ blocked");
    expect(h.logs.at(-1)).toMatch(/^已发送 blocked → .*（补发）/);
    expect(Outbox.pending(db)).toBe(0);
    expect(BlockState.get(db, BLOCK)?.last_notified_at).toBe("2026-11-25T10:00:00.000000+08:00");
    expect(queue).toHaveLength(1); // nothing left to try: no round is armed
    await bridge.stop();
    expect(queue).toHaveLength(0);
  });

  test("cards kept by an earlier run get their round on the next start: one Feishu refuses again waits for the round after; one that outlived its half hour is given up with a log line", async () => {
    const clock = { now: CLOCK0 };
    const { timers, queue, fire } = handTimers(clock);
    const { h, bridge, db } = await setup({}, {}, true, false, [DEFAULT_PROFILE], clock, undefined, { timers });
    await bridge.stop(); // the earlier run
    queue.length = 0;
    const kept = (paragraphs: string[], log: string, at: number) =>
      void Outbox.add(
        db,
        { profile: DEFAULT_PROFILE, chatId: CHAT, spec: { paragraphs }, log, blockId: BLOCK, updatedAt: "2026-11-25T10:00:00.000000+08:00" },
        at,
      );
    kept(["kept first"], "已发送 blocked → first", clock.now);
    kept(["kept second"], "已发送 blocked → second", clock.now);
    kept(["too old"], "已发送 blocked → old", clock.now - OUTBOX_LIFETIME_MS - 1);
    const t = recordingTransport(h, DEFAULT_PROFILE);
    let refuseNext = true;
    const again = new Bridge({
      db,
      config: { ...DEFAULT_CONFIG, hostLabel: "rlb-test-host" },
      cli: fakeCli(),
      transports: new Map([
        [
          DEFAULT_PROFILE,
          {
            ...t,
            postCard: async (...args: Parameters<Transport["postCard"]>) => {
              if (refuseNext) {
                refuseNext = false;
                throw new Error("still down");
              }
              return t.postCard(...args);
            },
          },
        ],
      ]),
      log: (m) => void h.logs.push(m),
      now: () => clock.now,
      timers,
    });
    expect(queue).toHaveLength(2); // the watchdog's look, and the round the cards kept by the earlier run asked for
    await fire(1);
    expect(h.posted.cards.map((c) => c.spec.paragraphs)).toEqual([["kept second"]]); // the round's very first try is the one Feishu refuses
    expect(h.logs.join("\n")).toContain("已发送 blocked → second（补发）");
    expect(h.logs.join("\n")).toContain("补发未成功（第 1 次）：still down");
    expect(h.logs.join("\n")).toContain("已放弃补发：超过 30 分钟的卡片 1 张");
    expect(Outbox.pending(db)).toBe(1);
    expect(Outbox.due(db, clock.now + 1)).toEqual([]); // the refused one is not due again before its quarter of an hour
    expect(queue).toHaveLength(2);
    await fire(1);
    expect(h.posted.cards.map((c) => c.spec.paragraphs)).toEqual([["kept second"], ["kept first"]]);
    expect(Outbox.pending(db)).toBe(0);
    expect(queue).toHaveLength(1);
    await again.stop();
    expect(queue).toHaveLength(0);
  });

  test("a Done card Feishu could not take is not kept: a Done arriving an hour late is noise", async () => {
    const { h, bridge, db } = await setup({}, {}, true, true, [DEFAULT_PROFILE], { now: CLOCK0 }, (t) => ({
      ...t,
      postCard: async () => Promise.reject(new Error("Feishu is down")),
    }));
    await bridge.handle(status("done", "2026-11-25T10:04:00.000000+08:00"));
    await sleep(90);
    expect(h.posted.cards).toEqual([]);
    expect(h.logs.join("\n")).toContain("Feishu is down");
    expect(Outbox.pending(db)).toBe(0);
    await bridge.stop();
  });

  test("stopping the bridge cancels the round that was waiting; the cards stay for the next start", async () => {
    const clock = { now: CLOCK0 };
    const { timers, queue } = handTimers(clock);
    const { bridge, db } = await setup({}, {}, true, false, [DEFAULT_PROFILE], clock, undefined, { timers });
    Outbox.add(db, { profile: DEFAULT_PROFILE, chatId: CHAT, spec: { paragraphs: ["waiting"] }, log: "已发送 blocked → waiting" }, clock.now);
    bridge.armOutbox();
    expect(queue).toHaveLength(2);
    await bridge.stop();
    expect(queue).toHaveLength(0);
    expect(Outbox.pending(db)).toBe(1);
  });
});

describe("Bridge: asking Rex five things at a time, and remembering a tab's name", () => {
  test("monitor on tells every bound tab, five at a time, and reports them in the order they are bound", async () => {
    const chats = Array.from({ length: 8 }, (_, i) => `oc_m${i}`);
    const blocks = Array.from({ length: 8 }, (_, i) => `block:m${i}`);
    let inFlight = 0;
    let peak = 0;
    const { db, bridge } = await setup(
      {
        inspectBlock: async (blockId: string, sessionId: string) => {
          inFlight++;
          peak = Math.max(peak, inFlight);
          await Bun.sleep(12);
          inFlight--;
          return blockId === "block:m5"
            ? null
            : { session_id: sessionId, block: { block_id: blockId, label: `tab ${blockId.slice(-2)}`, flavor: "t", window_id: "w" } };
        },
      },
      {},
      false,
    );
    chats.forEach((chat, i) => seed(db, { profile: DEFAULT_PROFILE, chat_id: chat, block_id: blocks[i]!, session_id: SESSION, path: CWD, label: `tab-${i}` }));
    const r = await bridge.broadcastMonitor();
    expect(r.skipped).toHaveLength(1); // the closed one
    expect(r.skipped[0]).toMatch(/^tab-5（.+）：已关闭$/);
    expect(r.delivered.map((d) => d.match(/^tab-(\d)/)?.[1])).toEqual(["0", "1", "2", "3", "4", "6", "7"]);
    expect(peak).toBe(5);
    await bridge.stop();
  }, 30_000);

  test("a tab's label is asked of Rex once for ten minutes of cards; a closed tab's exit card still has it, and the memory goes with the tab", async () => {
    const clock = { now: CLOCK0 };
    let inspections = 0;
    const alive = fakeCli().inspectBlock;
    const { h, bridge, db } = await setup(
      { inspectBlock: async (b: string, s: string) => (inspections++, alive(b, s)) },
      {},
      true,
      false,
      [DEFAULT_PROFILE],
      clock,
    );
    await bridge.sendFromAgent(BLOCK, "one", "reply");
    await bridge.sendFromAgent(BLOCK, "two", "reply");
    expect(h.posted.cards).toHaveLength(2);
    expect(inspections).toBe(1);
    clock.now += 11 * 60_000;
    await bridge.sendFromAgent(BLOCK, "three", "reply");
    expect(inspections).toBe(2);
    await bridge.handle({ type: "closed", sessionId: SESSION, blockId: BLOCK });
    expect(h.posted.cards.at(-1)?.spec.footer).toContain("shell"); // the exit card, from memory
    expect(inspections).toBe(2);
    seed(db, { profile: DEFAULT_PROFILE, chat_id: CHAT, block_id: BLOCK, session_id: SESSION, path: CWD, label: "again" });
    await bridge.sendFromAgent(BLOCK, "four", "reply");
    expect(inspections).toBe(3);
    await bridge.stop();
  });

  test("reconciling the bound tabs asks five of them at a time", async () => {
    const chats = Array.from({ length: 7 }, (_, i) => `oc_r${i}`);
    let inFlight = 0;
    let peak = 0;
    const { db, bridge } = await setup(
      {
        programStatus: async () => {
          inFlight++;
          peak = Math.max(peak, inFlight);
          await Bun.sleep(10);
          inFlight--;
          return { records: [] };
        },
      },
      {},
      false,
    );
    chats.forEach((chat, i) =>
      seed(db, { profile: DEFAULT_PROFILE, chat_id: chat, block_id: `block:r${i}`, session_id: SESSION, path: CWD, label: `tab-${i}` }),
    );
    await bridge.handle({ type: "connected" });
    expect(peak).toBe(5);
    await bridge.stop();
  }, 30_000);
});
