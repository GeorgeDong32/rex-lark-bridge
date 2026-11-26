import type { Database } from "bun:sqlite";
import { Bindings, PendingBinds } from "../db.ts";
import { shortId } from "../rex-bin.ts";

/** Human-readable snapshot shared by `rex-lark status` and the `@bot status` command. */
export function describeStatus(
  db: Database,
  extra: { rexBin?: string; credentials: "ok" | "missing" | "dry-run"; /** Chat output must not carry live bind codes: anyone who can talk to the bot could redeem one. */ redactCodes?: boolean } = { credentials: "missing" },
): string {
  const lines: string[] = [];
  const bindings = Bindings.list(db);
  lines.push(bindings.length ? "绑定（群 → 终端）：" : "绑定：无");
  for (const b of bindings) lines.push(`  ${b.chat_id} → ${b.label ?? b.path}（终端 ${shortId(b.block_id)}）`);
  PendingBinds.purgeExpired(db);
  const pending = PendingBinds.list(db);
  if (pending.length) {
    lines.push("待确认的 bind id：");
    for (const p of pending) {
      const expiring = `${Math.max(0, Math.round((p.expires_at - Date.now()) / 60000))} 分钟后过期`;
      lines.push(extra.redactCodes ? `  （码已隐藏）→ ${p.label ?? p.path}（终端 ${shortId(p.block_id)}，${expiring}）` : `  ${p.code} → ${p.label ?? p.path}（终端 ${shortId(p.block_id)}，${expiring}）`);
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
