import { describe, expect, test } from "bun:test";
import { pickChannel, type Channel } from "../src/bridge/channels.ts";

const c = (chatId: string, label: string, home = false): Channel => ({ chatId, label, home });
const channels = [c("oc_a", "PR 追踪"), c("oc_b", "私聊", true), c("oc_c", "Weekly PR")];

describe("pickChannel", () => {
  test("no --to: one channel goes there, several go home, several without home is refused", () => {
    expect(pickChannel([c("oc_a", "A")], undefined, null)).toEqual({ channel: { chatId: "oc_a", label: "A", home: false } });
    expect(pickChannel(channels, undefined, "oc_b")).toEqual({ channel: channels[1]! });
    expect(pickChannel(channels, undefined, null)).toMatchObject({ error: expect.stringContaining("还没设主渠道") });
    expect(pickChannel(channels, undefined, "oc_gone")).toMatchObject({ error: expect.stringContaining("3 个渠道") });
  });
  test("--to: chat id, home, exact label (any case), unique substring, and the refusals", () => {
    expect(pickChannel(channels, "oc_c", "oc_b")).toEqual({ channel: channels[2]! });
    expect(pickChannel(channels, "HOME", "oc_b")).toEqual({ channel: channels[1]! });
    expect(pickChannel(channels, "私聊", "oc_b")).toEqual({ channel: channels[1]! });
    expect(pickChannel(channels, "weekly", "oc_b")).toEqual({ channel: channels[2]! });
    expect(pickChannel(channels, "pr", "oc_b")).toMatchObject({ error: expect.stringContaining("匹配多个渠道") });
    expect(pickChannel(channels, "nope", "oc_b")).toMatchObject({ error: expect.stringContaining("没有叫「nope」的渠道") });
    expect(pickChannel(channels, "home", null)).toMatchObject({ error: expect.stringContaining("还没设主渠道") });
  });
});
