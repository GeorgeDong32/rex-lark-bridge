import { describe, expect, test } from "bun:test";
import { createTurns } from "../src/bridge/turn.ts";

/** The rule in one place, read off a clock we control: no debounce, no sleep. */
function setup() {
  let t = 1_000_000;
  const turns = createTurns({ remoteTurnWindowMs: 60_000, doneSuppressAfterReplyMs: 60_000, now: () => t });
  return { turns, advance: (ms: number) => void (t += ms) };
}

const B = "block:1";

describe("Turn: does a finished turn get a Done card?", () => {
  test("a turn typed at the keyboard is silent while monitor is off, and sent once it is on", () => {
    const { turns } = setup();
    turns.started(B);
    expect(turns.finished(B, false)).toEqual({ send: false, reason: "本地发起的轮次结束，未开 monitor，跳过 done" });
    expect(turns.finished(B, true)).toEqual({ send: true });
  });

  test("a working that follows an injection within the window is a Feishu-started turn: always sent", () => {
    const { turns, advance } = setup();
    turns.injected(B);
    advance(59_000);
    turns.started(B);
    expect(turns.finished(B, false)).toEqual({ send: true });
  });

  test("an injection older than the window does not make the next turn remote", () => {
    const { turns, advance } = setup();
    turns.injected(B);
    advance(61_000);
    turns.started(B);
    expect(turns.finished(B, false)).toEqual({ send: false, reason: "本地发起的轮次结束，未开 monitor，跳过 done" });
  });

  test("a Done right behind an agent reply is suppressed; one long after it goes out", () => {
    const { turns, advance } = setup();
    turns.injected(B);
    turns.started(B);
    turns.agentPosted(B);
    advance(30_000);
    expect(turns.finished(B, false)).toEqual({ send: false, reason: "刚发过 reply/notify，跳过 done" });
    advance(31_000);
    expect(turns.finished(B, false)).toEqual({ send: true });
  });

  test("the acknowledgement of a monitor broadcast is muted exactly once", () => {
    const { turns } = setup();
    turns.injected(B);
    turns.acknowledged(B);
    turns.started(B);
    expect(turns.finished(B, true)).toEqual({ send: false, reason: "广播触发的确认轮，跳过 done" });
    turns.started(B);
    expect(turns.finished(B, true)).toEqual({ send: true });
  });

  test("a broadcast that failed to land mutes nothing", () => {
    const { turns } = setup();
    turns.acknowledged(B);
    turns.notAcknowledged(B);
    turns.started(B);
    expect(turns.finished(B, true)).toEqual({ send: true });
  });

  test("drop forgets the tab: history from before a rebind does not leak into the next turn", () => {
    const { turns } = setup();
    turns.injected(B);
    turns.acknowledged(B);
    turns.drop(B);
    turns.started(B);
    expect(turns.finished(B, false)).toEqual({ send: false, reason: "本地发起的轮次结束，未开 monitor，跳过 done" });
  });
});
