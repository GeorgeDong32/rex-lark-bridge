import { describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { INBOX_SWEEP_HOUR, createInboxSweeper, inboxFileName, msUntilNextLocalHour, pruneInbox, scheduleDaily } from "../src/bridge/inbox.ts";

describe("inbox retention", () => {
  test("msUntilNextLocalHour lands on the next HH:00 local time", () => {
    const at = (h: number, m: number, s = 0) => new Date(2026, 10, 26, h, m, s);
    expect(msUntilNextLocalHour(3, at(2, 59, 0))).toBe(60_000);
    expect(msUntilNextLocalHour(3, at(3, 0, 30))).toBe(24 * 3600_000 - 30_000);
    expect(msUntilNextLocalHour(3, at(15, 0, 0))).toBe(12 * 3600_000);
  });

  test("scheduleDaily fires at the hour, reschedules itself, and stop() cancels the next run", () => {
    let now = new Date(2026, 10, 26, 2, 0, 0);
    const timers = { queue: [] as { fn: () => void; at: number }[], next: 1 };
    const fake = {
      set: (fn: () => void, ms: number) => (timers.queue.push({ fn, at: now.getTime() + ms }), timers.queue.length),
      clear: () => void (timers.queue = []),
    };
    let runs = 0;
    const sched = scheduleDaily(
      INBOX_SWEEP_HOUR,
      () => runs++,
      fake,
      () => now,
    );
    expect(timers.queue).toHaveLength(1);
    expect(timers.queue[0]!.at).toBe(new Date(2026, 10, 26, 3, 0, 0).getTime());
    now = new Date(timers.queue[0]!.at);
    timers.queue.shift()!.fn(); // 03:00 arrives
    expect(runs).toBe(1);
    expect(timers.queue[0]!.at).toBe(new Date(2026, 10, 27, 3, 0, 0).getTime()); // rescheduled for tomorrow
    sched.stop();
    expect(timers.queue).toHaveLength(0);
  });

  test("pruneInbox deletes only files older than the retention", async () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-inbox-"));
    writeFileSync(join(dir, "old.png"), "x", { mode: 0o600 });
    writeFileSync(join(dir, "new.png"), "x", { mode: 0o600 });
    const now = Date.now();
    expect(await pruneInbox(dir, now)).toEqual({ expired: 0, evicted: 0 });
    expect(await pruneInbox(dir, now + 7 * 24 * 3600_1000)).toEqual({ expired: 2, evicted: 0 });
    expect(await pruneInbox(join(dir, "missing"), now)).toEqual({ expired: 0, evicted: 0 });
  });

  test("beyond the size budget the oldest files go first", async () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-inbox-"));
    const files = ["a", "b", "c"].map((n, i) => {
      const p = join(dir, `${n}.bin`);
      writeFileSync(p, Buffer.alloc(600, 1), { mode: 0o600 });
      const t = new Date(Date.now() - (10 - i) * 60_000); // a oldest, c newest
      utimesSync(p, t, t);
      return p;
    });
    expect(await pruneInbox(dir, Date.now(), 1500)).toEqual({ expired: 0, evicted: 1 }); // a goes
    expect(existsSync(files[0]!)).toBe(false);
    expect(existsSync(files[2]!)).toBe(true);
    expect(await pruneInbox(dir, Date.now(), 100)).toEqual({ expired: 0, evicted: 2 }); // everything over budget
  });

  test("one sweeper for a whole bridge: a burst of triggers is one sweep after the debounce, the daily run is its own, stop() ends both", async () => {
    let now = new Date(2026, 10, 26, 2, 30, 0);
    const timers = { queue: [] as { id: number; fn: () => void; at: number }[], next: 1 };
    // each timer is cleared by its own handle, as a real one is
    const fake = {
      set: (fn: () => void, ms: number) => {
        const id = timers.next++;
        timers.queue.push({ id, fn, at: now.getTime() + ms });
        return id;
      },
      clear: (handle: unknown) => void (timers.queue = timers.queue.filter((t) => t.id !== handle)),
    };
    const prunes: number[] = [];
    let inFlight: (() => void) | undefined;
    const sweeper = createInboxSweeper({
      dir: "/nonexistent-inbox",
      maxBytes: 1000,
      debounceMs: 2000,
      timers: fake,
      now: () => now,
      prune: (dir, at = 0, max) => {
        prunes.push(at);
        return new Promise((resolve) => (inFlight = () => resolve(pruneInbox(dir, at, max))));
      },
    });
    expect(timers.queue).toHaveLength(1); // tomorrow at 03:00
    expect(timers.queue[0]!.at).toBe(new Date(2026, 10, 26, 3, 0, 0).getTime());
    sweeper.trigger();
    sweeper.trigger();
    sweeper.trigger();
    expect(timers.queue).toHaveLength(2); // one more timer, for one sweep
    expect(timers.queue[1]!.at).toBe(now.getTime() + 2000);
    const fire = async (i: number) => {
      const timer = timers.queue.splice(i, 1)[0]!;
      now = new Date(timer.at);
      timer.fn();
      await Promise.resolve();
    };
    const first = sweeper.sweep();
    expect(sweeper.sweep()).toBe(first); // a sweep already running is joined, not duplicated
    await fire(1); // the debounce is up: one sweep for three triggers
    await Bun.sleep(1);
    expect(prunes).toHaveLength(1);
    inFlight!();
    await first;
    await fire(0); // 03:00 arrives
    await Bun.sleep(1);
    expect(prunes.length).toBe(2);
    expect(timers.queue).toHaveLength(1); // rescheduled for tomorrow
    expect(timers.queue[0]!.at).toBe(new Date(2026, 10, 27, 3, 0, 0).getTime());
    sweeper.trigger();
    expect(timers.queue).toHaveLength(2);
    sweeper.stop();
    expect(timers.queue).toHaveLength(0);
  });
});

describe("inboxFileName", () => {
  test("every part is reduced to letters, digits, _ . -, with the content type deciding the extension", () => {
    expect(inboxFileName("om_abc123", 1, { type: "image", fileKey: "img_v1", fileName: "shot 1.png" }, "image/png; charset=utf-8")).toBe(
      "om_abc123-1-shot 1.png".replace(" ", "_"),
    );
    expect(inboxFileName("om_abc123", 2, { type: "file", fileKey: "file_v2" }, "application/octet-stream")).toBe("om_abc123-2-file_v2.bin");
    expect(inboxFileName("om_abc123", 3, { type: "file", fileKey: "f", fileName: "report.final.pdf" }, "application/json")).toBe(
      "om_abc123-3-report.final.pdf",
    );
  });

  test("an id, name or extension that is not tame cannot travel or execute", () => {
    const name = inboxFileName("../../etc/passwd", 1, { type: "image", fileKey: "img_x", fileName: "../../x.sh" }, "image/png");
    expect(name).toBe("_etc_passwd-1-.._.._x.png"); // a run of stray characters folds into one _
    expect(name).not.toContain("/");
    expect(inboxFileName("om_x", 1, { type: "file", fileKey: "k", fileName: "a.b?c*d" }, "text/x-evil;..")).toBe("om_x-1-a.bcd"); // unknown type: the name's last segment, letters and digits only
    expect(inboxFileName("x".repeat(100), 1, { type: "file", fileKey: "k", fileName: "n".repeat(100) }, "text/plain")).toBe(
      `${"x".repeat(64)}-1-${"n".repeat(60)}.txt`,
    );
  });
});
