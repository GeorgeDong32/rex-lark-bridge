import { basename } from "node:path";
import type { Database } from "bun:sqlite";
import type { Config } from "../config.ts";
import type { ProgramState } from "../types.ts";
import { Bindings, BlockState, Monitor, PendingBinds } from "../db.ts";
import { shortId } from "../rex-bin.ts";
import { cleanCapture, draftPending, escapeLarkMarkdown, formatTime, redactCodes, rootRecord, truncateTail } from "./capture-clean.ts";
import { agentMessageCard, noticeCard, statusCard } from "./cards.ts";
import { newBindCode, normalizeCode, normalizeInboundText, parseCommand, stripControlChars, workspaceRoot, type CommandName } from "./commands.ts";
import { classifyUpload } from "./lark-upload.ts";
import { createNotifyQueue, type NotifyQueue, type StatusEvent } from "./notify-queue.ts";
import { resyncBound } from "./rex-watcher.ts";
import type { RexCli } from "./rex-cli.ts";
import type { WatchEvent } from "./rex-events.ts";
import { stripResourcePlaceholders, type FetchedResource } from "./lark-resources.ts";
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
/** `rex-lark reply` nests under the last @bot message of the group if it is this recent; otherwise top-level. */
export const REPLY_TARGET_TTL_MS = 30 * 60 * 1000;
/** Reaction that marks a Feishu message as delivered to the terminal; removed once the agent answers. */
const DELIVERED_REACTION = "OK";
/** Files per `rex-lark reply --file`. */
export const MAX_AGENT_FILES = 4;
export type AgentSendResult = { ok: true; chatId: string; files: { sent: string[]; failed: string[] } } | { ok: false; reason: string };

const USAGE = "用法：在目标终端里运行 `rex-lark bind` 拿到 bind id，再在这里发 `bind <id>`；`unbind` 解除绑定；`monitor on|off` 本机所有终端本地发起的轮次结束是否也发 ✅ Done；`status` 查看绑定";


export class Bridge {
  private queue: NotifyQueue;
  private chains = new Map<string, Promise<void>>();
  private lastInbound = new Map<string, { messageId: string; threadId: string; at: number }>();
  private lastAgentPost = new Map<string, number>();
  private lastInjectedAt = new Map<string, number>();
  private turnOrigin = new Map<string, "remote" | "local">();
  /** Terminals whose next Done is just the acknowledgement of a monitor broadcast. */
  private suppressNextDone = new Set<string>();

  constructor(private deps: BridgeDeps) {
    this.queue = createNotifyQueue(deps.config.debounceMs, (ev) => this.deliver(ev), deps.log);
  }

  /** Wire the transport's inbound handler. Call once before `start`. */
  bindInbound(): void {
    this.deps.transport.onMessage((m) => this.onInbound(m));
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
    // Remember who started this turn: a `working` right after an injection is a Feishu-started turn.
    if (state === "working" && prev?.last_state !== "working") {
      const injected = this.lastInjectedAt.get(blockId);
      const window = config.remoteTurnWindowMs;
      this.turnOrigin.set(blockId, injected !== undefined && Date.now() - injected < window ? "remote" : "local");
    }
    BlockState.upsert(db, { blockId, sessionId, lastState: state, lastStatusAt: record.updated_at });
    if (reason === "resync" && state === "done") return;
    if (!config.notifyStates.includes(state as ProgramState)) {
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
    BlockState.delete(db, blockId);
    const binding = Bindings.byBlock(db, blockId);
    if (!binding) return;
    Bindings.remove(db, binding.chat_id);
    if (config.notifyBlockClosed) {
      void this.deps.transport
        .postCard(
          binding.chat_id,
          noticeCard({
            emoji: "👋",
            text: "终端已退出，绑定已解除",
            workspace: binding.label ?? basename(binding.path),
            blockLabel: await this.blockLabel(blockId, binding.session_id),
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

  private async cwdOf(blockId: string, sessionId: string): Promise<string | null> {
    const p = await this.deps.cli.blockProcess(blockId, sessionId);
    return p.foreground?.cwd ?? p.child?.cwd ?? p.ancestors?.at(-1)?.cwd ?? null;
  }

  private async blockLabel(blockId: string, sessionId: string): Promise<string> {
    const info = await this.deps.cli.inspectBlock(blockId, sessionId).catch(() => null);
    return info?.block.label ?? "";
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

  private async deliver(ev: StatusEvent): Promise<void> {
    const { cli, db, config, transport, log } = this.deps;
    const binding = Bindings.byBlock(db, ev.blockId);
    if (!binding) return;
    const workspace = binding.label ?? basename(binding.path);
    if (ev.state === "done") {
      if (this.suppressNextDone.delete(ev.blockId)) {
        log(`[${shortId(ev.blockId)}] 广播触发的确认轮，跳过 done`);
        BlockState.upsert(db, { blockId: ev.blockId, sessionId: ev.sessionId, lastState: ev.state, lastStatusAt: ev.updatedAt });
        return;
      }
      const origin = this.turnOrigin.get(ev.blockId) ?? "local";
      if (origin === "local" && !Monitor.get(db)) {
        // Locally started turn while the user is at the machine: no Done. Feishu-started turns
        // always get one; `monitor on` (machine-wide, set when leaving) adds the local ones.
        log(`[${shortId(ev.blockId)}] 本地发起的轮次结束，未开 monitor，跳过 done`);
        BlockState.upsert(db, { blockId: ev.blockId, sessionId: ev.sessionId, lastState: ev.state, lastStatusAt: ev.updatedAt });
        return;
      }
      const lastPost = this.lastAgentPost.get(ev.blockId);
      if (lastPost && Date.now() - lastPost < config.doneSuppressAfterReplyMs) {
        // The agent just spoke in the group; a Done right behind it is noise.
        log(`[${shortId(ev.blockId)}] 刚发过 reply/notify，跳过 done`);
        BlockState.upsert(db, { blockId: ev.blockId, sessionId: ev.sessionId, lastState: ev.state, lastStatusAt: ev.updatedAt });
        return;
      }
      // A finished turn needs no screen: one line saying which terminal is done.
      await transport.postCard(
        binding.chat_id,
        noticeCard({ emoji: "✅", text: "Done", workspace, blockLabel: await this.blockLabel(ev.blockId, ev.sessionId), blockId: shortId(ev.blockId), hostLabel: config.hostLabel, time: formatTime(ev.updatedAt) }),
      );
      log(`已发送 done → ${binding.chat_id}（${shortId(ev.blockId)}，${ev.reason}）`);
      BlockState.upsert(db, { blockId: ev.blockId, sessionId: ev.sessionId, lastState: ev.state, lastStatusAt: ev.updatedAt, lastNotifiedAt: ev.updatedAt });
      return;
    }
    const raw = await cli.capture(ev.blockId, ev.sessionId).catch((err: unknown) => {
      log(`[${shortId(ev.blockId)}] capture 失败: ${err instanceof Error ? err.message : String(err)}`);
      return "";
    });
    // The screen can still show a `rex-lark bind` / `status` line: live codes never leave the machine in a card.
    const codes = PendingBinds.list(db).flatMap((p) => [p.code, p.code.toLowerCase()]);
    const tail = truncateTail(cleanCapture(redactCodes(raw, codes)), config);
    const spec = statusCard({
      state: ev.state,
      kind: ev.kind,
      app: ev.app,
      msg: ev.msg === undefined ? undefined : redactCodes(ev.msg, codes),
      workspace,
      blockLabel: await this.blockLabel(ev.blockId, ev.sessionId),
      blockId: shortId(ev.blockId),
      tail: tail.lines,
      omitted: tail.omitted,
      hostLabel: config.hostLabel,
      time: formatTime(ev.updatedAt),
    });
    await transport.postCard(binding.chat_id, spec);
    log(`已发送 ${ev.state} → ${binding.chat_id}（${shortId(ev.blockId)}，${ev.reason}）`);
    BlockState.upsert(db, {
      blockId: ev.blockId,
      sessionId: ev.sessionId,
      lastState: ev.state,
      lastStatusAt: ev.updatedAt,
      lastNotifiedAt: ev.updatedAt,
    });
  }

  /** `rex-lark reply` / `rex-lark notify`: the agent's own words, posted top-level into its bound group. */
  /**
   * `rex-lark reply|notify [--file]`: the text goes out as the usual card (top-level when files follow,
   * so they stay adjacent), then each file as an image / file message. Files that cannot be sent are
   * reported per file; the call fails only when nothing went out.
   */
  async sendFromAgent(blockId: string, text: string, kind: "reply" | "notify", files: string[] = []): Promise<AgentSendResult> {
    const { db, config, transport } = this.deps;
    const binding = Bindings.byBlock(db, blockId);
    if (!binding) return { ok: false, reason: "当前终端没有绑定飞书群，先运行 rex-lark bind 并在群里 bind <id>" };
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
      const target = kind === "reply" && valid.length === 0 ? this.lastInbound.get(binding.chat_id) : undefined;
      const replyTo = target && Date.now() - target.at < REPLY_TARGET_TTL_MS ? target.messageId : undefined;
      await transport.postCard(
        binding.chat_id,
        agentMessageCard({
          kind,
          text: trimmed,
          workspace: binding.label ?? basename(binding.path),
          blockLabel: await this.blockLabel(blockId, binding.session_id),
          blockId: shortId(blockId),
          hostLabel: config.hostLabel,
          time: formatTime(new Date().toISOString()),
        }),
        replyTo,
      );
      this.lastAgentPost.set(blockId, Date.now());
      this.deps.log(`agent ${kind} → ${binding.chat_id}${replyTo ? ` 回复 ${replyTo}` : ""}（${shortId(blockId)}）`);
      if (replyTo && target) {
        await transport.removeReact(target.threadId, target.messageId, DELIVERED_REACTION).catch(() => undefined);
        this.lastInbound.delete(binding.chat_id);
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
        this.lastAgentPost.set(blockId, Date.now());
        this.deps.log(`agent files → ${binding.chat_id}：成功 ${result.sent.length}，失败 ${result.failed.length}（${shortId(blockId)}）`);
      }
    }
    if (!trimmed && result.sent.length === 0) return { ok: false, reason: result.failed.join("；") || "没有可发的内容" };
    return { ok: true, chatId: binding.chat_id, files: result };
  }

  // ---- inbound ----

  private async onInbound(msg: InboundMessage): Promise<void> {
    const { db, log } = this.deps;
    try {
      if (msg.authorIsMe) return;
      const cmd = parseCommand(msg.text);
      if (cmd) {
        // Before a binding exists only `bind` (and help) make sense: the other commands act on this chat's terminal.
        if (cmd.name === "bind" || cmd.name === "help" || Bindings.byChat(db, msg.chatId)) return await this.runCommand(cmd.name, cmd.arg, msg);
        return await this.deps.transport.postText(msg.threadId, "本群未绑定：这里只接受 bind <id>（先在该终端运行 rex-lark bind）。");
      }
      const binding = Bindings.byChat(db, msg.chatId);
      if (!binding) {
        log(`来自未绑定的会话 ${msg.chatId}（${msg.authorName ?? "unknown"}）：${normalizeInboundText(msg.text).slice(0, 60)} —— 已忽略，在该终端 rex-lark bind 后发 bind <id>`);
        return;
      }
      const refs = msg.resources ?? [];
      const text = normalizeInboundText(stripResourcePlaceholders(msg.text));
      if (!text && !refs.length) return;
      this.lastInbound.set(msg.chatId, { messageId: msg.messageId, threadId: msg.threadId, at: Date.now() });
      // Images and files are fetched to local paths so the agent can open them with its read tool.
      const files = refs.length ? ((await this.deps.transport.fetchResources?.(msg.messageId, refs).catch((err: unknown) => {
        log(`附件下载失败: ${err instanceof Error ? err.message : String(err)}`);
        return [] as FetchedResource[];
      })) ?? []) : [];
      const body = text || (files.length ? `发了 ${files.length} 个附件` : "发了附件，但没能下载");
      const withFiles = files.length ? `${body}（附件 ${files.length} 个：${files.map((f) => f.path).join(" ")}，用 read 查看）` : body;
      const result = await this.injectText(binding.block_id, binding.session_id, this.renderInbound(msg.authorName, withFiles));
      if (result.ok) {
        await this.deps.transport.react(msg.threadId, msg.messageId, DELIVERED_REACTION);
      } else {
        await this.deps.transport.postText(msg.threadId, `注入失败：${result.reason}`);
        if (result.reason === "终端已退出") Bindings.remove(db, msg.chatId);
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
        if (!pending) return reply(`bind id「${escapeLarkMarkdown(arg.slice(0, 32))}」无效或已过期（10 分钟）。请在目标终端里重新运行 rex-lark bind。`);
        if (!(await cli.inspectBlock(pending.block_id, pending.session_id).catch(() => null))) {
          PendingBinds.remove(db, code);
          return reply("发起 bind 的终端已经退出，请换一个终端重新运行 rex-lark bind。");
        }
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
            "这个终端的 blocked 会发在这里，从飞书发起的轮次结束也会发 ✅ Done；在这里直接说话即可注入到它（不用 @）。离开前在任意终端里 rex-lark monitor on，本机所有终端本地轮次的 Done 也会发。",
        );
      }
      case "unbind": {
        const prev = Bindings.byChat(db, msg.chatId);
        if (!prev) return reply("本群没有绑定。");
        Bindings.remove(db, msg.chatId);
        // A card already queued for the old terminal must not land in a chat that just opted out.
        this.queue.drop(prev.block_id);
        return reply(`已解除 ${escapeLarkMarkdown(prev.label ?? prev.path)}（终端 ${shortId(prev.block_id)}）的绑定。`);
      }
      case "status":
        return reply(describeStatus(db, { credentials: "ok", chatId: msg.chatId }));
      case "monitor": {
        if (!Bindings.list(db).length) return reply("本机还没有任何绑定，先 bind。");
        const on = arg.trim().toLowerCase() === "on";
        if (arg.trim().toLowerCase() !== "off" && !on) return reply("用法：monitor on | off");
        Monitor.set(db, on);
        if (!on) return reply("monitor off（本机全局）：只有从飞书发起的轮次结束才发 ✅ Done。");
        await reply("monitor on（本机全局）：所有终端本地发起的轮次结束也会发 ✅ Done。");
        if (this.deps.config.monitorBroadcast) {
          const r = await this.broadcastMonitor();
          if (r.delivered.length || r.skipped.length) {
            await reply(`已通知 ${r.delivered.length} 个终端${r.skipped.length ? `，跳过 ${r.skipped.length} 个：${r.skipped.join("；")}` : ""}。`);
          }
        }
      }
    }
  }

  /**
   * `monitor on`: tell every bound terminal the user left. The injected line makes each idle agent run
   * a short turn, so that turn's Done card is suppressed; a terminal that is already working gets the
   * line queued and keeps its own Done. Coming back is silent: the user simply talks to the agents.
   */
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
      if (root?.state !== "working") this.suppressNextDone.add(b.block_id);
      const r = await this.injectText(b.block_id, b.session_id, text);
      if (r.ok) delivered.push(name);
      else {
        this.suppressNextDone.delete(b.block_id);
        skipped.push(`${name}：${r.reason}`);
      }
    }
    return { delivered, skipped };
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
    // One line of printable characters only: a stray Ctrl-C, ESC or newline would be a keypress.
    // Tabs are C0 too and would be a completion keypress in a TUI: whitespace, but one line.
    const safe = stripControlChars(text).replace(/[\t\r\n]+/g, " ").trim();
    if (!safe) return Promise.resolve({ ok: false, reason: "没有可注入的文字" });
    return this.serialize(blockId, async () => {
      const { cli, db } = this.deps;
      const info = await cli.inspectBlock(blockId, sessionId);
      if (!info) {
        BlockState.delete(db, blockId);
        return { ok: false, reason: "终端已退出" };
      }
      const [status, proc] = await Promise.all([cli.programStatus(blockId, sessionId), cli.blockProcess(blockId, sessionId)]);
      const root = rootRecord(status.records);
      const fg = proc.foreground;
      if (!root?.owner?.pid || !fg || root.owner.pid !== fg.pid) {
        return { ok: false, reason: "agent 已退出，未注入" };
      }
      const { config } = this.deps;
      // Same recipe as rex-flow's flow-send: `rex send` only types; the Enter is separate and TUIs
      // drop it when it races the text. Then verify, and press Enter once more if the draft lingers.
      await cli.send(blockId, sessionId, safe);
      await Bun.sleep(config.submitDelayMs);
      const stateBefore = root.state;
      for (let attempt = 1; ; attempt++) {
        await cli.sendKey(blockId, sessionId, "enter");
        const verdict = await this.submitted(blockId, sessionId, stateBefore, safe);
        if (verdict === "yes") {
        this.lastInjectedAt.set(blockId, Date.now());
        return { ok: true };
      }
        if (verdict === "gone") return { ok: false, reason: "终端已退出" };
        if (attempt >= 2) return { ok: false, reason: "按了两次回车，输入框里仍有文字（可能未提交），请到终端看一眼" };
        this.deps.log(`[${shortId(blockId)}] 回车后输入框仍有文字，再补一次回车`);
        await Bun.sleep(config.submitDelayMs);
      }
    });
  }

  /**
   * Did the Enter submit? Either the 7501 root state moved (idle -> working is the usual answer to a
   * submitted message) or the screen no longer shows the draft in its last lines.
   */
  private async submitted(blockId: string, sessionId: string, stateBefore: string | undefined, text: string): Promise<"yes" | "no" | "gone"> {
    const { cli, config } = this.deps;
    const deadline = Date.now() + config.submitVerifyMs;
    // Short enough to stay on the prompt line even with double-width characters.
    const draft = text.slice(0, 20);
    for (;;) {
      const screen = await cli.capture(blockId, sessionId).catch(() => null);
      if (screen === null) return "gone";
      const status = await cli.programStatus(blockId, sessionId).catch(() => null);
      const state = status ? rootRecord(status.records)?.state : undefined;
      if ((state && state !== stateBefore) || !draftPending(screen, draft)) return "yes";
      const remaining = deadline - Date.now();
      if (remaining <= 0) return "no";
      await Bun.sleep(Math.min(400, remaining));
    }
  }

  async stop(): Promise<void> {
    await this.queue.dispose();
  }
}
