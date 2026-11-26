import { basename } from "node:path";
import type { Database } from "bun:sqlite";
import type { Config } from "../config.ts";
import type { ProgramState, ThreadRow } from "../types.ts";
import { Bindings, BlockState, PendingBinds, Threads } from "../db.ts";
import { shortId } from "../rex-bin.ts";
import { cleanCapture, formatTime, rootRecord, truncateTail } from "./capture-clean.ts";
import { rootPost, statusCard, agentMessageCard } from "./cards.ts";
import { newBindCode, normalizeCode, normalizeInboundText, parseCommand, threadId, workspaceRoot, type CommandName } from "./commands.ts";
import { createNotifyQueue, type NotifyQueue, type StatusEvent } from "./notify-queue.ts";
import { resyncBound } from "./rex-watcher.ts";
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

export const BIND_TTL_MS = 10 * 60 * 1000;

const USAGE = "用法：在目标终端里运行 `rex-lark bind` 拿到 bind id，再在这里发 `@机器人 bind <id>`；`unbind` 解除本群绑定；`status` 查看绑定";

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
    if (!Bindings.byBlock(db, blockId)) return;
    const prev = BlockState.get(db, blockId);
    BlockState.upsert(db, { blockId, sessionId, lastState: state, lastStatusAt: record.updated_at });
    // A resync is a snapshot of "what needs attention now"; a lingering `done` is not worth a card.
    if (reason === "resync" && state === "done") return;
    const notifiable = config.notifyStates.includes(state as ProgramState);
    if (!notifiable) {
      // Any later state means the question was answered or the agent moved on: no stale blocked card.
      this.queue.cancelBlocked(blockId);
      return;
    }
    if (prev?.last_notified_at && Date.parse(prev.last_notified_at) >= Date.parse(record.updated_at)) {
      log(`[${shortId(blockId)}] ${state} 已通知过（${reason}），跳过`);
      return;
    }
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
    const binding = Bindings.byBlock(db, blockId);
    if (binding) Bindings.remove(db, binding.chat_id);
    if (config.notifyBlockClosed) {
      for (const t of threads) {
        void this.deps.transport
          .postText(threadId(t.chat_id, t.root_message_id), "终端已退出，绑定已解除")
          .catch((err: unknown) => log(`通知线程关闭失败: ${err instanceof Error ? err.message : String(err)}`));
      }
    }
  }

  async resync(): Promise<void> {
    const events = await resyncBound(
      this.deps.cli,
      Bindings.list(this.deps.db).map((b) => ({ blockId: b.block_id, sessionId: b.session_id })),
      this.deps.log,
    );
    for (const e of events) {
      await this.handleStatus(e.sessionId, e.blockId, e.state, { kind: e.kind, app: e.app, msg: e.msg, updated_at: e.updatedAt }, "resync");
    }
    this.deps.log(`对账完成：${events.length} 个绑定窗格有状态记录`);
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

  private async sessionLabel(sessionId: string): Promise<string> {
    const cached = this.sessionLabels.get(sessionId);
    if (cached) return cached;
    const { sessions } = await this.deps.cli.listSessions().catch(() => ({ sessions: [] }));
    const label = sessions.find((s) => s.session_id === sessionId)?.label ?? shortId(sessionId);
    this.sessionLabels.set(sessionId, label);
    return label;
  }

  /**
   * `rex-lark bind`: mint a one-time code for this block. The chat that redeems it becomes bound to
   * exactly this block, which is what makes "deliver to the designated tab" unambiguous.
   */
  async createBindRequest(blockId: string, sessionId: string, ttlMs = BIND_TTL_MS): Promise<{ code: string; path: string; label: string; expiresAt: number }> {
    const { db, cli } = this.deps;
    const info = await cli.inspectBlock(blockId, sessionId);
    if (!info) throw new Error(`窗格 ${blockId} 不存在`);
    const cwd = (await this.cwdOf(blockId, sessionId)) ?? info.block.label ?? "/";
    const path = workspaceRoot(cwd);
    const label = basename(path) || path;
    PendingBinds.purgeExpired(db);
    const code = newBindCode();
    const expiresAt = Date.now() + ttlMs;
    PendingBinds.add(db, { code, block_id: blockId, session_id: sessionId, path, label, expires_at: expiresAt });
    return { code, path, label, expiresAt };
  }

  private async ensureThread(blockId: string, sessionId: string, binding: { chat_id: string; label: string | null; path: string }): Promise<ThreadRow | null> {
    const { db, cli, config, transport } = this.deps;
    const existing = Threads.get(db, blockId, binding.chat_id);
    if (existing) return existing;
    const info = await cli.inspectBlock(blockId, sessionId).catch(() => null);
    const blockLabel = info?.block.label ?? "";
    const sessionLabel = await this.sessionLabel(sessionId);
    const workspace = binding.label ?? basename(binding.path);
    const { rootMessageId } = await transport.postRoot(
      binding.chat_id,
      rootPost({ workspace, blockLabel, blockId: shortId(blockId), sessionLabel, hostLabel: config.hostLabel }),
    );
    const row: ThreadRow = {
      block_id: blockId,
      session_id: sessionId,
      block_label: blockLabel,
      chat_id: binding.chat_id,
      root_message_id: rootMessageId,
      updated_at: Date.now(),
    };
    Threads.upsert(db, row);
    return row;
  }

  /** `rex-lark reply` / `rex-lark notify`: the agent's own words, posted into its bound group's thread. */
  async sendFromAgent(blockId: string, text: string, kind: "reply" | "notify"): Promise<{ ok: true; threadId: string } | { ok: false; reason: string }> {
    const { db, config, transport } = this.deps;
    const binding = Bindings.byBlock(db, blockId);
    if (!binding) return { ok: false, reason: "当前终端没有绑定飞书群，先运行 rex-lark bind 并在群里 @机器人 bind <id>" };
    if (!text.trim()) return { ok: false, reason: "文本为空" };
    const thread = await this.ensureThread(blockId, binding.session_id, binding);
    if (!thread) return { ok: false, reason: "线程创建失败" };
    const tid = threadId(thread.chat_id, thread.root_message_id);
    await transport.postCard(
      tid,
      agentMessageCard({
        kind,
        text,
        workspace: binding.label ?? basename(binding.path),
        blockLabel: thread.block_label ?? "",
        blockId: shortId(blockId),
        hostLabel: config.hostLabel,
        time: formatTime(new Date().toISOString()),
      }),
    );
    this.deps.log(`agent ${kind} → ${tid}（${shortId(blockId)}）`);
    return { ok: true, threadId: tid };
  }

  private async deliver(ev: StatusEvent): Promise<void> {
    const { cli, db, config, transport, log } = this.deps;
    const binding = Bindings.byBlock(db, ev.blockId);
    if (!binding) return;
    const thread = await this.ensureThread(ev.blockId, ev.sessionId, binding);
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
      workspace: binding.label ?? basename(binding.path),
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
    const { db, log } = this.deps;
    try {
      if (msg.authorIsMe) return;
      const cmd = msg.isMention ? parseCommand(msg.text) : null;
      if (cmd) return await this.runCommand(cmd.name, cmd.arg, msg);
      // Only an explicit @mention is injected; chat chatter in the group must never reach the agent.
      if (!msg.isMention) return;
      const binding = Bindings.byChat(db, msg.chatId);
      if (!binding) return;
      const text = normalizeInboundText(msg.text);
      if (!text) return;
      // The prefix tells the agent the human is on a phone and cannot see the terminal.
      const p = this.deps.config.inboundPrefix;
      const tagged = msg.authorName ? `${p.slice(0, -1)}·${msg.authorName}${p.slice(-1)} ${text}` : `${p} ${text}`;
      const result = await this.injectText(binding.block_id, binding.session_id, tagged);
      if (!result.ok && result.reason === "终端已退出") {
        // The closed event was missed (bridge was down); stop routing this group to a dead tab.
        Bindings.remove(db, msg.chatId);
        Threads.deleteAll(db, binding.block_id);
      }
      if (result.ok) await this.deps.transport.react(msg.threadId, msg.messageId, "OK");
      else await this.deps.transport.postText(msg.threadId, `注入失败：${result.reason}`);
    } catch (err) {
      log(`处理入站消息失败: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  private async runCommand(name: CommandName, arg: string, msg: InboundMessage): Promise<void> {
    const { db, cli, transport } = this.deps;
    const reply = (text: string) => transport.postText(msg.threadId, text);
    switch (name) {
      case "help":
        return reply(USAGE);
      case "bind": {
        const code = normalizeCode(arg);
        PendingBinds.purgeExpired(db);
        const pending = code ? PendingBinds.get(db, code) : null;
        if (!pending) return reply(`bind id「${arg}」无效或已过期（10 分钟）。请在目标终端里重新运行 rex-lark bind。`);
        if (!(await cli.inspectBlock(pending.block_id, pending.session_id).catch(() => null))) {
          PendingBinds.remove(db, code);
          return reply("发起 bind 的终端已经退出，请换一个终端重新运行 rex-lark bind。");
        }
        const prev = Bindings.byChat(db, msg.chatId);
        if (prev && prev.block_id !== pending.block_id) Threads.delete(db, prev.block_id, msg.chatId);
        Bindings.add(db, {
          chat_id: msg.chatId,
          block_id: pending.block_id,
          session_id: pending.session_id,
          path: pending.path,
          label: pending.label,
        });
        PendingBinds.remove(db, code);
        return reply(
          `✅ 已绑定 ${pending.label}（终端 ${shortId(pending.block_id)}）→ 本群。\n` +
            "这个终端的 agent 状态会发在这里；在群里 @机器人 回复文字即可注入到它。",
        );
      }
      case "unbind": {
        const prev = Bindings.byChat(db, msg.chatId);
        if (!prev) return reply("本群没有绑定。");
        Bindings.remove(db, msg.chatId);
        Threads.delete(db, prev.block_id, msg.chatId);
        return reply(`已解除 ${prev.label}（终端 ${shortId(prev.block_id)}）的绑定。`);
      }
      case "status":
        return reply(describeStatus(db, { credentials: "ok" }));
    }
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
