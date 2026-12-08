import { describe, expect, test } from "bun:test";
import { runUntilStopped, serveBridge } from "../src/serve.ts";
import { openDb } from "../src/db.ts";
import { DEFAULT_CONFIG } from "../src/config.ts";
import { startLocalServer } from "../src/bridge/local-server.ts";
import { DEFAULT_PROFILE } from "../src/profiles.ts";
import { fakeCli, handTimers } from "./harness.ts";
import type { Transport } from "../src/bridge/transport.ts";
import type { SendResponse } from "../src/bridge/protocol.ts";
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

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
    process.emit("SIGTERM", "SIGTERM"); // as launchd's `rex-lark launchd restart` delivers it: with the signal's name
    expect(await signalled).toBe(0);
    expect(bySignal.stops).toEqual([1, 1]); // the one that was asked for, and the one after the event loop ended
    const givenUp = fakeServed();
    expect(await runUntilStopped(givenUp, (stop) => void stop(1))).toBe(1);
    expect(process.listenerCount("SIGINT")).toBe(handlersBefore); // the handlers are gone once it has stopped
  });
});

describe("serveBridge", () => {
  test("a socket already taken ends the bridge before the database closes: no timer is left to tick against it", async () => {
    const sockPath = join(mkdtempSync(join(tmpdir(), "rlb-serve-")), "bridge.sock");
    const unused = async (): Promise<SendResponse> => ({ ok: false, reason: "unused" });
    const other = await startLocalServer({
      sockPath,
      status: () => ({ startedAt: "", bindings: 0 }),
      send: unused,
      monitor: async () => ({ delivered: [], skipped: [] }),
      inbound: () => ({ status: 404, message: "" }),
      unbind: unused,
    });
    const db = openDb(":memory:");
    const { timers } = handTimers({ now: 0 });
    let armed = 0;
    let disarmed = 0;
    const counted = { set: (fn: () => void, ms: number) => (armed++, timers.set(fn, ms)), clear: (h: unknown) => (disarmed++, timers.clear(h)) };
    const stopped: string[] = [];
    const transport = {
      start: async () => {},
      stop: async () => void stopped.push("transport"),
      postCard: async () => {},
      postText: async () => {},
      react: async () => {},
      removeReact: async () => {},
      onMessage() {},
    } as unknown as Transport;
    const logs: string[] = [];
    try {
      await expect(
        serveBridge(
          {
            db,
            config: DEFAULT_CONFIG,
            cli: fakeCli(),
            transports: new Map([[DEFAULT_PROFILE, transport]]),
            log: (m) => void logs.push(m),
            identity: [],
            sockPath,
            timers: counted,
          },
          { watch: false },
        ),
      ).rejects.toThrow();
      expect(armed).toBe(1); // the watchdog, on the test's timers (a fresh outbox arms no flusher)
      expect(disarmed).toBe(1); // and disarmed
      expect(stopped).toEqual(["transport"]);
      expect(logs).toEqual([]);
    } finally {
      db.close();
      await other.stop();
    }
  });
});
