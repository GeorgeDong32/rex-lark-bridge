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
  /** A new root status for a block. Notifiable states replace the pending item; working/idle cancel it. */
  push(ev: StatusEvent): void;
  /** The record vanished (process exit, new prompt, clear): only a pending `blocked` is cancelled. */
  cancelBlocked(blockId: string): void;
  /** The block is gone: nothing left to notify about. */
  drop(blockId: string): void;
  pendingState(blockId: string): ProgramState | undefined;
  dispose(): Promise<void>;
}

export function createNotifyQueue(debounceMs: number, onFlush: (ev: StatusEvent) => Promise<void>, log: (msg: string) => void): NotifyQueue {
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
      if (ev.state !== "blocked" && ev.state !== "error" && ev.state !== "done") {
        pending.delete(ev.blockId);
        return;
      }
      const timer = setTimeout(() => void flush(ev.blockId, ev), debounceMs);
      pending.set(ev.blockId, { ev, timer });
    },
    cancelBlocked(blockId) {
      const prev = pending.get(blockId);
      if (prev && prev.ev.state === "blocked") {
        clearTimeout(prev.timer);
        pending.delete(blockId);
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
