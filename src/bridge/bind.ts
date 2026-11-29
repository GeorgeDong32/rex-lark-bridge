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
  PendingBinds.add(db, { code, profile, block_id: blockId, session_id: sessionId, path, label, expires_at: expiresAt });
  if (opts.home) PendingBinds.setWantsHome(db, code);
  return { code, profile, path, label, expiresAt };
}
