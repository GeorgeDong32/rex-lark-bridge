import type { Database } from "bun:sqlite";
import { PendingBinds } from "../db.ts";
import { newBindCode } from "./commands.ts";
import type { RexTerminal } from "./rex-terminal.ts";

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
  ttlMs = BIND_TTL_MS,
): Promise<{ code: string; path: string; label: string; expiresAt: number }> {
  const { path, label } = await terminal.workspace(blockId, sessionId);
  PendingBinds.purgeExpired(db);
  const code = newBindCode();
  const expiresAt = Date.now() + ttlMs;
  PendingBinds.add(db, { code, block_id: blockId, session_id: sessionId, path, label, expires_at: expiresAt });
  return { code, path, label, expiresAt };
}
