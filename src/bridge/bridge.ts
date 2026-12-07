import { basename } from "node:path";
import type { Database } from "bun:sqlite";
import type { Config } from "../config.ts";
import type { ProgramState } from "../types.ts";
import { Bindings, BlockState, Monitor, Outbox, OUTBOX_LIFETIME_MS, PendingBinds } from "../db.ts";
import type { Binding, InjectBinding, StreamBinding } from "../types.ts";
import { shortId } from "../rex-bin.ts";
import { cleanCapture, escapeLarkMarkdown, formatTime, redactCodes, rootRecord, truncateTail } from "./capture-clean.ts";
import { agentMessageCard, noticeCard, statusCard, type CardSpec } from "./cards.ts";
import { normalizeCode, normalizeInboundText, parseCommand, stripControlChars, stripLeadingMention, type CommandName } from "./commands.ts";
import { createStreamRegistry, type InboundFrame, type StreamRegistry, type StreamResource } from "./stream.ts";
import { classifyUpload, type UploadMeta } from "./lark-upload.ts";
import { createNotifyQueue, type NotifyQueue, type StatusEvent } from "./notify-queue.ts";
import { MAX_AGENT_FILES, type SendResponse } from "./protocol.ts";
import { createRexTerminal, type InjectResult, type RexTerminal } from "./rex-terminal.ts";
import { createTurns, type DoneSkip, type Turns } from "./turn.ts";
import { resyncBound } from "./rex-watcher.ts";
import { mapLimit } from "./concurrency.ts";
import { REX_CONCURRENCY } from "./rex-cli.ts";
import type { RexCli } from "./rex-cli.ts";
import type { WatchEvent } from "./rex-events.ts";
import type { FetchedResource, ResourceRef } from "./lark-resources.ts";
import { chatStatus } from "./status.ts";
import { Home, LABEL_TIMEOUT_MS, pickChannel, withinMs, type Channel } from "./channels.ts";
import { backgroundTimers, type InboxSweeper, type Timers } from "./inbox.ts";
import type { TransportHealth, InboundMessage, Transport } from "./transport.ts";
import { DEFAULT_PROFILE } from "../profiles.ts";
import type { StreamStatus } from "./protocol.ts";

export interface BridgeDeps {
  db: Database;
  config: Config;
  cli: RexCli;
  /** One transport per profile (bot identity). Inbound arrives tagged with its profile; outbound goes out through the binding's profile. */
  transports: Map<string, Transport>;
  log: (msg: string) => void;
  /** The inbox's one sweeper, told after each download and stopped with the bridge. */
  inbox?: InboxSweeper;
  timers?: Timers;
  /** Called when the watchdog gives up on a Feishu connection; the bridge is expected to exit and be started again. */
  onFatal?: (reason: string) => void;
  now?: () => number;
}

/** How often the watchdog looks at the Feishu connections and at the clock. */
export const WATCHDOG_INTERVAL_MS = 60_000;
/** A look that comes back this much later than its interval means the machine slept in between. */
export const SLEEP_JUMP_MS = 120_000;
/** Looks in a row without a connection before the watchdog gives up on it. */
export const WATCHDOG_FATAL_CHECKS = 3;
/** After the third look, a connection still missing is spoken of every this many looks. */
export const WATCHDOG_REPEAT_EVERY = 15;
/** How often a card Feishu could not take is tried again, while there is one. */
export const OUTBOX_RETRY_MS = 15_000;
/** How long a tab's name as Rex showed it is trusted: it is on every card, and Rex is asked once. */
export const TAB_LABEL_TTL_MS = 10 * 60_000;

export type { InjectResult } from "./rex-terminal.ts";

/** `rex-lark reply` nests under the group's last message if it is this recent; otherwise top-level. */
export const REPLY_TARGET_TTL_MS = 30 * 60 * 1000;
/** Reaction that marks a Feishu message as delivered to the terminal; removed once the agent answers. */
const DELIVERED_REACTION = "OK";

const USAGE =
  "用法：在目标终端里运行 `rex-lark bind` 拿到 bind id，再在这里发 `bind <id>`；`unbind` 解除绑定；`home` 把本群设为该终端的主渠道（rex-lark reply 不带 --to 时发到这里）；`monitor on|off` 本机所有终端本地发起的轮次结束是否也发 ✅ Done；`status` 查看绑定";

export class Bridge {
  private queue: NotifyQueue;
  private terminal: RexTerminal;
  private lastInbound = new Map<string, { messageId: string; replyTo?: string; at: number }>();
  private turns: Turns;
  private streams: StreamRegistry = createStreamRegistry();
  private now: () => number;
  private downChecks = new Map<string, number>();
  private givenUp = new Set<string>();
  private lastLookAt: number | null = null;
  private rexEventsUp = false;
  private tabNames = new Map<string, { label: string; at: number }>();
  private watchdog: unknown;
  private outboxTimer: unknown | undefined;
  /** open id → profile of every bot this bridge serves, so a message naming another of them can be left to it. */
  private bots = new Map<string, string>();

  constructor(private deps: BridgeDeps) {
    this.queue = createNotifyQueue(deps.config.debounceMs, deps.config.blockedHoldMs, (ev) => this.deliver(ev), deps.log);
    this.terminal = createRexTerminal(deps.cli, { submitDelayMs: deps.config.submitDelayMs, submitVerifyMs: deps.config.submitVerifyMs, log: deps.log });
    this.turns = createTurns(deps.config);
    this.now = deps.now ?? (() => Date.now());
    const timers = deps.timers ?? backgroundTimers;
    this.watchdog = timers.set(() => void this.look(), WATCHDOG_INTERVAL_MS);
    if (Outbox.pending(deps.db) > 0) this.armOutbox(); // cards kept by an earlier run
  }

  /** Wire every transport's inbound handler and learn each bot's open id. Call once before `start`. */
  async bindInbound(): Promise<void> {
    for (const [profile, transport] of this.deps.transports) {
      transport.onMessage((m) => this.onInbound(profile, m));
      const id = await transport.botOpenId?.().catch(() => undefined);
      if (id) this.bots.set(id, profile);
    }
  }

  async handle(ev: WatchEvent): Promise<void> {
    switch (ev.type) {
      case "connected":
        this.rexEventsUp = true;
        await this.resync();
        return;
      case "disconnected":
        this.rexEventsUp = false;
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
    this.terminal.notifyState(blockId, state);
    if (!Bindings.byBlock(db, blockId)) return;
    const prev = BlockState.get(db, blockId);
    if (state === "working" && prev?.last_state !== "working") this.turns.started(blockId);
    BlockState.upsert(db, { blockId, sessionId, lastState: state, lastStatusAt: record.updated_at });
    if (state !== "blocked") this.queue.cancelBlocked(blockId);
    if (reason === "resync" && state === "done") return;
    if (!config.notifyStates.includes(state as ProgramState)) return;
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
    BlockState.delete(db, blockId);
    const binding = Bindings.byBlock(db, blockId);
    const channels = binding ? Bindings.listByBlock(db, blockId) : [];
    for (const b of channels) await this.releaseBinding(b);
    const transport = binding ? this.deps.transports.get(binding.profile) : undefined;
    if (binding && transport && config.notifyBlockClosed) {
      const spec = noticeCard({
        emoji: "👋",
        text: "终端已退出，绑定已解除",
        workspace: binding.label ?? basename(binding.path),
        blockLabel: await this.tabName(blockId, binding.session_id),
        blockId: shortId(blockId),
        hostLabel: config.hostLabel,
        time: formatTime(new Date().toISOString()),
      });
      this.tabNames.delete(blockId);
      for (const c of channels) {
        void transport.postCard(c.chat_id, spec).catch((err: unknown) => log(`通知终端关闭失败: ${err instanceof Error ? err.message : String(err)}`));
      }
    }
  }

  private latestInboundChannel(profile: string, channels: Channel[]): string | undefined {
    let latest: { chatId: string; at: number } | null = null;
    for (const c of channels) {
      const hit = this.lastInbound.get(`${profile}:${c.chatId}`);
      if (hit && (!latest || hit.at > latest.at)) latest = { chatId: c.chatId, at: hit.at };
    }
    return latest && this.now() - latest.at < REPLY_TARGET_TTL_MS ? latest.chatId : undefined;
  }

  private async channelsOf(binding: InjectBinding): Promise<{ channels: Channel[]; home: string | null }> {
    const transport = this.deps.transports.get(binding.profile);
    const home = Home.get(this.deps.db, binding.profile, binding.block_id);
    const rows = Bindings.listByBlock(this.deps.db, binding.block_id);
    const label = async (chatId: string): Promise<string> => {
      if (rows.length === 1 || !transport?.chatLabel) return chatId;
      return withinMs(
        transport.chatLabel(chatId).catch(() => chatId),
        LABEL_TIMEOUT_MS,
        chatId,
      );
    };
    const channels = await Promise.all(
      rows.map(async (b): Promise<Channel> => ({ chatId: b.chat_id, label: await label(b.chat_id), home: b.chat_id === home })),
    );
    return { channels, home };
  }

  /** Every bound tab once, however many chats are bound to it. */
  private boundTabs(): InjectBinding[] {
    return [
      ...new Map(
        Bindings.list(this.deps.db)
          .filter((b): b is InjectBinding => b.mode === "inject")
          .map((b) => [b.block_id, b]),
      ).values(),
    ];
  }

  /**
   * One look, every minute. A clock that jumped means the machine slept: the bound tabs are reconciled, and the
   * long connection finds its own way back (the official client notices its pings going unanswered). A connection
   * still missing after `WATCHDOG_FATAL_CHECKS` looks is one nobody is reconnecting. The default identity's is the
   * bridge's end; a secondary identity's only when every connection is missing, as at start a secondary identity
   * that fails to connect is served without. The bridge is told to exit, and launchd starts it again.
   */
  private async look(): Promise<void> {
    if (this.watchdog === undefined) return;
    try {
      const now = this.now();
      if (this.lastLookAt !== null && now - this.lastLookAt > WATCHDOG_INTERVAL_MS + SLEEP_JUMP_MS) {
        this.deps.log(`时钟跳了 ${Math.round((now - this.lastLookAt) / 1000)} 秒，按休眠唤醒处理：对账绑定终端`);
        void this.resync();
      }
      this.lastLookAt = now;
      const reporting = [...this.deps.transports].filter(([, transport]) => transport.health).map(([profile]) => profile);
      for (const [profile, transport] of this.deps.transports) {
        if (!transport.health) continue;
        if (transport.health().connected) {
          this.downChecks.delete(profile);
          continue;
        }
        const checks = (this.downChecks.get(profile) ?? 0) + 1;
        this.downChecks.set(profile, checks);
        if (checks <= WATCHDOG_FATAL_CHECKS || (checks - WATCHDOG_FATAL_CHECKS) % WATCHDOG_REPEAT_EVERY === 0) {
          this.deps.log(`飞书连接（${profile}）未就绪，第 ${checks} 次检查`);
        }
      }
      // The default identity is the bridge; a secondary one is given up on only when nothing is left connected.
      const allDown = reporting.length > 0 && reporting.every((profile) => this.downChecks.has(profile));
      for (const [profile, checks] of this.downChecks) {
        if (checks < WATCHDOG_FATAL_CHECKS || this.givenUp.has(profile) || (profile !== DEFAULT_PROFILE && !allDown)) continue;
        this.givenUp.add(profile);
        this.deps.onFatal?.(`飞书连接（${profile}）连续 ${checks} 次检查未就绪，退出交由 launchd 拉起`);
      }
    } catch (err) {
      this.deps.log(`看门狗检查失败: ${err instanceof Error ? err.message : String(err)}`);
    }
    if (this.watchdog !== undefined) this.watchdog = (this.deps.timers ?? backgroundTimers).set(() => void this.look(), WATCHDOG_INTERVAL_MS);
  }

  /** Each transport's connection, by profile; a transport without a connection of its own is left out. */
  transportHealth(): Record<string, TransportHealth> {
    const out: Record<string, TransportHealth> = {};
    for (const [profile, transport] of this.deps.transports) if (transport.health) out[profile] = transport.health();
    return out;
  }

  /** Whether the Rex event stream is up, as its last coming or going said. */
  rexEventsConnected(): boolean {
    return this.rexEventsUp;
  }

  async resync(): Promise<void> {
    const events = await resyncBound(
      this.deps.cli,
      this.boundTabs().map((b) => ({ blockId: b.block_id, sessionId: b.session_id })),
      this.deps.log,
    );
    for (const e of events) {
      await this.handleStatus(e.sessionId, e.blockId, e.state, { kind: e.kind, app: e.app, msg: e.msg, updated_at: e.updatedAt }, "resync");
    }
    this.deps.log(`对账完成：${events.length} 个绑定终端有状态记录`);
  }

  private async deliver(ev: StatusEvent): Promise<void> {
    const { db, config, log } = this.deps;
    const binding = Bindings.byBlock(db, ev.blockId);
    if (!binding) return;
    const transport = this.deps.transports.get(binding.profile);
    if (!transport) {
      log(`[${shortId(ev.blockId)}] profile ${binding.profile} 未连接，${ev.state} 未发送`);
      return;
    }
    const { channels, home } = await this.channelsOf(binding);
    const picked = pickChannel(channels, undefined, home);
    const target = "channel" in picked ? picked.channel : channels.at(-1)!;
    if (!("channel" in picked)) log(`[${shortId(ev.blockId)}] ${picked.error}；${ev.state} 发到最新绑定的渠道 ${target.label}`);
    const workspace = binding.label ?? basename(binding.path);
    const card = async (): Promise<{ spec: CardSpec; log: string } | { verdict: DoneSkip }> => {
      if (ev.state !== "done") {
        const raw = await this.terminal.screen(ev.blockId, ev.sessionId);
        const codes = PendingBinds.list(db).map((p) => p.code);
        const tail = truncateTail(cleanCapture(redactCodes(raw, codes)), config);
        return {
          spec: statusCard({
            state: ev.state,
            kind: ev.kind,
            app: ev.app,
            msg: ev.msg === undefined ? undefined : redactCodes(ev.msg, codes),
            workspace,
            blockLabel: await this.tabName(ev.blockId, ev.sessionId),
            blockId: shortId(ev.blockId),
            tail: tail.lines,
            omitted: tail.omitted,
            hostLabel: config.hostLabel,
            time: formatTime(ev.updatedAt),
          }),
          log: `已发送 ${ev.state} → ${target.chatId}（${shortId(ev.blockId)}，${ev.reason}）`,
        };
      }
      const verdict = this.turns.finished(ev.blockId, Monitor.get(db));
      if (!verdict.send) return { verdict };
      return {
        spec: noticeCard({
          emoji: "✅",
          text: "Done",
          workspace,
          blockLabel: await this.tabName(ev.blockId, ev.sessionId),
          blockId: shortId(ev.blockId),
          hostLabel: config.hostLabel,
          time: formatTime(ev.updatedAt),
        }),
        log: `已发送 done → ${target.chatId}（${shortId(ev.blockId)}，${ev.reason}）`,
      };
    };
    const outcome = await card();
    if ("verdict" in outcome) return log(`[${shortId(ev.blockId)}] ${outcome.verdict.reason}`);
    try {
      await transport.postCard(target.chatId, outcome.spec);
    } catch (err) {
      if (ev.state === "done") throw err; // a Done arriving late is noise, not news
      Outbox.add(
        db,
        { profile: binding.profile, chatId: target.chatId, spec: outcome.spec, log: outcome.log, blockId: ev.blockId, updatedAt: ev.updatedAt },
        this.now(),
      );
      this.armOutbox();
      log(`[${shortId(ev.blockId)}] ${ev.state} 卡片未发出，已排队补发：${err instanceof Error ? err.message : String(err)}`);
      return;
    }
    log(outcome.log);
    BlockState.markNotified(db, ev.blockId, ev.updatedAt);
  }

  /** Try what Feishu could not take a round from now; only while something waits. */
  armOutbox(): void {
    if (this.outboxTimer !== undefined) return;
    this.outboxTimer = (this.deps.timers ?? backgroundTimers).set(() => void this.flushOutbox(), OUTBOX_RETRY_MS);
  }

  private async flushOutbox(): Promise<void> {
    this.outboxTimer = undefined;
    const { db, log } = this.deps;
    const now = this.now();
    const dropped = Outbox.dropExpired(db, now);
    if (dropped > 0) log(`已放弃补发：超过 ${Math.round(OUTBOX_LIFETIME_MS / 60_000)} 分钟的卡片 ${dropped} 张`);
    for (const item of Outbox.due(db, now)) {
      const transport = this.deps.transports.get(item.profile);
      try {
        if (!transport) throw new Error(`profile ${item.profile} 未连接`);
        await transport.postCard(item.chatId, item.spec);
      } catch (err) {
        Outbox.failed(db, item.id, this.now() + OUTBOX_RETRY_MS);
        log(`补发未成功（第 ${item.attempts + 1} 次）：${err instanceof Error ? err.message : String(err)}`);
        continue;
      }
      Outbox.remove(db, item.id);
      if (item.blockId && item.updatedAt) BlockState.markNotified(db, item.blockId, item.updatedAt);
      log(`${item.log}（补发）`);
    }
    if (Outbox.pending(db) > 0) this.armOutbox();
  }

  /**
   * `rex-lark reply|notify [--file]`: the text goes out as the usual card (top-level when files follow,
   * so they stay adjacent), then each file as an image / file message. Files that cannot be sent are
   * reported per file; the call fails only when nothing went out.
   */
  async sendFromAgent(
    target: string | { profile: string; chatId: string },
    text: string,
    kind: "reply" | "notify",
    files: string[] = [],
    to?: string,
  ): Promise<SendResponse> {
    const { db, config } = this.deps;
    const binding = typeof target === "string" ? Bindings.byBlock(db, target) : Bindings.byChat(db, target.profile, target.chatId);
    if (!binding) {
      return {
        ok: false,
        reason:
          typeof target === "string"
            ? "当前终端没有绑定飞书群，先运行 rex-lark bind 并在群里 bind <id>"
            : `profile ${target.profile} 下没有 chat ${target.chatId} 的绑定`,
      };
    }
    const transport = this.deps.transports.get(binding.profile);
    if (!transport) return { ok: false, reason: `绑定的 profile ${binding.profile} 未连接（bridge 启动时该身份失败或未配置）` };
    const blockId = binding.mode === "inject" ? binding.block_id : shortId(binding.chat_id);
    const { channels, home } =
      binding.mode === "stream"
        ? { channels: [{ chatId: binding.chat_id, label: binding.label ?? binding.chat_id, home: true }], home: binding.chat_id as string | null }
        : await this.channelsOf(binding);
    const answerTo = kind === "reply" && !to ? this.latestInboundChannel(binding.profile, channels) : undefined;
    const picked = pickChannel(channels, to ?? answerTo, home);
    if (!("channel" in picked)) return { ok: false, reason: picked.error };
    const chatId = picked.channel.chatId;
    const trimmed = text.trim();
    if (!trimmed && files.length === 0) return { ok: false, reason: "文本为空（或用 --file <路径>）" };
    const result = { sent: [] as string[], failed: [] as string[] };
    const valid: { path: string; meta: UploadMeta }[] = [];
    for (const f of files.slice(0, MAX_AGENT_FILES)) {
      try {
        valid.push({ path: f, meta: classifyUpload(f) });
      } catch (err) {
        result.failed.push(`${f}：${err instanceof Error ? err.message : String(err)}`);
      }
    }
    if (files.length > MAX_AGENT_FILES) result.failed.push(`一次最多 ${MAX_AGENT_FILES} 个文件，多出的 ${files.length - MAX_AGENT_FILES} 个未发`);
    if (trimmed) {
      const target = kind === "reply" && valid.length === 0 ? this.lastInbound.get(`${binding.profile}:${chatId}`) : undefined;
      const replyTo = target && this.now() - target.at < REPLY_TARGET_TTL_MS ? target.messageId : undefined;
      await transport.postCard(
        chatId,
        agentMessageCard({
          kind,
          text: trimmed,
          workspace: binding.label ?? basename(binding.path),
          blockLabel: binding.mode === "stream" ? "stream" : await this.tabName(blockId, binding.session_id),
          blockId: shortId(blockId),
          hostLabel: config.hostLabel,
          time: formatTime(new Date().toISOString()),
        }),
        replyTo,
      );
      if (binding.mode === "inject") this.turns.agentPosted(blockId);
      this.deps.log(`agent ${kind} → ${binding.profile}/${picked.channel.label}${replyTo ? ` 回复 ${replyTo}` : ""}（${shortId(blockId)}）`);
      if (replyTo && target) {
        await transport.removeReact(chatId, target.messageId, DELIVERED_REACTION).catch(() => undefined);
        this.lastInbound.delete(`${binding.profile}:${chatId}`);
      }
    }
    if (valid.length) {
      if (!transport.postFile) {
        result.failed.push(...valid.map((f) => `${f}：当前 transport 不支持发文件`));
      } else {
        for (const f of valid) {
          try {
            const meta = await transport.postFile(chatId, f.path, f.meta);
            result.sent.push(meta.name);
          } catch (err) {
            result.failed.push(`${f.path}：${err instanceof Error ? err.message : String(err)}`);
          }
        }
        if (binding.mode === "inject") this.turns.agentPosted(blockId);
        this.deps.log(`agent files → ${chatId}：成功 ${result.sent.length}，失败 ${result.failed.length}（${shortId(blockId)}）`);
      }
    }
    if (!trimmed && result.sent.length === 0) return { ok: false, reason: result.failed.join("；") || "没有可发的内容" };
    return { ok: true, chatId, channel: picked.channel.label, files: result };
  }

  private async onInbound(profile: string, msg: InboundMessage): Promise<void> {
    const { db, log } = this.deps;
    const transport = this.deps.transports.get(profile);
    if (!transport) return;
    try {
      if (msg.authorIsMe) return;
      const addressedTo = msg.mentions?.map((m) => (m.openId ? this.bots.get(m.openId) : undefined)).find((p) => p !== undefined && p !== profile);
      if (addressedTo) {
        log(`来自 ${msg.chatId} 的消息 @ 的是 ${addressedTo}，不是 ${profile}：已忽略`);
        return;
      }
      const cmd = parseCommand(msg.text);
      if (cmd) {
        if (cmd.name === "bind" || cmd.name === "help" || Bindings.byChat(db, profile, msg.chatId))
          return await this.runCommand(profile, cmd.name, cmd.arg, msg);
        return await transport.postText(msg.chatId, "本群未绑定：这里只接受 bind <id>（先在该终端运行 rex-lark bind）。", msg.replyTo);
      }
      const binding = Bindings.byChat(db, profile, msg.chatId);
      if (!binding) {
        log(
          `来自未绑定的会话 ${msg.chatId}（profile ${profile}，${msg.authorName ?? "unknown"}）：${normalizeInboundText(msg.text).slice(0, 60)} —— 已忽略，在该终端 rex-lark bind --profile ${profile} 后发 bind <id>`,
        );
        return;
      }
      if (binding.mode === "stream") return this.onStreamInbound(profile, binding, msg, transport);
      const refs = msg.resources ?? [];
      const text = normalizeInboundText(msg.text);
      if (!text && !refs.length) return;
      this.lastInbound.set(`${profile}:${msg.chatId}`, { messageId: msg.messageId, replyTo: msg.replyTo, at: this.now() });
      const files = await this.fetchFiles(profile, msg, refs);
      const body = text || (files.length ? `发了 ${files.length} 个附件` : "发了附件，但没能下载");
      const withFiles = files.length ? `${body}（附件 ${files.length} 个：${files.map((f) => f.path).join(" ")}，用 read 查看）` : body;
      const several = Bindings.listByBlock(db, binding.block_id).length > 1;
      const channel = several
        ? await withinMs(transport.chatLabel?.(msg.chatId).catch(() => msg.chatId) ?? Promise.resolve(msg.chatId), LABEL_TIMEOUT_MS, msg.chatId)
        : undefined;
      const result = await this.injectText(binding.block_id, binding.session_id, this.renderInbound(msg.authorName, withFiles, channel));
      if (result.ok) {
        await transport.react(msg.chatId, msg.messageId, DELIVERED_REACTION);
      } else {
        await transport.postText(msg.chatId, `注入失败：${result.reason}`, msg.replyTo);
        if (result.gone) for (const b of Bindings.listByBlock(db, binding.block_id)) await this.releaseBinding(b);
      }
    } catch (err) {
      log(`处理入站消息失败: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  private async onStreamInbound(profile: string, binding: StreamBinding, msg: InboundMessage, transport: Transport): Promise<void> {
    const refs = msg.resources ?? [];
    const text = stripControlChars(stripLeadingMention(msg.text)).trim();
    if (!text && !refs.length) return;
    this.lastInbound.set(`${profile}:${msg.chatId}`, { messageId: msg.messageId, replyTo: msg.replyTo, at: this.now() });
    const files = await this.fetchFiles(profile, msg, refs);
    const resources: StreamResource[] = refs.map((ref) => {
      const i = files.findIndex((f) => f.fileKey === ref.fileKey);
      if (i === -1) return { type: ref.type, fileKey: ref.fileKey, fileName: ref.fileName, error: "下载失败" };
      const f = files.splice(i, 1)[0]!;
      return { type: f.kind, fileKey: f.fileKey, fileName: f.fileName, path: f.path };
    });
    const live = this.streams.push(profile, msg.chatId, {
      messageId: msg.messageId,
      replyTo: msg.replyTo,
      text,
      authorName: msg.authorName,
      resources,
      at: this.now(),
    });
    this.deps.log(`入站 → ${profile}/${binding.label ?? msg.chatId}（stream，${live ? "已推送" : "缓存"}）`);
    if (live) await transport.react(msg.chatId, msg.messageId, DELIVERED_REACTION);
  }

  private async fetchFiles(profile: string, msg: InboundMessage, refs: ResourceRef[]): Promise<FetchedResource[]> {
    const transport = this.deps.transports.get(profile);
    if (!refs.length || !transport?.fetchResources) return [];
    try {
      return (await transport.fetchResources(msg.messageId, refs)) ?? [];
    } catch (err) {
      this.deps.log(`附件下载失败: ${err instanceof Error ? err.message : String(err)}`);
      return [];
    } finally {
      this.deps.inbox?.trigger();
    }
  }

  /** One line: the prefix says who/where it came from, the template tells the agent how to answer. */
  private renderInbound(authorName: string | undefined, text: string, channel?: string): string {
    const p = this.deps.config.inboundPrefix;
    const parts = [authorName, channel].filter(Boolean);
    const prefix = parts.length ? `${p.slice(0, -1)}${parts.map((x) => `·${x}`).join("")}${p.slice(-1)}` : p;
    const hint = channel ? "（本终端绑了多个渠道：不带 --to 的 reply 回到最近一条消息的渠道，notify 发主渠道；--to <chat_id> 指定）" : "";
    return this.deps.config.inboundTemplate.replace("{prefix}", () => prefix + hint).replace("{text}", () => text);
  }

  private async runCommand(profile: string, name: CommandName, arg: string, msg: InboundMessage): Promise<void> {
    const { db, cli } = this.deps;
    const transport = this.deps.transports.get(profile)!;
    const reply = (text: string) => transport.postText(msg.chatId, text, msg.replyTo);
    switch (name) {
      case "help":
        return reply(USAGE);
      case "bind": {
        const code = normalizeCode(arg);
        PendingBinds.purgeExpired(db);
        const pending = code ? PendingBinds.get(db, code) : null;
        if (!pending) return reply(`bind id「${escapeLarkMarkdown(arg.slice(0, 32))}」无效或已过期（10 分钟）。请在目标终端里重新运行 rex-lark bind。`);
        const wantsHome = PendingBinds.wantsHome(db, code);
        if (pending.profile !== profile) {
          return reply(`这个 bind id 属于 profile ${pending.profile}，请对那个机器人发送 bind ${code}。`);
        }
        const input =
          pending.mode === "stream"
            ? { profile, chat_id: msg.chatId, mode: "stream" as const, label: pending.label }
            : { profile, chat_id: msg.chatId, block_id: pending.block_id!, session_id: pending.session_id!, path: pending.path, label: pending.label };
        if (pending.mode === "inject" && !(await cli.inspectBlock(pending.block_id!, pending.session_id!).catch(() => null))) {
          PendingBinds.remove(db, code); // before anything is rebound: a chat keeps the binding it had
          return reply("发起 bind 的终端已经退出，请换一个终端重新运行 rex-lark bind。");
        }
        const bound = Bindings.bind(db, input);
        if (!bound.ok) return reply(escapeLarkMarkdown(bound.reason));
        if (pending.mode === "stream") {
          PendingBinds.remove(db, code);
          this.streams.forget(profile, msg.chatId);
          const profileArg = profile === DEFAULT_PROFILE ? "" : ` --profile ${profile}`;
          return reply(
            `✅ 已绑定 ${escapeLarkMarkdown(pending.label ?? "stream")} → 本群（stream）。\n` +
              `接收：rex-lark listen --chat ${msg.chatId}${profileArg}；回复：rex-lark reply "…" --chat ${msg.chatId}${profileArg}。`,
          );
        }
        if (wantsHome) Home.set(db, profile, pending.block_id!, msg.chatId);
        PendingBinds.remove(db, code);
        return reply(
          `✅ 已绑定 ${escapeLarkMarkdown(pending.label ?? "")}（终端 ${shortId(pending.block_id!)}）→ 本群${wantsHome ? "，并设为该终端的主渠道" : ""}。\n` +
            "这个终端的 blocked 会发在这里，从飞书发起的轮次结束也会发 ✅ Done；在这里直接说话即可注入到它（不用 @）。离开前在任意终端里 rex-lark monitor on，本机所有终端本地轮次的 Done 也会发。",
        );
      }
      case "unbind": {
        const prev = Bindings.byChat(db, profile, msg.chatId);
        if (!prev) return reply(`本群没有 profile ${profile} 的绑定。`);
        await this.releaseAny(prev);
        return reply(
          prev.mode === "stream"
            ? `已解除 stream 绑定 ${escapeLarkMarkdown(prev.label ?? "")} 在 profile ${profile} 的绑定，监听者会收到 end。`
            : `已解除 ${escapeLarkMarkdown(prev.label ?? prev.path)}（终端 ${shortId(prev.block_id)}）在 profile ${profile} 的绑定。`,
        );
      }
      case "status":
        return reply(chatStatus(db, profile, msg.chatId));
      case "home": {
        const b = Bindings.byChat(db, profile, msg.chatId);
        if (!b) return reply("本群没有绑定，先 bind <id>。");
        if (b.mode === "stream") return reply("stream 绑定只有一个渠道，不需要主渠道。");
        Home.set(db, profile, b.block_id, msg.chatId);
        const n = Bindings.listByBlock(db, b.block_id).length;
        return reply(
          `已把本群设为 ${escapeLarkMarkdown(b.label ?? b.path)}（终端 ${shortId(b.block_id)}）的主渠道：rex-lark reply / notify 不带 --to 时发到这里${n > 1 ? `，发其他渠道用 --to <chat_id>（共 ${n} 个，rex-lark status 查看）` : ""}。`,
        );
      }
      case "monitor": {
        if (!Bindings.list(db).length) return reply("本机还没有任何绑定，先 bind。");
        const on = arg.trim().toLowerCase() === "on";
        if (arg.trim().toLowerCase() !== "off" && !on) return reply("用法：monitor on | off");
        if (!on) {
          await this.setMonitor(false);
          return reply("monitor off（本机全局）：只有从飞书发起的轮次结束才发 ✅ Done。");
        }
        await reply("monitor on（本机全局）：所有终端本地发起的轮次结束也会发 ✅ Done。");
        const r = (await this.setMonitor(true)) ?? { delivered: [], skipped: [] };
        if (r.delivered.length || r.skipped.length) {
          await reply(`已通知 ${r.delivered.length} 个终端${r.skipped.length ? `，跳过 ${r.skipped.length} 个：${r.skipped.join("；")}` : ""}。`);
        }
      }
    }
  }

  private async releaseBinding(binding: InjectBinding): Promise<void> {
    const { db } = this.deps;
    const blockId = binding.block_id;
    Bindings.remove(db, binding.profile, binding.chat_id);
    this.lastInbound.delete(`${binding.profile}:${binding.chat_id}`);
    if (Home.get(db, binding.profile, blockId) === binding.chat_id) Home.clear(db, binding.profile, blockId);
    if (!Bindings.listByBlock(db, blockId).length) {
      this.queue.drop(blockId);
      this.turns.drop(blockId);
    }
  }

  private async releaseAny(binding: Binding): Promise<void> {
    if (binding.mode === "inject") return this.releaseBinding(binding);
    this.streams.end(binding.profile, binding.chat_id, "unbind");
    Bindings.remove(this.deps.db, binding.profile, binding.chat_id);
  }

  /** `POST /v1/unbind`: the chat's `unbind` without the chat reply. */
  async releaseChat(profile: string, chatId: string): Promise<SendResponse> {
    const binding = Bindings.byChat(this.deps.db, profile, chatId);
    if (!binding) return { ok: false, reason: `profile ${profile} 下没有 chat ${chatId} 的绑定` };
    await this.releaseAny(binding);
    return { ok: true, chatId };
  }

  /**
   * `rex-lark listen`: every chat must be a stream binding of this profile with its listener slot free;
   * then one stream carries all their frames, hello and backlog first. The slots are taken before the
   * response leaves, so two listeners cannot both win. A write that fails means the connection is
   * gone: the sink rethrows so the registry drops the slot and buffers instead. Once every chat on the
   * connection has ended, the response closes.
   */
  attachListener(profile: string, chats: string[]): { status: 200; stream: ReadableStream<Uint8Array> } | { status: 400 | 404 | 409; message: string } {
    const { db } = this.deps;
    const bindings = chats.map((chatId) => ({ chatId, binding: Bindings.byChat(db, profile, chatId) }));
    const missing = bindings.find((x) => !x.binding);
    if (missing) return { status: 404, message: `profile ${profile} 下没有 chat ${missing.chatId} 的绑定` };
    const wrongMode = bindings.find((x) => x.binding!.mode !== "stream");
    if (wrongMode) return { status: 400, message: `chat ${wrongMode.chatId} 是终端绑定，不是 stream 绑定` };
    const busy = bindings.find((x) => this.streams.stats(profile, x.chatId).listening);
    if (busy) return { status: 409, message: `chat ${busy.chatId} 已有监听者` };
    const enc = new TextEncoder();
    const sinks: { chatId: string; sink: (f: InboundFrame) => void }[] = [];
    const stream = new ReadableStream<Uint8Array>({
      start: (ctrl) => {
        const line = (f: InboundFrame) => enc.encode(`${JSON.stringify(f)}\n`);
        const ended = new Set<string>();
        for (const { chatId } of bindings) {
          const sink = (f: InboundFrame) => {
            ctrl.enqueue(line(f));
            if (f.type === "end") {
              ended.add(chatId);
              if (ended.size === bindings.length) ctrl.close();
            }
          };
          sinks.push({ chatId, sink });
          const r = this.streams.attach(profile, chatId, sink);
          if (!r.ok) continue;
          sink({ type: "hello", chatId, profile, buffered: r.buffered.length });
          for (const m of r.buffered) {
            sink(m);
            void this.deps.transports
              .get(profile)
              ?.react(chatId, m.messageId, DELIVERED_REACTION)
              .catch(() => undefined);
          }
        }
      },
      cancel: () => {
        for (const { chatId, sink } of sinks) this.streams.detach(profile, chatId, sink);
      },
    });
    return { status: 200, stream };
  }

  private chatNames = new Map<string, string>();

  /** The names of the bound chats the bridge has learned, by `profile:chatId`; `warmChatLabels()` keeps them coming. */
  chatLabels(): Record<string, string> {
    return Object.fromEntries(this.chatNames);
  }

  /**
   * Ask for the name of every bound chat in the background, so that the next `status` prints names instead of ids
   * without each CLI process fetching a token and asking Feishu itself. A chat whose name Feishu does not give stays
   * out, and the CLI asks for it itself.
   */
  warmChatLabels(): void {
    const bound = Bindings.list(this.deps.db);
    const live = new Set(bound.map((b) => `${b.profile}:${b.chat_id}`));
    for (const key of this.chatNames.keys()) if (!live.has(key)) this.chatNames.delete(key);
    for (const b of bound) {
      const key = `${b.profile}:${b.chat_id}`;
      const transport = this.deps.transports.get(b.profile);
      if (!transport?.chatLabel) continue;
      void transport.chatLabel(b.chat_id).then(
        (label) => void (label === b.chat_id ? this.chatNames.delete(key) : this.chatNames.set(key, label)),
        () => undefined,
      );
    }
  }

  streamStatuses(): StreamStatus[] {
    return Bindings.list(this.deps.db)
      .filter((b): b is StreamBinding => b.mode === "stream")
      .map((b) => ({ profile: b.profile, chatId: b.chat_id, label: b.label, ...this.streams.stats(b.profile, b.chat_id) }));
  }

  /** The machine-wide switch, flipped from the chat or the socket; `on` also tells every bound terminal when configured. */
  async setMonitor(on: boolean): Promise<{ delivered: string[]; skipped: string[] } | null> {
    Monitor.set(this.deps.db, on);
    return on && this.deps.config.monitorBroadcast ? this.broadcastMonitor() : null;
  }

  /**
   * `monitor on`: tell every bound terminal the user left. The injected line makes each idle agent run
   * a short turn, so that turn's Done card is suppressed; a terminal that is already working gets the
   * line queued and keeps its own Done. Coming back is silent: the user simply talks to the agents.
   */
  async broadcastMonitor(): Promise<{ delivered: string[]; skipped: string[] }> {
    const { cli, config } = this.deps;
    const text = config.monitorAwayText;
    const tabs = this.boundTabs();
    const outcomes = await mapLimit(tabs, REX_CONCURRENCY, async (b) => {
      if (!(await cli.inspectBlock(b.block_id, b.session_id).catch(() => null))) return { ok: false as const, reason: "已关闭" };
      const root = rootRecord((await cli.programStatus(b.block_id, b.session_id).catch(() => ({ records: [] }))).records);
      if (root?.state !== "working") this.turns.acknowledged(b.block_id);
      const r = await this.injectText(b.block_id, b.session_id, text);
      if (r.ok) return { ok: true as const };
      this.turns.notAcknowledged(b.block_id);
      return { ok: false as const, reason: r.reason };
    });
    const delivered: string[] = [];
    const skipped: string[] = [];
    outcomes.forEach((o, i) => {
      const name = `${tabs[i]!.label ?? tabs[i]!.path}（${shortId(tabs[i]!.block_id)}）`;
      if (o.ok) delivered.push(name);
      else skipped.push(`${name}：${o.reason}`);
    });
    return { delivered, skipped };
  }

  /** The tab's name as Rex shows it, remembered for `TAB_LABEL_TTL_MS`: it goes on every card, and Rex is asked once. */
  private async tabName(blockId: string, sessionId: string): Promise<string> {
    const hit = this.tabNames.get(blockId);
    if (hit && this.now() - hit.at < TAB_LABEL_TTL_MS) return hit.label;
    const label = await this.terminal.label(blockId, sessionId);
    if (label) this.tabNames.set(blockId, { label, at: this.now() });
    return label;
  }

  /** One line into the tab. A landed injection marks the next turn as Feishu-started; a gone tab is forgotten. */
  injectText(blockId: string, sessionId: string, text: string): Promise<InjectResult> {
    return this.terminal.inject(blockId, sessionId, text).then((r) => {
      if (!r.ok && r.gone) BlockState.delete(this.deps.db, blockId);
      else if (r.ok) this.turns.injected(blockId);
      return r;
    });
  }

  async stop(): Promise<void> {
    if (this.watchdog !== undefined) (this.deps.timers ?? backgroundTimers).clear(this.watchdog);
    this.watchdog = undefined;
    if (this.outboxTimer !== undefined) (this.deps.timers ?? backgroundTimers).clear(this.outboxTimer);
    this.outboxTimer = undefined;
    this.deps.inbox?.stop();
    this.streams.endAll("bridge 停止");
    await this.queue.dispose();
  }
}
