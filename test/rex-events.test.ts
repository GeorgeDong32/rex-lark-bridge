import { createLineSplitter } from "../src/bridge/rex-cli.ts";
import { describe, expect, test } from "bun:test";
import { parseEventLine } from "../src/bridge/rex-events.ts";
import { watchRexEvents } from "../src/bridge/rex-watcher.ts";
import type { RexCli } from "../src/bridge/rex-cli.ts";

const lines = (await Bun.file(new URL("./fixtures/rex-events.jsonl", import.meta.url)).text()).split("\n").filter((l) => l.trim());

describe("parseEventLine on real rex events --all --json samples", () => {
  test("keeps only root-record status changes, removals and block_closed", () => {
    const parsed = lines.map(parseEventLine);
    const types = parsed.map((p) => p?.type ?? null);
    expect(types).toEqual([
      "status", // working
      "status", // blocked
      "status", // done
      null, // pi-subagents child record (id "subagents/...")
      "removed",
      null, // child_exited
      null, // desktop_notification
      null, // process_changed
      null, // block_created
      "closed",
      null,
      null,
      null,
      null, // window/client/view/owner events
      null,
      null, // client_joined / client_left
      null, // not json
    ]);
  });

  test("unwraps session id, block id and the decoded record", () => {
    const blocked = lines.map(parseEventLine).find((p) => p?.type === "status" && p.record.state === "blocked");
    expect(blocked).toMatchObject({
      type: "status",
      sessionId: expect.stringMatching(/^session:/),
      blockId: expect.stringMatching(/^block:/),
      reason: "report",
      record: { state: "blocked", kind: "permission", app: "probe", msg: "Apply 3 to add, 1 to change?" },
    });
  });

  test("removed carries the ids including the root", () => {
    const removed = lines.map(parseEventLine).find((p) => p?.type === "removed");
    expect(removed?.ids).toContain("");
  });

  test("server events and the documented session_created shape are ignored", () => {
    const doc = JSON.stringify({ type: "session_created", payload: { session: { session_id: "session:01a1...", label: "work" } } });
    expect(parseEventLine(doc)).toBeNull();
    expect(parseEventLine("")).toBeNull();
  });
});

describe("createLineSplitter", () => {
  test("yields complete lines and the trailing partial line", () => {
    const ls = createLineSplitter(16);
    expect(ls.push("a\nb")).toEqual(["a"]);
    expect(ls.push("c\n")).toEqual(["bc"]);
    expect(ls.push("tail")).toEqual([]);
    expect(ls.end()).toBe("tail");
  });

  test("drops a line over the cap even when its newline arrives in the same chunk or much later", () => {
    const big = "x".repeat(20);
    expect(createLineSplitter(16).push(`${big}\nok\n`)).toEqual(["ok"]); // same chunk
    const ls = createLineSplitter(16);
    expect(ls.push(big)).toEqual([]); // over the cap, no newline yet: discard state
    expect(ls.push("y\nnext\n")).toEqual(["next"]); // the tail before the newline is dropped
    expect(ls.end()).toBe("");
  });
});

describe("watchRexEvents", () => {
  test("it announces the stream coming up, passes status events through, and announces the stream going down before it looks for it again", async () => {
    let rounds = 0;
    const cli = {
      events: async function* () {
        rounds++;
        yield lines[0]!;
        yield lines[1]!;
      },
    } as unknown as RexCli;
    const logs: string[] = [];
    const controller = new AbortController();
    const watch = watchRexEvents(cli, { log: (m) => void logs.push(m), signal: controller.signal });
    expect((await watch.next()).value).toEqual({ type: "connected" });
    expect((await watch.next()).value).toMatchObject({ type: "status" });
    expect((await watch.next()).value).toMatchObject({ type: "status" });
    expect((await watch.next()).value).toEqual({ type: "disconnected" });
    controller.abort(); // rather than wait out the second pause before it looks for the stream again
    expect((await watch.next()).done).toBe(true);
    expect(logs).toEqual(["rex events 流结束", "rex events 断开，1000ms 后重连"]);
    expect(rounds).toBe(1);
  }, 10_000);
});
