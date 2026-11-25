import type { Database } from "bun:sqlite";
import { DEFAULT_CHAT_KEY, Kv, Routes, Threads } from "../db.ts";
import { shortId } from "../rex-bin.ts";

/** Human-readable snapshot shared by `rex-lark status` and the `@bot status` command. */
export function describeStatus(db: Database, extra: { rexBin?: string; credentials: "ok" | "missing" | "dry-run" } = { credentials: "missing" }): string {
  const lines: string[] = [];
  const routes = Routes.list(db);
  lines.push(routes.length ? "绑定（路径 → 群）：" : "绑定：无");
  for (const r of routes) lines.push(`  ${r.path} → ${r.chat_id}`);
  const def = Kv.get(db, DEFAULT_CHAT_KEY);
  lines.push(def ? `兜底群：${def}` : "兜底群：未设置（未绑定目录的窗格不会通知）");
  const threads = Threads.list(db);
  lines.push(threads.length ? "线程：" : "线程：无");
  for (const t of threads) {
    lines.push(`  ${shortId(t.block_id)} · ${t.block_label || "shell"} · ${t.chat_id} · root ${t.root_message_id}`);
  }
  if (extra.rexBin) lines.push(`rex: ${extra.rexBin}`);
  lines.push(
    extra.credentials === "ok" ? "凭据：LARK_APP_ID / LARK_APP_SECRET 已设置"
    : extra.credentials === "dry-run" ? "凭据：dry-run 不需要"
    : "凭据：缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）",
  );
  return lines.join("\n");
}
