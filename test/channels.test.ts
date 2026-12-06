import { describe, expect, test } from "bun:test";
import { chatLabelFrom, createChatLabels, pickChannel, withinMs, type Channel } from "../src/bridge/channels.ts";

const c = (chatId: string, label: string, home = false): Channel => ({ chatId, label, home });
const channels = [c("oc_a", "PR tracker"), c("oc_b", "私聊", true), c("oc_c", "Weekly PR")];

describe("pickChannel", () => {
  test("no --to: one channel goes there, several go home, several without home is refused", () => {
    expect(pickChannel([c("oc_a", "A")], undefined, null)).toEqual({ channel: { chatId: "oc_a", label: "A", home: false } });
    expect(pickChannel(channels, undefined, "oc_b")).toEqual({ channel: channels[1]! });
    expect(pickChannel(channels, undefined, null)).toMatchObject({ error: expect.stringContaining("还没设主渠道") });
    expect(pickChannel(channels, undefined, "oc_gone")).toMatchObject({ error: expect.stringContaining("3 个渠道") });
  });
  test("--to: a chat id or home; a label, a substring or anything else is refused with the id list", () => {
    expect(pickChannel(channels, "oc_c", "oc_b")).toEqual({ channel: channels[2]! });
    expect(pickChannel(channels, "home", "oc_b")).toEqual({ channel: channels[1]! });
    expect(pickChannel(channels, "PR tracker", "oc_b")).toMatchObject({
      error: expect.stringContaining("PR tracker（oc_a）、私聊（主渠道）（oc_b）、Weekly PR（oc_c）"),
    });
    expect(pickChannel(channels, "pr", "oc_b")).toMatchObject({ error: expect.stringContaining("不是这个终端的渠道 chat_id") });
    expect(pickChannel(channels, "home", null)).toMatchObject({ error: expect.stringContaining("还没设主渠道") });
  });
});

describe("chat labels", () => {
  test("a name comes only from a successful answer; a refusal, a limit or a missing body gives null, so there is nothing to cache", () => {
    expect(chatLabelFrom({ code: 0, data: { name: "Group", chat_mode: "group" } }, "oc_x")).toBe("Group");
    expect(chatLabelFrom({ code: 0, data: { chat_mode: "p2p" } }, "oc_x")).toBe("私聊");
    expect(chatLabelFrom({ code: 0, data: {} }, "oc_x")).toBe("oc_x");
    expect(chatLabelFrom({ code: 99991663, msg: "no permission" }, "oc_x")).toBeNull();
    expect(chatLabelFrom({ code: 99991663, data: { name: "Stale" } }, "oc_x")).toBeNull();
    expect(chatLabelFrom({}, "oc_x")).toBeNull();
    expect(chatLabelFrom(undefined, "oc_x")).toBeNull();
  });

  test("a failed lookup is not cached: the next call asks again, and a name that arrives is kept for the TTL", async () => {
    let now = 1_000;
    let fail = true;
    const asked: string[] = [];
    const label = createChatLabels(
      async (chatId) => (asked.push(chatId), fail ? null : "Group"),
      10_000,
      () => now,
    );
    expect(await label("oc_x")).toBe("oc_x");
    fail = false;
    expect(await label("oc_x")).toBe("Group");
    now += 5_000;
    expect(await label("oc_x")).toBe("Group");
    expect(asked).toEqual(["oc_x", "oc_x"]);
    now += 5_001;
    await label("oc_x");
    expect(asked).toEqual(["oc_x", "oc_x", "oc_x"]);
  });
});

describe("withinMs", () => {
  test("the first answer wins and the timer is cleared, so a fast answer does not hold the process open", async () => {
    const created: unknown[] = [];
    const cleared: unknown[] = [];
    const set = globalThis.setTimeout;
    const clear = globalThis.clearTimeout;
    globalThis.setTimeout = ((fn: () => void, ms?: number) => {
      const id = set(fn, ms);
      created.push(id);
      return id;
    }) as typeof setTimeout;
    globalThis.clearTimeout = ((id: unknown) => {
      cleared.push(id);
      clear(id as ReturnType<typeof setTimeout>);
    }) as typeof clearTimeout;
    try {
      expect(await withinMs(Promise.resolve("fast"), 60_000, "slow")).toBe("fast");
      expect(await withinMs(new Promise<string>(() => {}), 5, "slow")).toBe("slow");
    } finally {
      globalThis.setTimeout = set;
      globalThis.clearTimeout = clear;
    }
    expect(created.length).toBe(2);
    expect(cleared).toEqual(created);
  });
});
