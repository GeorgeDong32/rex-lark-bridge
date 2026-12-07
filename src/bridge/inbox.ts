/**
 * The attachment inbox (`~/.config/rex-lark/inbox/`): what a downloaded file is called on disk, and
 * how long files stay. Pure policy with injectable timers, so the budget and the schedule are tested
 * directly instead of through a Feishu download.
 */
import { readdir, stat, unlink } from "node:fs/promises";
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

/** Timers that never keep the process alive on their own: the nightly sweep, the watchdog. */
export const backgroundTimers: Timers = {
  set: (fn, ms) => {
    const handle = setTimeout(fn, ms);
    handle.unref?.();
    return handle;
  },
  clear: (h) => clearTimeout(h as ReturnType<typeof setTimeout>),
};

/** Run `task` every day at local HH:00. Returns a stop handle. */
export function scheduleDaily(hour: number, task: () => void, timers: Timers = backgroundTimers, now: () => Date = () => new Date()): { stop(): void } {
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
export async function pruneInbox(dir: string, now: number = Date.now(), maxBytes?: number): Promise<{ expired: number; evicted: number }> {
  const out = { expired: 0, evicted: 0 };
  const cutoff = now - INBOX_RETENTION_MS;
  const kept: { path: string; mtimeMs: number; size: number }[] = [];
  try {
    for (const name of await readdir(dir)) {
      const p = join(dir, name);
      try {
        const st = await stat(p);
        if (!st.isFile()) continue;
        if (st.mtimeMs < cutoff) {
          await unlink(p);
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
        await unlink(f.path);
        total -= f.size;
        out.evicted++;
      } catch {
        // already gone
      }
    }
  }
  return out;
}

export interface InboxSweeper {
  /** A download finished: sweep soon, once, however many downloads finish together. */
  trigger(): void;
  /** Sweep now; a sweep already running is joined, not duplicated. */
  sweep(): Promise<{ expired: number; evicted: number }>;
  stop(): void;
}

/** How long after a download the sweep waits for the others of the same burst. */
export const INBOX_SWEEP_DEBOUNCE_MS = 5_000;

/**
 * The one sweeper of a bridge, whatever the number of profiles: after downloads (debounced) and once a night.
 * The directory is only ever read between downloads, never on their path.
 */
export function createInboxSweeper(opts: {
  dir: string;
  maxBytes?: number;
  debounceMs?: number;
  prune?: typeof pruneInbox;
  timers?: Timers;
  now?: () => Date;
  onLog?: (message: string) => void;
}): InboxSweeper {
  const timers = opts.timers ?? backgroundTimers;
  const prune = opts.prune ?? pruneInbox;
  const now = opts.now ?? (() => new Date());
  const debounceMs = opts.debounceMs ?? INBOX_SWEEP_DEBOUNCE_MS;
  let running: Promise<{ expired: number; evicted: number }> | null = null;
  let pending: unknown;
  const sweep = (): Promise<{ expired: number; evicted: number }> => {
    running ??= prune(opts.dir, now().getTime(), opts.maxBytes)
      .then(({ expired, evicted }) => {
        if (expired > 0) opts.onLog?.(`inbox 清理：删除 ${expired} 个超过 7 天的附件`);
        if (evicted > 0) opts.onLog?.(`inbox 清理：超出 ${Math.round((opts.maxBytes ?? 0) / 1048576)} MiB 上限，从最旧的删了 ${evicted} 个`);
        return { expired, evicted };
      })
      .finally(() => {
        running = null;
      });
    return running;
  };
  const daily = scheduleDaily(INBOX_SWEEP_HOUR, () => void sweep(), timers, now);
  return {
    sweep,
    trigger() {
      if (pending !== undefined) return;
      pending = timers.set(() => {
        pending = undefined;
        void sweep();
      }, debounceMs);
    },
    stop() {
      daily.stop();
      if (pending !== undefined) timers.clear(pending);
      pending = undefined;
    },
  };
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
  const ext =
    (EXT_BY_TYPE[contentType.split(";")[0]!.trim().toLowerCase()] ?? (ref.fileName?.split(".").at(-1) || "bin")).replace(/[^A-Za-z0-9]/g, "").slice(0, 10) ||
    "bin";
  const stem = (ref.fileName?.replace(/\.[^.]*$/, "") || ref.fileKey).replace(/[^A-Za-z0-9._-]+/g, "_").slice(0, 60);
  return `${id}-${index}-${stem}.${ext}`;
}
