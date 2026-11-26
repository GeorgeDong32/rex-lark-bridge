import type { Database } from "bun:sqlite";
import { Bindings, PendingBinds, Threads } from "../db.ts";
import { shortId } from "../rex-bin.ts";

/** Human-readable snapshot shared by `rex-lark status` and the `@bot status` command. */
export function describeStatus(db: Database, extra: { rexBin?: string; credentials: "ok" | "missing" | "dry-run" } = { credentials: "missing" }): string {
  const lines: string[] = [];
  const bindings = Bindings.list(db);
  lines.push(bindings.length ? "绑定（群 → 终端）：" : "绑定：无");
  for (const b of bindings) lines.push(`  ${b.chat_id} → ${b.label ?? b.path}（终端 ${shortId(b.block_id)}）`);
  PendingBinds.purgeExpired(db);
  const pending = PendingBinds.list(db);
  if (pending.length) {
    lines.push("待确认的 bind id：");
    for (const p of pending) lines.push(`  ${p.code} → ${p.label ?? p.path}（终端 ${shortId(p.block_id)}，${Math.max(0, Math.round((p.expires_at - Date.now()) / 60000))} 分钟后过期）`);
  }
  const threads = Threads.list(db);
  if (threads.length) {
    lines.push("线程：");
    for (const t of threads) lines.push(`  ${shortId(t.block_id)} · ${t.block_label || "shell"} · ${t.chat_id} · root ${t.root_message_id}`);
  }
  if (extra.rexBin) lines.push(`rex: ${extra.rexBin}`);
  lines.push(
    extra.credentials === "ok" ? "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置"
    : extra.credentials === "dry-run" ? "凭据：dry-run 不需要"
    : "凭据：缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）",
  );
  return lines.join("\n");
}
