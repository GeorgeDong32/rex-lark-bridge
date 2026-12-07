import { describe, expect, test } from "bun:test";
import { Domain } from "@larksuiteoapi/node-sdk";
import { sdkDomain } from "../src/bridge/lark-direct.ts";
import { cardMessage, postMessageContent, toInboundMessage } from "../src/bridge/lark-events.ts";
import { toLarkEmojiType } from "../src/bridge/lark-emoji.ts";

describe("the direct transport's pieces the fake Feishu cannot reach", () => {
  test("the brand names become the official client's enum; a URL is passed as it is", () => {
    expect(sdkDomain("feishu")).toBe(Domain.Feishu);
    expect(sdkDomain("lark")).toBe(Domain.Lark);
    expect(sdkDomain("http://127.0.0.1:1")).toBe("http://127.0.0.1:1");
  });

  test("a reaction name must be one Feishu knows, or a short name for one", () => {
    expect(toLarkEmojiType("OK")).toBe("OK");
    expect(toLarkEmojiType("thumbs_up")).toBe("THUMBSUP");
    expect(() => toLarkEmojiType("👍")).toThrow(/No Lark emoji_type mapping/);
  });

  test("a mention that names nobody in particular is left alone; the bot's own name goes with a space on each side", async () => {
    const event = {
      event_type: "im.message.receive_v1",
      sender: { sender_id: { open_id: "ou_u1" } },
      message: {
        message_id: "om_1",
        chat_id: "oc_1",
        content: JSON.stringify({ text: "a@_user_9b x@_user_1y" }),
        mentions: [{ key: "@_user_1", id: { open_id: "ou_bot" } }, { key: "@_user_9" }],
      },
    };
    expect((await toInboundMessage(event, { botOpenId: "ou_bot" }))?.text).toBe("a@_user_9b x y");
  });

  test("what goes on the wire for a reply and for a card", () => {
    expect(JSON.parse(postMessageContent("hi"))).toEqual({ zh_cn: { title: "", content: [[{ tag: "md", text: "hi" }]] } });
    const card = cardMessage({ title: "T", paragraphs: ["a", "b"], code: "x", footer: "> f" });
    expect(card.msg_type).toBe("interactive");
    expect(JSON.parse(card.content)).toEqual({
      schema: "2.0",
      config: { update_multi: true, summary: { content: "*T*\na\nb\n```\nx\n```\n> f" } },
      body: {
        elements: [
          { tag: "markdown", content: "a" },
          { tag: "markdown", content: "b" },
          { tag: "markdown", content: "```\nx\n```" },
          { tag: "markdown", content: "> f" },
        ],
      },
      header: { title: { tag: "plain_text", content: "T" } },
    });
    expect(cardMessage({ title: "Only", paragraphs: [] })).toEqual({ msg_type: "post", content: postMessageContent("*Only*") });
  });
});
