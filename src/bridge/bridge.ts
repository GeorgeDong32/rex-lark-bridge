import { existsSync } from "node:fs";
import { basename } from "node:path";
import type { Database } from "bun:sqlite";
import type { Config } from "../config.ts";
import type { ProgramState, ThreadRow } from "../types.ts";
import { BlockState, DEFAULT_CHAT_KEY, Kv, Routes, Threads } from "../db.ts";
import { shortId } from "../rex-bin.ts";
import { cleanCapture, formatTime, rootRecord, truncateTail } from "./capture-clean.ts";
import { rootPost, statusCard } from "./cards.ts";
import {
  matchRoute,
  matchWorkspaceName,
  normalizeInboundText,
  normalizePath,
  parseCommand,
  threadId,
  workspaceRoot,
  type CommandName,
} from "./commands.ts";
import { createNotifyQueue, type NotifyQueue, type StatusEvent } from "./notify-queue.ts";
import { collectResyncStatuses } from "./rex-watcher.ts";
import type { RexCli } from "./rex-cli.ts";
import type { WatchEvent } from "./rex-events.ts";
import { describeStatus } from "./status.ts";
import type { InboundMessage, Transport } from "./transport.ts";

export interface BridgeDeps {
  db: Database;
  config: Config;
  cli: RexCli;
  transport: Transport;
  log: (msg: string) => void;
}

export type InjectResult = { ok: true } | { ok: false; reason: string };

const USAGE =
  "用法：@机器人 bind <目录名|路径>（把本群绑到目录）· default（设为兜底群）· unbind <目录名|路径|default> · status（查看绑定）";

export class Bridge {
  private queue: NotifyQueue;
  private chains = new Map<string, Promise<void>>();
  private sessionLabels = new Map<string, string>();

  constructor(private deps: BridgeDeps) {
    this.queue = createNotifyQueue(deps.config.debounceMs, (ev) => this.deliver(ev), deps.log);
  }

  /** Wire the transport's inbound handlers. Call once before `start`. */
  bindInbound(): void {
    this.deps.transport.onMention((m) => this.onInbound(m));
    this.deps.transport.onSubscribedMessage((m) => this.onInbound(m));
  }

  async handle(ev: WatchEvent): Promise<void> {
    switch (ev.type) {
      case "connected":
        await this.resync();
        await this.resubscribeAll();
        return;
      case "status":
        return this.handleStatus(ev.sessionId, ev.blockId, ev.record.state, ev.record, ev.reason);
      case "removed":
        BlockState.upsert(this.deps.db, { blockId: ev.blockId, sessionId: ev.sessionId, lastState: null, lastStatusAt: null });
        this.queue.cancelBlocked(ev.blockId);
        return;
      case "closed":
        return this.handleClosed(ev.blockId);
    }
  }

  private async handleStatus(
    sessionId: string,
    blockId: string,
    state: string,
    record: { kind?: string; app?: string; msg?: string; updated_at: string },
    reason: string,
  ): Promise<void> {
    const { db, config, log } = this.deps;
    const prev = BlockState.get(db, blockId);
    BlockState.upsert(db, { blockId, sessionId, lastState: state, lastStatusAt: record.updated_at });
    const notifiable = config.notifyStates.includes(state as ProgramState);
    // A resync is a snapshot of "what needs attention now"; a lingering `done` is not worth a card.
    if (reason === "resync" && state === "done") return;
    if (notifiable && prev?.last_notified_at && Date.parse(prev.last_notified_at) >= Date.parse(record.updated_at)) {
      log(`[${shortId(blockId)}] ${state} 已通知过（${reason}），跳过`);
      return;
    }
    // Every state goes through the queue: working / idle cancel a pending blocked, the rest replaces it.
    this.queue.push({
      sessionId,
      blockId,
      state: state as ProgramState,
      kind: record.kind,
      app: record.app,
      msg: record.msg,
      updatedAt: record.updated_at,
      reason,
    });
  }

  private async handleClosed(blockId: string): Promise<void> {
    const { db, config, log } = this.deps;
    this.queue.drop(blockId);
    const threads = Threads.listForBlock(db, blockId);
    Threads.deleteAll(db, blockId);
    BlockState.delete(db, blockId);
    if (config.notifyBlockClosed) {
      for (const t of threads) {
        void this.deps.transport
          .postText(threadId(t.chat_id, t.root_message_id), "终端已退出")
          .catch((err: unknown) => log(`通知线程关闭失败: ${err instanceof Error ? err.message : String(err)}`));
      }
    }
  }

  async resync(): Promise<void> {
    const events = await collectResyncStatuses(this.deps.cli, this.deps.log);
    for (const e of events) {
      await this.handleStatus(e.sessionId, e.blockId, e.state, { kind: e.kind, app: e.app, msg: e.msg, updated_at: e.updatedAt }, "resync");
    }
    this.deps.log(`对账完成：${events.length} 个窗格有状态记录`);
  }

  async resubscribeAll(): Promise<void> {
    for (const t of Threads.list(this.deps.db)) {
      try {
        await this.deps.transport.resubscribe(threadId(t.chat_id, t.root_message_id));
      } catch (err) {
        this.deps.log(`重新订阅 ${t.root_message_id} 失败: ${err instanceof Error ? err.message : String(err)}`);
      }
    }
  }

  private async cwdOf(blockId: string, sessionId: string): Promise<string | null> {
    const p = await this.deps.cli.blockProcess(blockId, sessionId);
    return p.foreground?.cwd ?? p.child?.cwd ?? p.ancestors?.at(-1)?.cwd ?? null;
  }

  private routeFor(cwd: string, blockId: string): { chatId: string; workspace: string } | null {
    const { db } = this.deps;
    const route = matchRoute(Routes.list(db), cwd);
    if (route) return { chatId: route.chat_id, workspace: route.label ?? basename(route.path) };
    const def = Kv.get(db, DEFAULT_CHAT_KEY);
    if (def) return { chatId: def, workspace: basename(cwd) || cwd };
    this.deps.log(`[${shortId(blockId)}] ${cwd} 未绑定且无兜底群，丢弃`);
    return null;
  }

  private async sessionLabel(sessionId: string): Promise<string> {
    const cached = this.sessionLabels.get(sessionId);
    if (cached) return cached;
    const { sessions } = await this.deps.cli.listSessions().catch(() => ({ sessions: [] }));
    const label = sessions.find((s) => s.session_id === sessionId)?.label ?? shortId(sessionId);
    this.sessionLabels.set(sessionId, label);
    return label;
  }

  private async ensureThread(ev: StatusEvent, chatId: string, workspace: string): Promise<ThreadRow | null> {
    const { db, cli, config, transport } = this.deps;
    const existing = Threads.get(db, ev.blockId, chatId);
    if (existing) return existing;
    const info = await cli.inspectBlock(ev.blockId, ev.sessionId).catch(() => null);
    const blockLabel = info?.block.label ?? "";
    const sessionLabel = await this.sessionLabel(ev.sessionId);
    const { rootMessageId } = await transport.postRoot(
      chatId,
      rootPost({ workspace, blockLabel, blockId: shortId(ev.blockId), sessionLabel, hostLabel: config.hostLabel }),
    );
    const row: ThreadRow = {
      block_id: ev.blockId,
      session_id: ev.sessionId,
      block_label: blockLabel,
      chat_id: chatId,
      root_message_id: rootMessageId,
      updated_at: Date.now(),
    };
    Threads.upsert(db, row);
    return row;
  }

  private async deliver(ev: StatusEvent): Promise<void> {
    const { cli, db, config, transport, log } = this.deps;
    const cwd = await this.cwdOf(ev.blockId, ev.sessionId).catch((err: unknown) => {
      log(`[${shortId(ev.blockId)}] 取 cwd 失败: ${err instanceof Error ? err.message : String(err)}`);
      return null;
    });
    if (!cwd) return;
    const target = this.routeFor(cwd, ev.blockId);
    if (!target) return;
    const thread = await this.ensureThread(ev, target.chatId, target.workspace);
    if (!thread) return;
    const raw = await cli.capture(ev.blockId, ev.sessionId).catch((err: unknown) => {
      log(`[${shortId(ev.blockId)}] capture 失败: ${err instanceof Error ? err.message : String(err)}`);
      return "";
    });
    const tail = truncateTail(cleanCapture(raw), config);
    const spec = statusCard({
      state: ev.state,
      kind: ev.kind,
      app: ev.app,
      msg: ev.msg,
      workspace: target.workspace,
      blockLabel: thread.block_label ?? "",
      blockId: shortId(ev.blockId),
      tail: tail.lines,
      omitted: tail.omitted,
      hostLabel: config.hostLabel,
      time: formatTime(ev.updatedAt),
    });
    await transport.postCard(threadId(thread.chat_id, thread.root_message_id), spec);
    log(`已发送 ${ev.state} → ${thread.chat_id}/${thread.root_message_id}（${shortId(ev.blockId)}，${ev.reason}）`);
    BlockState.upsert(db, {
      blockId: ev.blockId,
      sessionId: ev.sessionId,
      lastState: ev.state,
      lastStatusAt: ev.updatedAt,
      lastNotifiedAt: ev.updatedAt,
    });
  }

  // ---- inbound ----

  private async onInbound(msg: InboundMessage): Promise<void> {
    const { log } = this.deps;
    try {
      if (msg.authorIsMe) return;
      const cmd = msg.isMention ? parseCommand(msg.text) : null;
      if (cmd) return await this.runCommand(cmd.name, cmd.arg, msg);
      const row = Threads.findByRoot(this.deps.db, msg.chatId, msg.rootId);
      if (!row) return;
      const text = normalizeInboundText(msg.text);
      if (!text) return;
      const result = await this.injectText(row.block_id, row.session_id, text);
      if (result.ok) await this.deps.transport.react(msg.threadId, msg.messageId, "OK");
      else await this.deps.transport.postText(msg.threadId, `注入失败：${result.reason}`);
    } catch (err) {
      log(`处理入站消息失败: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  private async runCommand(name: CommandName, arg: string, msg: InboundMessage): Promise<void> {
    const { db, transport } = this.deps;
    const reply = (text: string) => transport.postText(msg.threadId, text);
    switch (name) {
      case "help":
        return reply(USAGE);
      case "default":
        Kv.set(db, DEFAULT_CHAT_KEY, msg.chatId);
        return reply("✅ 本群已设为兜底群：未绑定目录的窗格状态都发到这里");
      case "bind": {
        if (!arg) return reply(USAGE);
        if (arg.includes("/") || arg.startsWith("~")) {
          const path = normalizePath(arg);
          if (!existsSync(path)) return reply(`目录不存在：${arg}`);
          Routes.add(db, { path, chatId: msg.chatId, label: basename(path) });
          return reply(`✅ 已绑定 ${path} → 本群`);
        }
        const hits = matchWorkspaceName(arg, await this.liveWorkspaceRoots());
        if (hits.length === 1) {
          Routes.add(db, { path: hits[0]!, chatId: msg.chatId, label: basename(hits[0]!) });
          return reply(`✅ 已绑定 ${hits[0]} → 本群`);
        }
        if (!hits.length) return reply(`Rex 当前没有窗格运行在「${arg}」下。可以直接给路径：bind ~/Coding/${arg}`);
        return reply(`「${arg}」有多个候选，请带更长的路径后缀重发：\n${hits.map((h) => `- ${h}`).join("\n")}`);
      }
      case "unbind": {
        if (arg === "default") return reply(Kv.delete(db, DEFAULT_CHAT_KEY) ? "已清除兜底群" : "没有设置兜底群");
        const routes = Routes.list(db);
        const exact = routes.find((r) => r.path === normalizePath(arg));
        const targets = exact ? [exact] : matchWorkspaceName(arg, routes.map((r) => r.path)).map((p) => ({ path: p }));
        if (!targets.length) return reply(`没有绑定「${arg}」`);
        for (const t of targets) Routes.remove(db, t.path);
        return reply(`已解绑 ${targets.map((t) => t.path).join(", ")}`);
      }
      case "status":
        return reply(describeStatus(db, { credentials: "ok" }));
    }
  }

  /** Git roots of every live terminal block, for resolving `bind <name>`. */
  private async liveWorkspaceRoots(): Promise<string[]> {
    const { cli } = this.deps;
    const roots = new Set<string>();
    const { sessions } = await cli.listSessions();
    for (const s of sessions) {
      const { blocks } = await cli.listBlocks(s.session_id).catch(() => ({ blocks: [] }));
      await Promise.all(
        blocks
          .filter((b) => b.flavor.startsWith("com.superlogical.terminal"))
          .map(async (b) => {
            try {
              const cwd = await this.cwdOf(b.block_id, s.session_id);
              if (cwd) roots.add(workspaceRoot(cwd));
            } catch {
              // a block that cannot answer `process` has no cwd to offer
            }
          }),
      );
    }
    return [...roots];
  }

  /** Run `fn` after everything already queued for this block. */
  private serialize<T>(blockId: string, fn: () => Promise<T>): Promise<T> {
    const prev = this.chains.get(blockId) ?? Promise.resolve();
    const run = prev.then(fn, fn);
    this.chains.set(
      blockId,
      run.then(
        () => undefined,
        () => undefined,
      ),
    );
    return run;
  }

  /**
   * Text + Enter only when the process that reported the 7501 root record is still the foreground
   * process, so a reply never lands in a bare shell after the agent has exited.
   */
  injectText(blockId: string, sessionId: string, text: string): Promise<InjectResult> {
    return this.serialize(blockId, async () => {
      const { cli, db } = this.deps;
      const info = await cli.inspectBlock(blockId, sessionId);
      if (!info) {
        Threads.deleteAll(db, blockId);
        BlockState.delete(db, blockId);
        return { ok: false, reason: "终端已退出" };
      }
      const [status, proc] = await Promise.all([cli.programStatus(blockId, sessionId), cli.blockProcess(blockId, sessionId)]);
      const root = rootRecord(status.records);
      const fg = proc.foreground;
      if (!root?.owner?.pid || !fg || root.owner.pid !== fg.pid) {
        return { ok: false, reason: "agent 已退出，未注入" };
      }
      await cli.send(blockId, sessionId, text);
      await cli.sendKey(blockId, sessionId, "enter");
      return { ok: true };
    });
  }

  async stop(): Promise<void> {
    await this.queue.dispose();
  }
}
