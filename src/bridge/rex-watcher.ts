import type { StatusEvent } from "./notify-queue.ts";
import { parseEventLine, type WatchEvent } from "./rex-events.ts";
import { rootRecord } from "./capture-clean.ts";
import { REX_CONCURRENCY, type RexCli } from "./rex-cli.ts";
import { mapLimit } from "./concurrency.ts";

const BACKOFF_MS = [1000, 2000, 5000];
const STABLE_AFTER_MS = 10_000;

export interface WatchOptions {
  log: (msg: string) => void;
  signal: AbortSignal;
}

/** Emits `connected` on every (re)connect so the bridge can resync, and `disconnected` when the stream is lost; reconnects for ever until aborted. */
export async function* watchRexEvents(cli: RexCli, opts: WatchOptions): AsyncGenerator<WatchEvent> {
  let attempt = 0;
  while (!opts.signal.aborted) {
    const started = Date.now();
    try {
      yield { type: "connected" };
      for await (const line of cli.events(opts.signal)) {
        const ev = parseEventLine(line);
        if (ev) yield ev;
      }
      if (!opts.signal.aborted) opts.log("rex events 流结束");
    } catch (err) {
      if (opts.signal.aborted) return;
      opts.log(`rex events 异常: ${err instanceof Error ? err.message : String(err)}`);
    }
    if (opts.signal.aborted) return;
    yield { type: "disconnected" };
    if (Date.now() - started > STABLE_AFTER_MS) attempt = 0;
    const wait = BACKOFF_MS[Math.min(attempt, BACKOFF_MS.length - 1)]!;
    attempt++;
    opts.log(`rex events 断开，${wait}ms 后重连`);
    await Bun.sleep(wait);
  }
}

/**
 * `rex events` is a live stream with no replay. Snapshot each bound block's root record so a blocked
 * state that happened while the bridge was down still reaches Feishu. Dedupe happens downstream.
 */
export async function resyncBound(cli: RexCli, targets: { blockId: string; sessionId: string }[], log: (msg: string) => void): Promise<StatusEvent[]> {
  const snapshots = await mapLimit(targets, REX_CONCURRENCY, async (t): Promise<StatusEvent | null> => {
    try {
      const root = rootRecord((await cli.programStatus(t.blockId, t.sessionId)).records);
      if (!root) return null;
      return {
        sessionId: t.sessionId,
        blockId: t.blockId,
        state: root.state as StatusEvent["state"],
        kind: root.kind,
        app: root.app,
        msg: root.msg,
        updatedAt: root.updated_at,
        reason: "resync",
      };
    } catch (err) {
      log(`对账跳过 ${t.blockId}: ${err instanceof Error ? err.message : String(err)}`);
      return null;
    }
  });
  const out = snapshots.filter((e): e is StatusEvent => e !== null);
  return out;
}
