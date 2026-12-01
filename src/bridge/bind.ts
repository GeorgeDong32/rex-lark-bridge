import type { Database } from "bun:sqlite";
import { PendingBinds } from "../db.ts";
import { newBindCode } from "./commands.ts";
import type { RexTerminal } from "./rex-terminal.ts";
import { DEFAULT_PROFILE } from "../profiles.ts";

export const BIND_TTL_MS = 10 * 60 * 1000;

/**
 * `rex-lark bind`: mint a one-time code for this tab. The chat that redeems it becomes bound to
 * exactly this tab, which is what makes "deliver to the designated tab" unambiguous.
 */
export async function requestBind(
  db: Database,
  terminal: RexTerminal,
  blockId: string,
  sessionId: string,
  profile = DEFAULT_PROFILE,
  ttlMs = BIND_TTL_MS,
  opts: { home?: boolean } = {},
): Promise<{ code: string; profile: string; path: string; label: string; expiresAt: number }> {
  const { path, label } = await terminal.workspace(blockId, sessionId);
  PendingBinds.purgeExpired(db);
  const code = newBindCode();
  const expiresAt = Date.now() + ttlMs;
  PendingBinds.add(db, { code, profile, mode: "inject", block_id: blockId, session_id: sessionId, path, label, expires_at: expiresAt });
  if (opts.home) PendingBinds.setWantsHome(db, code);
  return { code, profile, path, label, expiresAt };
}

/** What a stream binding's label may be: one printable line, short enough for a status line. */
export const STREAM_LABEL_MAX = 64;
export function cleanStreamLabel(raw: string): string {
  const cleaned = raw.replace(/[\u0000-\u001f\u007f]/g, " ").replace(/\s+/g, " ").trim().slice(0, STREAM_LABEL_MAX);
  if (!cleaned) throw new Error("stream 绑定需要 --label <名字>（显示在 rex-lark status 里）");
  return cleaned;
}

/**
 * `rex-lark bind --mode stream`: the chat that redeems the code is served by whichever process runs
 * `rex-lark listen --chat`, so no tab is involved and the code can be minted anywhere.
 */
export function requestStreamBind(db: Database, profile: string, label: string, ttlMs = BIND_TTL_MS): { code: string; profile: string; label: string; expiresAt: number } {
  const clean = cleanStreamLabel(label);
  PendingBinds.purgeExpired(db);
  const code = newBindCode();
  const expiresAt = Date.now() + ttlMs;
  PendingBinds.add(db, { code, profile, mode: "stream", block_id: null, session_id: null, path: "", label: clean, expires_at: expiresAt });
  return { code, profile, label: clean, expiresAt };
}
