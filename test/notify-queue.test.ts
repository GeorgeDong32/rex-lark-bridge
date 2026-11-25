import { describe, expect, test } from "bun:test";
import { createNotifyQueue, type StatusEvent } from "../src/bridge/notify-queue.ts";

const ev = (state: StatusEvent["state"], updatedAt: string): StatusEvent => ({
  sessionId: "s",
  blockId: "b",
  state,
  updatedAt,
  reason: "report",
});

const sleep = (ms: number) => Bun.sleep(ms);

describe("notify queue debounce", () => {
  test("a later notifiable status replaces the pending one", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(20, async (e) => void flushed.push(e.state), () => {});
    q.push(ev("blocked", "1"));
    q.push(ev("done", "2"));
    await sleep(60);
    expect(flushed).toEqual(["done"]);
  });

  test("working cancels a pending blocked (answered within the window)", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(20, async (e) => void flushed.push(e.state), () => {});
    q.push(ev("blocked", "1"));
    q.push(ev("working", "2"));
    await sleep(60);
    expect(flushed).toEqual([]);
    expect(q.pendingState("b")).toBeUndefined();
  });

  test("removed only cancels a pending blocked, never done or error", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(20, async (e) => void flushed.push(e.state), () => {});
    q.push(ev("blocked", "1"));
    q.cancelBlocked("b");
    q.push(ev("done", "2"));
    q.cancelBlocked("b");
    await sleep(60);
    expect(flushed).toEqual(["done"]);
  });

  test("drop discards whatever is pending", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(20, async (e) => void flushed.push(e.state), () => {});
    q.push(ev("error", "1"));
    q.drop("b");
    await sleep(60);
    expect(flushed).toEqual([]);
  });

  test("blocks are independent", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(20, async (e) => void flushed.push(`${e.blockId}:${e.state}`), () => {});
    q.push({ ...ev("blocked", "1"), blockId: "a" });
    q.push({ ...ev("blocked", "1"), blockId: "b" });
    await sleep(60);
    expect(flushed.sort()).toEqual(["a:blocked", "b:blocked"]);
  });
});
