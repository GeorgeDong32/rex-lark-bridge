import type { Database } from "bun:sqlite";
import type { Binding } from "../types.ts";
import { Bindings, Monitor, PendingBinds } from "../db.ts";
import { rootRecord } from "./capture-clean.ts";
import type { RexCli } from "./rex-cli.ts";
import { shortId } from "../rex-bin.ts";

/** Human-readable snapshot shared by `rex-lark status` and the `@bot status` command. */
export function describeStatus(
  db: Database,
  extra: { rexBin?: string; credentials: "ok" | "missing" | "dry-run"; /** Chat output: only this chat's binding, no codes, no other chats. */ chatId?: string } = { credentials: "missing" },
): string {
  const lines: string[] = [];
  const bindings = extra.chatId ? [Bindings.byChat(db, extra.chatId)].filter((b): b is NonNullable<typeof b> => b !== null) : Bindings.list(db);
  if (extra.chatId) {
    lines.push(bindings.length ? "本群绑定：" : "本群绑定：无");
  } else {
    lines.push(bindings.length ? "绑定（群 → 终端）：" : "绑定：无");
  }
  for (const b of bindings) lines.push(`  ${b.chat_id} → ${b.label ?? b.path}（终端 ${shortId(b.block_id)}）`);
  lines.push(Monitor.get(db) ? "monitor：on（本机全局，本地轮次结束也发 ✅ Done）" : "monitor：off（只有飞书发起的轮次结束才发 ✅ Done）");
  PendingBinds.purgeExpired(db);
  const pending = PendingBinds.list(db);
  if (pending.length) {
    if (extra.chatId) {
      lines.push(`待确认的 bind id：${pending.length} 个（码只在本机 rex-lark status 显示）`);
    } else {
      lines.push("待确认的 bind id：");
      for (const p of pending) lines.push(`  ${p.code} → ${p.label ?? p.path}（终端 ${shortId(p.block_id)}，${Math.max(0, Math.round((p.expires_at - Date.now()) / 60000))} 分钟后过期）`);
    }
  }
  if (extra.rexBin) lines.push(`rex: ${extra.rexBin}`);
  lines.push(
    extra.credentials === "ok" ? "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置"
    : extra.credentials === "dry-run" ? "凭据：dry-run 不需要"
    : "凭据：缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）",
  );
  return lines.join("\n");
}

/**
 * What is running in each bound terminal right now: the 7501 app (pi, devin, antigravity…), its
 * state, or that the terminal is gone. One `rex` round trip per binding; failures show as text.
 */
export async function describeLiveBindings(cli: RexCli, bindings: Binding[]): Promise<string> {
  const lines: string[] = [];
  await Promise.all(
    bindings.map(async (b) => {
      const who = `${b.label ?? b.path} · 终端 ${shortId(b.block_id)}`;
      try {
        const info = await cli.inspectBlock(b.block_id, b.session_id);
        if (!info) {
          lines.push(`  ${who}：终端已关闭`);
          return;
        }
        const [status, proc] = await Promise.all([cli.programStatus(b.block_id, b.session_id), cli.blockProcess(b.block_id, b.session_id)]);
        const root = rootRecord(status.records);
        const app = root?.app ?? proc.foreground?.name ?? "shell";
        const state = root?.state ?? "无状态";
        lines.push(`  ${who}：${app} · ${state}${info.block.label && info.block.label !== "shell" ? ` · ${info.block.label}` : ""}`);
      } catch (err) {
        lines.push(`  ${who}：查询失败 ${err instanceof Error ? err.message : String(err)}`);
      }
    }),
  );
  return lines.join("\n");
}
