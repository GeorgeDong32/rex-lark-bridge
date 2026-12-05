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
    const q = createNotifyQueue(
      20,
      20,
      async (e) => void flushed.push(e.state),
      () => {},
    );
    q.push(ev("blocked", "1"));
    q.push(ev("done", "2"));
    await sleep(60);
    expect(flushed).toEqual(["done"]);
  });

  test("removed only cancels a pending blocked, never done or error", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(
      20,
      20,
      async (e) => void flushed.push(e.state),
      () => {},
    );
    q.push(ev("blocked", "1"));
    q.cancelBlocked("b");
    q.push(ev("done", "2"));
    q.cancelBlocked("b");
    await sleep(60);
    expect(flushed).toEqual(["done"]);
  });

  test("drop discards whatever is pending", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(
      20,
      20,
      async (e) => void flushed.push(e.state),
      () => {},
    );
    q.push(ev("error", "1"));
    q.drop("b");
    await sleep(60);
    expect(flushed).toEqual([]);
  });

  test("blocks are independent", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(
      20,
      20,
      async (e) => void flushed.push(`${e.blockId}:${e.state}`),
      () => {},
    );
    q.push({ ...ev("blocked", "1"), blockId: "a" });
    q.push({ ...ev("blocked", "1"), blockId: "b" });
    await sleep(60);
    expect(flushed.sort()).toEqual(["a:blocked", "b:blocked"]);
  });
});

describe("notify queue holds a blocked", () => {
  test("a blocked that clears within the hold is never announced; one that lasts is, after the hold", async () => {
    const flushed: string[] = [];
    const logs: string[] = [];
    const q = createNotifyQueue(
      10,
      60,
      async (e) => void flushed.push(e.state),
      (m) => void logs.push(m),
    );
    q.push(ev("blocked", "1"));
    await sleep(30);
    q.cancelBlocked("b");
    await sleep(80);
    expect(flushed).toEqual([]);
    expect(logs).toEqual(["[b] blocked 已解除（未满 0s），不通知"]);
    q.push(ev("blocked", "2"));
    await sleep(30);
    expect(flushed).toEqual([]);
    await sleep(80);
    expect(flushed).toEqual(["blocked"]);
  });

  test("other states still go out after the plain debounce", async () => {
    const flushed: string[] = [];
    const q = createNotifyQueue(
      10,
      60_000,
      async (e) => void flushed.push(e.state),
      () => {},
    );
    q.push(ev("error", "1"));
    await sleep(60);
    expect(flushed).toEqual(["error"]);
  });
});
