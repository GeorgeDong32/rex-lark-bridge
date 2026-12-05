import type { ProgramState } from "../types.ts";

export interface StatusEvent {
  sessionId: string;
  blockId: string;
  state: ProgramState;
  kind?: string;
  app?: string;
  msg?: string;
  updatedAt: string;
  reason: string;
}

export interface NotifyQueue {
  /** A new notifiable root status for a block: replaces the pending one. Other states never get here (the caller filters). `blocked` waits `blockedHoldMs` so a menu closed in time is never announced. */
  push(ev: StatusEvent): void;
  /** The record vanished (process exit, new prompt, clear): only a pending `blocked` is cancelled. */
  cancelBlocked(blockId: string): void;
  /** The block is gone: nothing left to notify about. */
  drop(blockId: string): void;
  pendingState(blockId: string): ProgramState | undefined;
  dispose(): Promise<void>;
}

export function createNotifyQueue(
  debounceMs: number,
  blockedHoldMs: number,
  onFlush: (ev: StatusEvent) => Promise<void>,
  log: (msg: string) => void,
): NotifyQueue {
  const pending = new Map<string, { ev: StatusEvent; timer: Timer }>();
  const flush = async (key: string, ev: StatusEvent) => {
    if (pending.get(key)?.ev === ev) pending.delete(key);
    try {
      await onFlush(ev);
    } catch (err) {
      log(`发送 ${ev.blockId} ${ev.state} 失败: ${err instanceof Error ? err.message : String(err)}`);
    }
  };
  return {
    push(ev) {
      const prev = pending.get(ev.blockId);
      if (prev) clearTimeout(prev.timer);
      const timer = setTimeout(() => void flush(ev.blockId, ev), ev.state === "blocked" ? blockedHoldMs : debounceMs);
      pending.set(ev.blockId, { ev, timer });
    },
    cancelBlocked(blockId) {
      const prev = pending.get(blockId);
      if (prev && prev.ev.state === "blocked") {
        clearTimeout(prev.timer);
        pending.delete(blockId);
        log(`[${blockId.slice(-6)}] blocked 已解除（未满 ${Math.round(blockedHoldMs / 1000)}s），不通知`);
      }
    },
    pendingState(blockId) {
      return pending.get(blockId)?.ev.state;
    },
    drop(blockId) {
      const prev = pending.get(blockId);
      if (prev) clearTimeout(prev.timer);
      pending.delete(blockId);
    },
    async dispose() {
      for (const { timer } of pending.values()) clearTimeout(timer);
      pending.clear();
    },
  };
}
