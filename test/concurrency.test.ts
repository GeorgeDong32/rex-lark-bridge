import { describe, expect, test } from "bun:test";
import { mapLimit } from "../src/bridge/concurrency.ts";

describe("mapLimit", () => {
  test("runs at most the limit at a time, however many are given, and answers in the input's order", async () => {
    let inFlight = 0;
    let peak = 0;
    const out = await mapLimit([30, 10, 20, 40, 5, 25, 15], 3, async (ms) => {
      inFlight++;
      peak = Math.max(peak, inFlight);
      await Bun.sleep(ms);
      inFlight--;
      return ms * 2;
    });
    expect(out).toEqual([60, 20, 40, 80, 10, 50, 30]);
    expect(peak).toBe(3);
  });

  test("the first failure is the batch's, and nothing that has not started is started after it", async () => {
    const started: number[] = [];
    await expect(
      mapLimit([1, 2, 3, 4, 5, 6], 2, async (n) => {
        started.push(n);
        await Bun.sleep(n === 3 ? 1 : 15);
        if (n === 3) throw new Error("boom");
        return n;
      }),
    ).rejects.toThrow("boom");
    await Bun.sleep(50); // long enough for a worker that ignored the failure to have taken the next item
    expect(started).toEqual([1, 2, 3, 4]); // the two that were running finish; the rest are never started
  });

  test("nothing in, nothing out; a limit below one is a refusal", async () => {
    expect(await mapLimit([], 5, async (n: number) => n)).toEqual([]);
    expect(() => mapLimit([1], 0, async (n: number) => n)).toThrow(/limit/);
  });
});
