import { basename } from "node:path";
import type { Database } from "bun:sqlite";
import type { Config } from "../config.ts";
import type { ProgramState } from "../types.ts";
import { Bindings, BlockState, Monitor, PendingBinds } from "../db.ts";
import type { Binding } from "../types.ts";
import { shortId } from "../rex-bin.ts";
import { cleanCapture, escapeLarkMarkdown, formatTime, redactCodes, rootRecord, truncateTail } from "./capture-clean.ts";
import { agentMessageCard, noticeCard, statusCard, type CardSpec } from "./cards.ts";
import { normalizeCode, normalizeInboundText, parseCommand, type CommandName } from "./commands.ts";
import { classifyUpload } from "./lark-upload.ts";
import { createNotifyQueue, type NotifyQueue, type StatusEvent } from "./notify-queue.ts";
import { MAX_AGENT_FILES, type SendResponse } from "./protocol.ts";
import { createRexTerminal, type InjectResult, type RexTerminal } from "./rex-terminal.ts";
import { createTurns, type DoneSkip, type Turns } from "./turn.ts";
import { resyncBound } from "./rex-watcher.ts";
import type { RexCli } from "./rex-cli.ts";
import type { WatchEvent } from "./rex-events.ts";
import type { FetchedResource } from "./lark-resources.ts";
import { chatStatus } from "./status.ts";
import type { InboundMessage, Transport } from "./transport.ts";

export interface BridgeDeps {
  db: Database;
  config: Config;
  cli: RexCli;
  /** One transport per profile (bot identity). Inbound arrives tagged with its profile; outbound goes out through the binding's profile. */
  transports: Map<string, Transport>;
  log: (msg: string) => void;
}

export type { InjectResult } from "./rex-terminal.ts";

/** `rex-lark reply` nests under the group's last message if it is this recent; otherwise top-level. */
export const REPLY_TARGET_TTL_MS = 30 * 60 * 1000;
/** Reaction that marks a Feishu message as delivered to the terminal; removed once the agent answers. */
const DELIVERED_REACTION = "OK";

const USAGE = "用法：在目标终端里运行 `rex-lark bind` 拿到 bind id，再在这里发 `bind <id>`；`unbind` 解除绑定；`monitor on|off` 本机所有终端本地发起的轮次结束是否也发 ✅ Done；`status` 查看绑定";


export class Bridge {
  private queue: NotifyQueue;
  private terminal: RexTerminal;
  private lastInbound = new Map<string, { messageId: string; replyTo?: string; at: number }>();
  private turns: Turns;

  constructor(private deps: BridgeDeps) {
    this.queue = createNotifyQueue(deps.config.debounceMs, (ev) => this.deliver(ev), deps.log);
    this.terminal = createRexTerminal(deps.cli, { submitDelayMs: deps.config.submitDelayMs, submitVerifyMs: deps.config.submitVerifyMs, log: deps.log });
    this.turns = createTurns(deps.config);
  }

  /** Wire every transport's inbound handler. Call once before `start`. */
  bindInbound(): void {
    for (const [profile, transport] of this.deps.transports) transport.onMessage((m) => this.onInbound(profile, m));
  }

  async handle(ev: WatchEvent): Promise<void> {
    switch (ev.type) {
      case "connected":
        await this.resync();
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
    if (state === "working" && prev?.last_state !== "working") this.turns.started(blockId);
    BlockState.upsert(db, { blockId, sessionId, lastState: state, lastStatusAt: record.updated_at });
    if (reason === "resync" && state === "done") return;
    if (!config.notifyStates.includes(state as ProgramState)) {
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
    BlockState.delete(db, blockId);
    const binding = Bindings.byBlock(db, blockId);
    await this.releaseBinding(blockId, binding);
    const transport = binding ? this.deps.transports.get(binding.profile) : undefined;
    if (binding && transport && config.notifyBlockClosed) {
      void transport
        .postCard(
          binding.chat_id,
          noticeCard({
            emoji: "👋",
            text: "终端已退出，绑定已解除",
            workspace: binding.label ?? basename(binding.path),
            blockLabel: await this.terminal.label(blockId, binding.session_id),
            blockId: shortId(blockId),
            hostLabel: config.hostLabel,
            time: formatTime(new Date().toISOString()),
          }),
        )
        .catch((err: unknown) => log(`通知终端关闭失败: ${err instanceof Error ? err.message : String(err)}`));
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
    const workspace = binding.label ?? basename(binding.path);
    const card = async (): Promise<{ spec: CardSpec; log: string } | { verdict: DoneSkip }> => {
      if (ev.state !== "done") {
        const raw = await this.terminal.screen(ev.blockId, ev.sessionId);
        const codes = PendingBinds.list(db).flatMap((p) => [p.code, p.code.toLowerCase()]);
        const tail = truncateTail(cleanCapture(redactCodes(raw, codes)), config);
        return {
          spec: statusCard({
            state: ev.state,
            kind: ev.kind,
            app: ev.app,
            msg: ev.msg === undefined ? undefined : redactCodes(ev.msg, codes),
            workspace,
            blockLabel: await this.terminal.label(ev.blockId, ev.sessionId),
            blockId: shortId(ev.blockId),
            tail: tail.lines,
            omitted: tail.omitted,
            hostLabel: config.hostLabel,
            time: formatTime(ev.updatedAt),
          }),
          log: `已发送 ${ev.state} → ${binding.chat_id}（${shortId(ev.blockId)}，${ev.reason}）`,
        };
      }
      const verdict = this.turns.finished(ev.blockId, Monitor.get(db));
      if (!verdict.send) return { verdict };
      return {
        spec: noticeCard({ emoji: "✅", text: "Done", workspace, blockLabel: await this.terminal.label(ev.blockId, ev.sessionId), blockId: shortId(ev.blockId), hostLabel: config.hostLabel, time: formatTime(ev.updatedAt) }),
        log: `已发送 done → ${binding.chat_id}（${shortId(ev.blockId)}，${ev.reason}）`,
      };
    };
    const outcome = await card();
    if ("verdict" in outcome) {
      log(`[${shortId(ev.blockId)}] ${outcome.verdict.reason}`);
    } else {
      await transport.postCard(binding.chat_id, outcome.spec);
      log(outcome.log);
    }
    BlockState.upsert(db, {
      blockId: ev.blockId,
      sessionId: ev.sessionId,
      lastState: ev.state,
      lastStatusAt: ev.updatedAt,
      lastNotifiedAt: "verdict" in outcome ? null : ev.updatedAt,
    });
  }

  /**
   * `rex-lark reply|notify [--file]`: the text goes out as the usual card (top-level when files follow,
   * so they stay adjacent), then each file as an image / file message. Files that cannot be sent are
   * reported per file; the call fails only when nothing went out.
   */
  async sendFromAgent(blockId: string, text: string, kind: "reply" | "notify", files: string[] = []): Promise<SendResponse> {
    const { db, config } = this.deps;
    const binding = Bindings.byBlock(db, blockId);
    if (!binding) return { ok: false, reason: "当前终端没有绑定飞书群，先运行 rex-lark bind 并在群里 bind <id>" };
    const transport = this.deps.transports.get(binding.profile);
    if (!transport) return { ok: false, reason: `绑定的 profile ${binding.profile} 未连接（bridge 启动时该身份失败或未配置）` };
    const trimmed = text.trim();
    if (!trimmed && files.length === 0) return { ok: false, reason: "文本为空（或用 --file <路径>）" };
    const result = { sent: [] as string[], failed: [] as string[] };
    const valid: string[] = [];
    for (const f of files.slice(0, MAX_AGENT_FILES)) {
      try {
        classifyUpload(f);
        valid.push(f);
      } catch (err) {
        result.failed.push(`${f}：${err instanceof Error ? err.message : String(err)}`);
      }
    }
    if (files.length > MAX_AGENT_FILES) result.failed.push(`一次最多 ${MAX_AGENT_FILES} 个文件，多出的 ${files.length - MAX_AGENT_FILES} 个未发`);
    if (trimmed) {
      const target = kind === "reply" && valid.length === 0 ? this.lastInbound.get(`${binding.profile}:${binding.chat_id}`) : undefined;
      const replyTo = target && Date.now() - target.at < REPLY_TARGET_TTL_MS ? target.messageId : undefined;
      await transport.postCard(
        binding.chat_id,
        agentMessageCard({
          kind,
          text: trimmed,
          workspace: binding.label ?? basename(binding.path),
          blockLabel: await this.terminal.label(blockId, binding.session_id),
          blockId: shortId(blockId),
          hostLabel: config.hostLabel,
          time: formatTime(new Date().toISOString()),
        }),
        replyTo,
      );
      this.turns.agentPosted(blockId);
      this.deps.log(`agent ${kind} → ${binding.profile}/${binding.chat_id}${replyTo ? ` 回复 ${replyTo}` : ""}（${shortId(blockId)}）`);
      if (replyTo && target) {
        await transport.removeReact(binding.chat_id, target.messageId, DELIVERED_REACTION).catch(() => undefined);
        this.lastInbound.delete(`${binding.profile}:${binding.chat_id}`);
      }
    }
    if (valid.length) {
      if (!transport.postFile) {
        result.failed.push(...valid.map((f) => `${f}：当前 transport 不支持发文件`));
      } else {
        for (const f of valid) {
          try {
            const meta = await transport.postFile(binding.chat_id, f);
            result.sent.push(meta.name);
          } catch (err) {
            result.failed.push(`${f}：${err instanceof Error ? err.message : String(err)}`);
          }
        }
        this.turns.agentPosted(blockId);
        this.deps.log(`agent files → ${binding.chat_id}：成功 ${result.sent.length}，失败 ${result.failed.length}（${shortId(blockId)}）`);
      }
    }
    if (!trimmed && result.sent.length === 0) return { ok: false, reason: result.failed.join("；") || "没有可发的内容" };
    return { ok: true, chatId: binding.chat_id, files: result };
  }


  private async onInbound(profile: string, msg: InboundMessage): Promise<void> {
    const { db, log } = this.deps;
    const transport = this.deps.transports.get(profile);
    if (!transport) return;
    try {
      if (msg.authorIsMe) return;
      const cmd = parseCommand(msg.text);
      if (cmd) {
        if (cmd.name === "bind" || cmd.name === "help" || Bindings.byChat(db, profile, msg.chatId)) return await this.runCommand(profile, cmd.name, cmd.arg, msg);
        return await transport.postText(msg.chatId, "本群未绑定：这里只接受 bind <id>（先在该终端运行 rex-lark bind）。", msg.replyTo);
      }
      const binding = Bindings.byChat(db, profile, msg.chatId);
      if (!binding) {
        log(`来自未绑定的会话 ${msg.chatId}（profile ${profile}，${msg.authorName ?? "unknown"}）：${normalizeInboundText(msg.text).slice(0, 60)} —— 已忽略，在该终端 rex-lark bind --profile ${profile} 后发 bind <id>`);
        return;
      }
      const refs = msg.resources ?? [];
      const text = normalizeInboundText(msg.text);
      if (!text && !refs.length) return;
      this.lastInbound.set(`${profile}:${msg.chatId}`, { messageId: msg.messageId, replyTo: msg.replyTo, at: Date.now() });
      const files = refs.length ? ((await transport.fetchResources?.(msg.messageId, refs).catch((err: unknown) => {
        log(`附件下载失败: ${err instanceof Error ? err.message : String(err)}`);
        return [] as FetchedResource[];
      })) ?? []) : [];
      const body = text || (files.length ? `发了 ${files.length} 个附件` : "发了附件，但没能下载");
      const withFiles = files.length ? `${body}（附件 ${files.length} 个：${files.map((f) => f.path).join(" ")}，用 read 查看）` : body;
      const result = await this.injectText(binding.block_id, binding.session_id, this.renderInbound(msg.authorName, withFiles));
      if (result.ok) {
        await transport.react(msg.chatId, msg.messageId, DELIVERED_REACTION);
      } else {
        await transport.postText(msg.chatId, `注入失败：${result.reason}`, msg.replyTo);
        if (result.gone) await this.releaseBinding(binding.block_id, binding);
      }
    } catch (err) {
      log(`处理入站消息失败: ${err instanceof Error ? err.message : String(err)}`);
    }
  }

  /** One line: the prefix says who/where it came from, the template tells the agent how to answer. */
  private renderInbound(authorName: string | undefined, text: string): string {
    const p = this.deps.config.inboundPrefix;
    const prefix = authorName ? `${p.slice(0, -1)}·${authorName}${p.slice(-1)}` : p;
    return this.deps.config.inboundTemplate.replace("{prefix}", () => prefix).replace("{text}", () => text);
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
        if (pending.profile !== profile) {
          return reply(`这个 bind id 属于 profile ${pending.profile}，请对那个机器人发送 bind ${code}。`);
        }
        if (!(await cli.inspectBlock(pending.block_id, pending.session_id).catch(() => null))) {
          PendingBinds.remove(db, code);
          return reply("发起 bind 的终端已经退出，请换一个终端重新运行 rex-lark bind。");
        }
        const elsewhere = Bindings.byBlock(db, pending.block_id);
        if (elsewhere && elsewhere.profile !== profile) {
          return reply(`终端 ${shortId(pending.block_id)} 已绑定为 profile ${elsewhere.profile}（${escapeLarkMarkdown(elsewhere.label ?? elsewhere.path)}），一个终端只能有一个身份：先在那个群 unbind。`);
        }
        Bindings.add(db, {
          profile,
          chat_id: msg.chatId,
          block_id: pending.block_id,
          session_id: pending.session_id,
          path: pending.path,
          label: pending.label,
        });
        PendingBinds.remove(db, code);
        return reply(
          `✅ 已绑定 ${pending.label}（终端 ${shortId(pending.block_id)}）→ 本群。\n` +
            "这个终端的 blocked 会发在这里，从飞书发起的轮次结束也会发 ✅ Done；在这里直接说话即可注入到它（不用 @）。离开前在任意终端里 rex-lark monitor on，本机所有终端本地轮次的 Done 也会发。",
        );
      }
      case "unbind": {
        const prev = Bindings.byChat(db, profile, msg.chatId);
        if (!prev) return reply(`本群没有 profile ${profile} 的绑定。`);
        await this.releaseBinding(prev.block_id, prev);
        return reply(`已解除 ${escapeLarkMarkdown(prev.label ?? prev.path)}（终端 ${shortId(prev.block_id)}）在 profile ${profile} 的绑定。`);
      }
      case "status":
        return reply(chatStatus(db, profile, msg.chatId));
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

  /** Nothing more reaches this terminal: its queued card and turn state go, and with them the binding, when it had one. */
  private async releaseBinding(blockId: string, binding: Binding | null): Promise<void> {
    if (binding) Bindings.remove(this.deps.db, binding.profile, binding.chat_id);
    this.queue.drop(blockId);
    this.turns.drop(blockId);
  }

  /**
   * `monitor on`: tell every bound terminal the user left. The injected line makes each idle agent run
   * a short turn, so that turn's Done card is suppressed; a terminal that is already working gets the
   * line queued and keeps its own Done. Coming back is silent: the user simply talks to the agents.
   */
  /** The machine-wide switch, flipped from the chat or the socket; `on` also tells every bound terminal when configured. */
  async setMonitor(on: boolean): Promise<{ delivered: string[]; skipped: string[] } | null> {
    Monitor.set(this.deps.db, on);
    return on && this.deps.config.monitorBroadcast ? this.broadcastMonitor() : null;
  }

  async broadcastMonitor(): Promise<{ delivered: string[]; skipped: string[] }> {
    const { cli, config, db } = this.deps;
    const text = config.monitorAwayText;
    const delivered: string[] = [];
    const skipped: string[] = [];
    for (const b of Bindings.list(db)) {
      const name = `${b.label ?? b.path}（${shortId(b.block_id)}）`;
      if (!(await cli.inspectBlock(b.block_id, b.session_id).catch(() => null))) {
        skipped.push(`${name}：已关闭`);
        continue;
      }
      const root = rootRecord((await cli.programStatus(b.block_id, b.session_id).catch(() => ({ records: [] }))).records);
      if (root?.state !== "working") this.turns.acknowledged(b.block_id);
      const r = await this.injectText(b.block_id, b.session_id, text);
      if (r.ok) delivered.push(name);
      else {
        this.turns.notAcknowledged(b.block_id);
        skipped.push(`${name}：${r.reason}`);
      }
    }
    return { delivered, skipped };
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
    await this.queue.dispose();
  }
}
