import { describe, expect, test } from "bun:test";
import { createStreamRegistry, type InboundFrame } from "../src/bridge/stream.ts";

const msg = (n: number, at = Date.now()) => ({ messageId: `om_${n}`, text: `m${n}`, resources: [], at });
const ids = (frames: InboundFrame[]) => frames.map((f) => (f.type === "message" ? f.messageId : f.type));

describe("stream registry", () => {
  test("without a listener messages wait within bounds; a late listener gets them in order, then live frames", () => {
    let now = 1_000_000;
    const r = createStreamRegistry({ max: 3, ttlMs: 1000, now: () => now });
    for (let i = 1; i <= 5; i++) {
      now += 100;
      expect(r.push("rex", "oc_a", msg(i, now))).toBe(false);
    }
    expect(r.stats("rex", "oc_a")).toEqual({ listening: false, buffered: 3, dropped: 2 }); // the oldest two fell off
    now += 5000;
    expect(r.stats("rex", "oc_a")).toEqual({ listening: false, buffered: 0, dropped: 5 }); // the rest expired
    r.push("rex", "oc_a", msg(6, now));
    const got: InboundFrame[] = [];
    const first = r.attach("rex", "oc_a", (f) => void got.push(f));
    expect(first).toMatchObject({ ok: true });
    expect(ids((first as { buffered: InboundFrame[] }).buffered)).toEqual(["om_6"]);
    expect(r.attach("rex", "oc_a", () => undefined)).toEqual({ ok: false, status: 409 }); // one listener per binding
    expect(r.push("rex", "oc_a", msg(7, now))).toBe(true);
    expect(ids(got)).toEqual(["om_7"]);
    expect(r.stats("rex", "oc_a")).toEqual({ listening: true, buffered: 0, dropped: 5 });
    expect(r.end("rex", "oc_a", "unbind")).toBe(true);
    expect(ids(got)).toEqual(["om_7", "end"]);
    expect(r.stats("rex", "oc_a")).toEqual({ listening: false, buffered: 0, dropped: 0 });
    expect(r.end("rex", "oc_a", "again")).toBe(false);
  });

  test("a sink that throws has lost its listener: the frame is kept for the next one", () => {
    const r = createStreamRegistry();
    expect(r.attach("rex", "oc_a", () => { throw new Error("gone"); })).toMatchObject({ ok: true });
    expect(r.push("rex", "oc_a", msg(1))).toBe(false);
    expect(r.stats("rex", "oc_a")).toEqual({ listening: false, buffered: 1, dropped: 0 });
    expect(r.attach("rex", "oc_a", () => undefined)).toMatchObject({ ok: true, buffered: [expect.objectContaining({ messageId: "om_1" })] }); // replayed to the new listener
    expect(r.stats("rex", "oc_a")).toEqual({ listening: true, buffered: 0, dropped: 0 });
  });

  test("detach releases only the slot it owns; endAll closes every listener; forget drops a slot silently", () => {
    const r = createStreamRegistry();
    const a: InboundFrame[] = [];
    const b: InboundFrame[] = [];
    const sinkA = (f: InboundFrame) => void a.push(f);
    r.attach("rex", "oc_a", sinkA);
    r.attach("rex", "oc_b", (f) => void b.push(f));
    r.detach("rex", "oc_a", () => undefined); // a stranger cannot free the slot
    expect(r.stats("rex", "oc_a").listening).toBe(true);
    r.detach("rex", "oc_a", sinkA);
    expect(r.stats("rex", "oc_a").listening).toBe(false);
    r.endAll("bridge 停止");
    expect(ids(a)).toEqual([]);
    expect(ids(b)).toEqual(["end"]);
    r.push("rex", "oc_a", msg(1));
    r.forget("rex", "oc_a");
    expect(r.stats("rex", "oc_a")).toEqual({ listening: false, buffered: 0, dropped: 0 });
  });
});
