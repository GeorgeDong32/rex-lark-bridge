import { describe, expect, test } from "bun:test";
import { runUntilStopped } from "../src/serve.ts";

/** A served bridge that ends when it is stopped, the way the real one does when its event loop is aborted. */
function fakeServed() {
  let finish!: () => void;
  const done = new Promise<void>((resolve) => (finish = resolve));
  const stops: number[] = [];
  return { done, stops, stop: async () => void (stops.push(1), finish()) };
}

describe("runUntilStopped", () => {
  test("a stop asked for by a signal ends with 0; the watchdog giving up ends with 1, which is what launchd needs to start the bridge again", async () => {
    const handlersBefore = process.listenerCount("SIGINT");
    const bySignal = fakeServed();
    const signalled = runUntilStopped(bySignal, () => {});
    await Bun.sleep(1);
    process.emit("SIGTERM"); // what launchd sends on `rex-lark launchd restart`
    expect(await signalled).toBe(0);
    expect(bySignal.stops).toEqual([1, 1]); // the one that was asked for, and the one after the event loop ended
    const givenUp = fakeServed();
    expect(await runUntilStopped(givenUp, (stop) => void stop(1))).toBe(1);
    expect(process.listenerCount("SIGINT")).toBe(handlersBefore); // the handlers are gone once it has stopped
  });
});
