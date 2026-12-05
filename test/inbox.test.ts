import { describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { INBOX_SWEEP_HOUR, inboxFileName, msUntilNextLocalHour, pruneInbox, scheduleDaily } from "../src/bridge/inbox.ts";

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

  test("pruneInbox deletes only files older than the retention", () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-inbox-"));
    writeFileSync(join(dir, "old.png"), "x", { mode: 0o600 });
    writeFileSync(join(dir, "new.png"), "x", { mode: 0o600 });
    const now = Date.now();
    expect(pruneInbox(dir, now)).toEqual({ expired: 0, evicted: 0 });
    expect(pruneInbox(dir, now + 7 * 24 * 3600_1000)).toEqual({ expired: 2, evicted: 0 });
    expect(pruneInbox(join(dir, "missing"), now)).toEqual({ expired: 0, evicted: 0 });
  });

  test("beyond the size budget the oldest files go first", () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-inbox-"));
    const files = ["a", "b", "c"].map((n, i) => {
      const p = join(dir, `${n}.bin`);
      writeFileSync(p, Buffer.alloc(600, 1), { mode: 0o600 });
      const t = new Date(Date.now() - (10 - i) * 60_000); // a oldest, c newest
      utimesSync(p, t, t);
      return p;
    });
    expect(pruneInbox(dir, Date.now(), 1500)).toEqual({ expired: 0, evicted: 1 }); // a goes
    expect(existsSync(files[0]!)).toBe(false);
    expect(existsSync(files[2]!)).toBe(true);
    expect(pruneInbox(dir, Date.now(), 100)).toEqual({ expired: 0, evicted: 2 }); // everything over budget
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
