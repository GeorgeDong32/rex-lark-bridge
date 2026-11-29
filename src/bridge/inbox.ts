/**
 * The attachment inbox (`~/.config/rex-lark/inbox/`): what a downloaded file is called on disk, and
 * how long files stay. Pure policy with injectable timers, so the budget and the schedule are tested
 * directly instead of through a Feishu download.
 */
import { readdirSync, statSync, unlinkSync } from "node:fs";
import { join } from "node:path";
import type { ResourceRef } from "./lark-resources.ts";

const INBOX_RETENTION_MS = 7 * 24 * 3600 * 1000;
/** Local hour at which the inbox is swept even when nothing new arrived. */
export const INBOX_SWEEP_HOUR = 3;

/** Milliseconds until the next local HH:00 (tomorrow if today's has passed). */
export function msUntilNextLocalHour(hour: number, now: Date = new Date()): number {
  const next = new Date(now);
  next.setHours(hour, 0, 0, 0);
  if (next.getTime() <= now.getTime()) next.setDate(next.getDate() + 1);
  return next.getTime() - now.getTime();
}

export interface Timers {
  set(fn: () => void, ms: number): unknown;
  clear(handle: unknown): void;
}

const defaultTimers: Timers = { set: (fn, ms) => setTimeout(fn, ms), clear: (h) => clearTimeout(h as ReturnType<typeof setTimeout>) };

/** Run `task` every day at local HH:00. Returns a stop handle. */
export function scheduleDaily(hour: number, task: () => void, timers: Timers = defaultTimers, now: () => Date = () => new Date()): { stop(): void } {
  let handle: unknown;
  const run = () => {
    try {
      task();
    } finally {
      handle = timers.set(run, msUntilNextLocalHour(hour, now()));
    }
  };
  handle = timers.set(run, msUntilNextLocalHour(hour, now()));
  return {
    stop() {
      if (handle !== undefined) timers.clear(handle);
      handle = undefined;
    },
  };
}

/**
 * Enforce the inbox retention and, when given, the total size budget (oldest files first).
 * Returns how many files each rule removed.
 */
export function pruneInbox(dir: string, now: number = Date.now(), maxBytes?: number): { expired: number; evicted: number } {
  const out = { expired: 0, evicted: 0 };
  const cutoff = now - INBOX_RETENTION_MS;
  const kept: { path: string; mtimeMs: number; size: number }[] = [];
  try {
    for (const name of readdirSync(dir)) {
      const p = join(dir, name);
      try {
        const st = statSync(p);
        if (!st.isFile()) continue;
        if (st.mtimeMs < cutoff) {
          unlinkSync(p);
          out.expired++;
        } else {
          kept.push({ path: p, mtimeMs: st.mtimeMs, size: st.size });
        }
      } catch {
        // raced with another prune; fine
      }
    }
  } catch {
    // no inbox yet
  }
  if (maxBytes !== undefined) {
    let total = kept.reduce((n, f) => n + f.size, 0);
    for (const f of kept.sort((a, b) => a.mtimeMs - b.mtimeMs)) {
      if (total <= maxBytes) break;
      try {
        unlinkSync(f.path);
        total -= f.size;
        out.evicted++;
      } catch {
        // already gone
      }
    }
  }
  return out;
}

const EXT_BY_TYPE: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
  "application/pdf": "pdf",
  "text/plain": "txt",
};

/**
 * `{messageId}-{index}-{stem}.{ext}`, every part reduced to letters, digits, `_ . -`: the path ends up
 * typed into a terminal. Ids are Feishu's, but the name must not depend on Feishu keeping them tame.
 */
export function inboxFileName(messageId: string, index: number, ref: ResourceRef, contentType: string): string {
  const id = messageId.replace(/[^A-Za-z0-9_-]+/g, "_").slice(0, 64) || "msg";
  const ext = (EXT_BY_TYPE[contentType.split(";")[0]!.trim().toLowerCase()] ?? (ref.fileName?.split(".").at(-1) || "bin"))
    .replace(/[^A-Za-z0-9]/g, "")
    .slice(0, 10) || "bin";
  const stem = (ref.fileName?.replace(/\.[^.]*$/, "") || ref.fileKey).replace(/[^A-Za-z0-9._-]+/g, "_").slice(0, 60);
  return `${id}-${index}-${stem}.${ext}`;
}
