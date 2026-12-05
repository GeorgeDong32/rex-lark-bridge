import type { Database } from "bun:sqlite";
import type { Binding, InjectBinding } from "../types.ts";
import type { StreamStatus } from "./protocol.ts";
import { Bindings, Monitor, PendingBinds } from "../db.ts";
import { shortId } from "../rex-bin.ts";
import { rootRecord } from "./capture-clean.ts";
import { Home } from "./channels.ts";
import type { RexCli } from "./rex-cli.ts";

const chatName = (b: Binding, names: Record<string, string>) => (names[b.chat_id] ? `${names[b.chat_id]}（${b.chat_id}）` : b.chat_id);
const streamTail = (s: StreamStatus | undefined) => (s?.listening ? "stream · 监听中" : `stream · 无监听者${s && s.buffered ? `（缓存 ${s.buffered}）` : ""}`);

/** One binding as `rex-lark status` lists it: the chat, its name and home mark, then the tab or the stream's listener. */
export const bindingLine = (b: Binding, names: Record<string, string> = {}, homes: Set<string> = new Set(), stream?: StreamStatus) =>
  b.mode === "stream"
    ? `${chatName(b, names)} → ${b.label ?? "stream"}：${streamTail(stream)}`
    : `${chatName(b, names)}${homes.has(b.chat_id) ? " [主渠道]" : ""} → ${b.label ?? b.path}（终端 ${shortId(b.block_id)}）`;
const monitorLine = (on: boolean) => (on ? "monitor：on（本机全局，本地轮次结束也发 ✅ Done）" : "monitor：off（只有飞书发起的轮次结束才发 ✅ Done）");

/**
 * `status` in a chat: this chat's binding under the profile the message arrived on, the monitor switch
 * and how many binds are pending. The codes are not among this function's inputs, so chat output
 * cannot carry one whatever branch is added later.
 */
export function chatStatus(db: Database, profile: string, chatId: string): string {
  const binding = Bindings.byChat(db, profile, chatId);
  const lines = [binding ? `本群绑定（${profile}）：` : `本群绑定（${profile}）：无`];
  if (binding)
    lines.push(`  ${bindingLine(binding, {}, new Set(binding.mode === "inject" && Home.get(db, profile, binding.block_id) === chatId ? [chatId] : []))}`);
  lines.push(monitorLine(Monitor.get(db)));
  PendingBinds.purgeExpired(db);
  const pending = PendingBinds.list(db).length;
  if (pending) lines.push(`待确认的 bind id：${pending} 个（码只在本机 rex-lark status 显示）`);
  return lines.join("\n");
}

export interface LocalStatusExtra {
  rexBin?: string;
  credentials: "ok" | "missing";
  /** Profiles the bridge is configured with, for one summary line. */
  profiles?: string[];
  /** Channel labels by chat id, as `channelNames()` resolves them. */
  chatNames?: Record<string, string>;
  /** Chat ids that are some tab's home channel. */
  homes?: Set<string>;
  /** The stream bindings' listeners, as the running bridge reports them. */
  streams?: StreamStatus[];
}

/** `rex-lark status`: every binding by profile, the live bind codes, the profiles, the rex binary and the credentials. Never posted to a chat. */
export function localStatus(db: Database, extra: LocalStatusExtra): string {
  const lines = ["绑定（profile · 群 → 终端）："];
  const bindings = Bindings.list(db);
  const streamByChat = new Map((extra.streams ?? []).map((s) => [`${s.profile}:${s.chatId}`, s]));
  for (const b of bindings) lines.push(`  ${b.profile} · ${bindingLine(b, extra.chatNames, extra.homes, streamByChat.get(`${b.profile}:${b.chat_id}`))}`);
  if (!bindings.length) lines[0] = "绑定：无";
  lines.push(monitorLine(Monitor.get(db)));
  PendingBinds.purgeExpired(db);
  const pending = PendingBinds.list(db);
  if (pending.length) {
    lines.push("待确认的 bind id：");
    for (const p of pending) {
      const minutes = Math.max(0, Math.round((p.expires_at - Date.now()) / 60000));
      lines.push(
        p.mode === "stream"
          ? `  ${p.code} → ${p.profile}/${p.label ?? "stream"}（stream，${minutes} 分钟后过期）`
          : `  ${p.code} → ${p.profile}/${p.label ?? p.path}（终端 ${shortId(p.block_id!)}，${minutes} 分钟后过期）`,
      );
    }
  }
  if (extra.profiles?.length) lines.push(`profile：${extra.profiles.join("、")}`);
  if (extra.rexBin) lines.push(`rex: ${extra.rexBin}`);
  lines.push(
    extra.credentials === "ok" ? "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置" : "凭据：缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）",
  );
  return lines.join("\n");
}

export type LiveBinding =
  | { kind: "live"; who: string; app: string; state: string; /** The tab's title when it is not a plain shell. */ label: string | null }
  | { kind: "gone"; who: string }
  | { kind: "failed"; who: string; message: string };

/**
 * What is running in each bound terminal right now, in binding order: the 7501 app (pi, devin,
 * antigravity…), its state, or that the terminal is gone. Three `rex` calls per binding.
 */
export async function liveBindings(cli: RexCli, bindings: InjectBinding[]): Promise<LiveBinding[]> {
  return Promise.all(
    bindings.map(async (b): Promise<LiveBinding> => {
      const who = `${b.profile} · ${b.label ?? b.path} · 终端 ${shortId(b.block_id)}`;
      try {
        const info = await cli.inspectBlock(b.block_id, b.session_id);
        if (!info) return { kind: "gone", who };
        const [status, proc] = await Promise.all([cli.programStatus(b.block_id, b.session_id), cli.blockProcess(b.block_id, b.session_id)]);
        const root = rootRecord(status.records);
        return {
          kind: "live",
          who,
          app: root?.app ?? proc.foreground?.name ?? "shell",
          state: root?.state ?? "无状态",
          label: info.block.label && info.block.label !== "shell" ? info.block.label : null,
        };
      } catch (err) {
        return { kind: "failed", who, message: err instanceof Error ? err.message : String(err) };
      }
    }),
  );
}

/** The state on its own: the third column of `rex-lark bindings ls`. */
export function liveStateText(l: LiveBinding): string {
  switch (l.kind) {
    case "gone":
      return "终端已关闭";
    case "failed":
      return `查询失败 ${l.message}`;
    case "live":
      return `${l.app} · ${l.state}${l.label ? ` · ${l.label}` : ""}`;
  }
}

/** `  {who}：{state}` as `rex-lark status` lists them. */
export function formatLiveBinding(l: LiveBinding): string {
  return `  ${l.who}：${liveStateText(l)}`;
}
