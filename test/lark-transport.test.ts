/**
 * The direct Feishu transport against a fake Feishu, on a script of about 250 steps: every event the gateway pushes
 * and every call the bridge makes, recorded message for message and request for request in
 * `fixtures/lark-golden.json`.
 *
 * The golden is what the two transports agreed on while the Chat SDK stack and the direct transport still ran side
 * by side on this script. Where they did not agree, the golden holds the direct transport's answer on purpose:
 * the SDK stack dropped every message whose text carries `@_all`, this one delivers it. To change what is
 * recorded, run with `RL_LARK_UPDATE_GOLDEN=1` and read the fixture's diff before committing it.
 */
import { afterAll, describe, expect, test as bunTest } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { startFakeFeishu, messageEvent, type FakeFeishu, type RecordedRequest } from "./fake-feishu.ts";
import { createLarkDirectTransport } from "../src/bridge/lark-direct.ts";
import type { InboundMessage, Transport } from "../src/bridge/transport.ts";

interface Step {
  name: string;
  /** An event the gateway pushes; nothing arriving within the wait is recorded as `<none>`. */
  event?: unknown;
  /** An outbound call; what is compared is whether it threw and which requests it made. */
  call?: (t: Transport) => Promise<unknown>;
  before?: (fake: FakeFeishu) => void;
}

interface Observation {
  inbound: (InboundMessage | "<none>" | undefined)[];
  results: (string | undefined)[];
  outcomes: ("ok" | "error" | undefined)[];
  /** The handshake, then the requests of every step. */
  requests: WireRequest[][];
}

type TransportOptions = Parameters<typeof createLarkDirectTransport>[0];

/** What is recorded of a request. Headers differ by design, and the app id is the run's own. */
type WireRequest = Pick<RecordedRequest, "method" | "path" | "query" | "body">;
const normalize = (requests: RecordedRequest[], appId: string): WireRequest[] =>
  requests.map(({ method, path, query, body }) => ({ method, path, query, body: JSON.parse(JSON.stringify(body).split(appId).join("<app id>")) }));

type Recorded = { inbound: InboundMessage | "<none>" | null; result: string | null; outcome: "ok" | "error" | null; requests: WireRequest[] };
type Golden = Record<string, Record<string, Recorded>>;
const GOLDEN = join(import.meta.dir, "fixtures", "lark-golden.json");
const golden: Golden = existsSync(GOLDEN) ? (JSON.parse(readFileSync(GOLDEN, "utf8")) as Golden) : {};
const updating = Boolean(process.env.RL_LARK_UPDATE_GOLDEN);
afterAll(() => {
  if (updating) writeFileSync(GOLDEN, JSON.stringify(golden, null, 1) + "\n");
});

async function observe(make: (opts: TransportOptions) => Transport, appId: string, steps: Step[], inboxDir: string): Promise<Observation> {
  const fake = await startFakeFeishu();
  const got: InboundMessage[] = [];
  const transport = make({ appId, appSecret: "sec", domain: fake.domain as never, userName: "fake-bot", inboxDir, log: () => {} });
  transport.onMessage(async (m) => {
    got.push(m);
  });
  const observation: Observation = { inbound: [], results: [], outcomes: [], requests: [] };
  try {
    await transport.start();
    for (let i = 0; i < 150 && fake.wsConnections() === 0; i++) await Bun.sleep(20);
    observation.requests.push(normalize(fake.requests.splice(0), appId));
    observation.inbound.push(undefined);
    observation.results.push(undefined);
    observation.outcomes.push(undefined);
    for (const step of steps) {
      if (process.env.RL_LARK_TRACE) console.error(`${step.name}`);
      step.before?.(fake);
      const before = fake.requests.length;
      if (step.event !== undefined) {
        const n = got.length;
        fake.push(step.event);
        const until = Date.now() + 400;
        while (got.length === n && Date.now() < until) await Bun.sleep(10);
        await Bun.sleep(40);
        observation.inbound.push(got.length > n ? (JSON.parse(JSON.stringify(got[n])) as InboundMessage) : "<none>");
      } else observation.inbound.push(undefined);
      if (step.call) {
        try {
          observation.results.push(JSON.stringify(await step.call(transport)) ?? "undefined");
          observation.outcomes.push("ok");
        } catch {
          observation.results.push(undefined);
          observation.outcomes.push("error");
        }
      } else {
        observation.results.push(undefined);
        observation.outcomes.push(undefined);
      }
      observation.requests.push(normalize(fake.requests.slice(before), appId));
    }
    return observation;
  } finally {
    await transport.stop();
    await fake.stop();
  }
}

let runs = 0xabc000;
let currentGroup = "";
const test = (name: string, fn: () => Promise<void>, timeout?: number) =>
  bunTest(
    name,
    async () => {
      currentGroup = name;
      await fn();
    },
    timeout,
  );

/** The direct transport on the script, against the golden of this group; every disagreement is reported. */
async function expectRecorded(steps: Step[]): Promise<void> {
  const appId = `cli_${(++runs).toString(16).padStart(16, "0").toUpperCase()}`;
  const inboxDir = mkdtempSync(join(tmpdir(), "rlb-lark-"));
  const observed = await observe(createLarkDirectTransport, appId, steps, inboxDir);
  const all = [{ name: "handshake" }, ...steps];
  const records = Object.fromEntries(
    all.map((step, i) => [
      step.name,
      {
        inbound: observed.inbound[i] ?? null,
        // a downloaded file is reported by its path, which is the run's own
        result: observed.results[i]?.split(inboxDir).join("<inbox>") ?? null,
        outcome: observed.outcomes[i] ?? null,
        requests: observed.requests[i] ?? [],
      },
    ]),
  );
  if (updating) {
    golden[currentGroup] = records;
    return;
  }
  const expected = golden[currentGroup];
  const problems: string[] = [];
  if (!expected) problems.push(`"${currentGroup}" has no golden; record it with RL_LARK_UPDATE_GOLDEN=1`);
  else {
    const names = new Set(all.map((s) => s.name));
    for (const name of Object.keys(expected)) if (!names.has(name)) problems.push(`"${name}" is in the golden but not in the script`);
    for (const [name, got] of Object.entries(records)) {
      const want = expected[name];
      if (!want) {
        problems.push(`"${name}" is not in the golden; record it with RL_LARK_UPDATE_GOLDEN=1`);
        continue;
      }
      for (const field of ["inbound", "result", "outcome", "requests"] as const) {
        if (JSON.stringify(got[field]) !== JSON.stringify(want[field])) {
          problems.push(`after "${name}": ${field}\n  golden: ${JSON.stringify(want[field])}\n  actual: ${JSON.stringify(got[field])}`);
        }
      }
    }
  }
  expect(problems).toEqual([]);
}

const E = messageEvent;
let n = 0;
const text = (body: string, msg: Record<string, unknown> = {}) => E({ message_id: `om_t${++n}`, content: JSON.stringify({ text: body }), ...msg });
const post = (body: unknown, msg: Record<string, unknown> = {}) => E({ message_id: `om_p${++n}`, message_type: "post", content: JSON.stringify(body), ...msg });
const typed = (message_type: string, content: unknown, msg: Record<string, unknown> = {}) =>
  E({ message_id: `om_m${++n}`, message_type, content: typeof content === "string" ? content : JSON.stringify(content), ...msg });
const withSender = (event: Record<string, unknown>, sender: Record<string, unknown>) => {
  (event.event as Record<string, unknown>).sender = sender;
  return event;
};
const BOT = { key: "@_user_1", id: { open_id: "ou_bot" }, name: "FakeBot" };
const ZED = { key: "@_user_2", id: { open_id: "ou_u2" }, name: "Zed" };

describe("the direct transport against the fake Feishu, as the Chat SDK transport behaved before it", () => {
  test("text messages: whitespace, markdown, mentions, threads, senders", async () => {
    await expectRecorded([
      { name: "plain", event: text("hello") },
      { name: "whitespace runs collapse, a lone tab or newline stays", event: text("  line one \n line\ttwo   three  \n\n four  ") },
      { name: "markdown is passed through", event: text("*star* _u_ `code` <at id=all> &amp; [x](y) # H1 ~~s~~ <b>bold</b> \\ back") },
      { name: "crlf", event: text("\r\nwindows\r\nlines") },
      { name: "indented line", event: text("a\n    indented") },
      { name: "image markdown in a text message", event: text("![alt](img_v3_x)") },
      { name: "file tag in a text message", event: text('<file key="k" name="n"/>') },
      { name: "bot mention first", event: text("@_user_1 bind ABC234", { mentions: [BOT] }) },
      { name: "bot mention mid", event: text("hey @_user_1 do it", { mentions: [BOT] }) },
      { name: "bot mention twice", event: text("@_user_1 @_user_1 twice", { mentions: [BOT] }) },
      {
        name: "user mention with markdown in the name",
        event: text("hi @_user_2 ok", { mentions: [{ key: "@_user_2", id: { open_id: "ou_u2" }, name: "Z*ed_[x]" }] }),
      },
      {
        name: "mention of everyone and of the bot",
        event: text("@_user_1 @_user_2 everyone", { mentions: [{ key: "@_user_2", id: { open_id: "all" }, name: "所有人" }, BOT] }),
      },
      { name: "bot mention glued to the words around it", event: text("a@_user_1b and \n@_user_1\t c", { mentions: [BOT] }) },
      { name: "everyone mentioned by the all key", event: text("@_all look", { mentions: [{ key: "@_all", id: { open_id: "all" }, name: "所有人" }] }) },
      { name: "`@_all` typed without a mention entry", event: text("@_all look", { mentions: [] }) },
      { name: "mention key nobody declares", event: text("hi @_user_7 ok", { mentions: [] }) },
      { name: "mention without a name keeps its key", event: text("hi @_user_2 ok", { mentions: [{ key: "@_user_2", id: { open_id: "ou_u2" } }] }) },
      { name: "mention with a name only", event: text("hi @_user_2 ok", { mentions: [{ key: "@_user_2", name: "JustName" }] }) },
      {
        name: "mention whose key is not in the text",
        event: text("no placeholder here", { mentions: [{ key: "@_user_5", id: { open_id: "ou_u5" }, name: "Ghost" }] }),
      },
      {
        name: "reply deep in a thread",
        event: E({ message_id: "om_deep", root_id: "om_root", parent_id: "om_mid", content: JSON.stringify({ text: "deep" }) }),
      },
      { name: "reply at the root", event: E({ message_id: "om_tr", root_id: "om_root", parent_id: "", content: JSON.stringify({ text: "tr" }) }) },
      { name: "deleted flag is not filtered", event: E({ message_id: "om_del", content: JSON.stringify({ text: "gone" }), deleted: true }) },
      { name: "direct message", event: E({ message_id: "om_p2p", chat_type: "p2p", content: JSON.stringify({ text: "dm" }) }) },
      {
        name: "the bot's own message is dropped",
        event: withSender(E({ message_id: "om_own", content: JSON.stringify({ text: "from bot" }) }), { sender_id: { open_id: "ou_bot" }, sender_type: "app" }),
      },
      {
        name: "another app's message arrives",
        event: withSender(E({ message_id: "om_oa", content: JSON.stringify({ text: "other app" }) }), {
          sender_id: { open_id: "ou_otherapp" },
          sender_type: "app",
        }),
      },
      {
        name: "another event type is ignored",
        event: { schema: "2.0", header: { event_id: "e_other", event_type: "im.chat.member.bot.added_v1" }, event: { chat_id: "oc_chat" } },
      },
      { name: "content that is not json", event: E({ message_id: "om_tbj", message_type: "text", content: "{not json" }) },
      { name: "content that is an array", event: typed("text", ["a"]) },
      { name: "empty text", event: E({ message_id: "om_et", content: JSON.stringify({ text: "" }) }) },
      {
        name: "no message id is dropped",
        event: {
          schema: "2.0",
          header: { event_id: "e_noid", event_type: "im.message.receive_v1" },
          event: { sender: {}, message: { chat_id: "oc_chat", content: JSON.stringify({ text: "x" }) } },
        },
      },
      {
        name: "no sender is dropped",
        event: {
          schema: "2.0",
          header: { event_id: "e_s", event_type: "im.message.receive_v1" },
          event: { message: { message_id: "om_sm", chat_id: "oc_chat", content: JSON.stringify({ text: "no sender" }) } },
        },
      },
      { name: "no event body", event: { schema: "2.0", header: { event_id: "e_npe", event_type: "im.message.receive_v1" } } },
      { name: "a chat id missing altogether", event: E({ message_id: "om_nx", content: JSON.stringify({ text: "x" }), chat_id: undefined }) },
    ]);
  }, 60_000);

  test("rich text: title, rows, styles, links, ats, media, fallbacks", async () => {
    await expectRecorded([
      { name: "title and rows", event: post({ zh_cn: { title: "Report", content: [[{ tag: "text", text: "row one" }]] } }) },
      {
        name: "two rows join with a newline",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "text", text: "see " },
                { tag: "img", image_key: "img_v3_p1" },
                { tag: "a", text: "link", href: "https://x.example" },
              ],
              [{ tag: "text", text: "second line" }],
            ],
          },
        }),
      },
      {
        name: "at element",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "text", text: "ping " },
                { tag: "at", user_id: "ou_u9", user_name: "Zed" },
                { tag: "text", text: " now" },
              ],
            ],
          },
        }),
      },
      {
        name: "at without a name",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "at", user_id: "ou_u9", user_name: "" },
                { tag: "text", text: " hi" },
              ],
            ],
          },
        }),
      },
      {
        name: "at everyone",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "at", user_id: "all", user_name: "所有人" },
                { tag: "text", text: " go" },
              ],
            ],
          },
        }),
      },
      {
        name: "at the bot by element stays",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "at", user_id: "ou_bot", user_name: "FakeBot" },
                { tag: "text", text: " go" },
              ],
            ],
          },
        }),
      },
      { name: "at with a style", event: post({ zh_cn: { title: "", content: [[{ tag: "at", user_id: "ou_1", user_name: "N", style: ["bold"] }]] } }) },
      {
        name: "mention keys inside a post",
        event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "hi @_user_1 there @_user_2 ok" }]] } }, { mentions: [BOT, ZED] }),
      },
      {
        name: "emoji element is dropped",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "text", text: "hi" },
                { tag: "emoji", emoji_type: "SMILE" },
              ],
            ],
          },
        }),
      },
      {
        name: "media in a post",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "text", text: "attached" },
                { tag: "media", file_key: "file_v3_p2", file_name: "a.txt" },
                { tag: "media", file_key: "file_v3_p3", file_name: "clip.mp4" },
              ],
            ],
          },
        }),
      },
      { name: "empty rows are skipped", event: post({ zh_cn: { title: "", content: [[], [{ tag: "text", text: "b" }], []] } }) },
      { name: "title with padded spaces", event: post({ zh_cn: { title: "  T  ", content: [[{ tag: "text", text: "x" }]] } }) },
      { name: "title without rows", event: post({ zh_cn: { title: "T", content: [] } }) },
      {
        name: "styles",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "text", text: "a", style: ["bold"] },
                { tag: "text", text: "b", style: ["italic"] },
                { tag: "text", text: "c", style: ["underline"] },
                { tag: "text", text: "d", style: ["strikethrough"] },
                { tag: "text", text: "e", style: ["lineThrough"] },
                { tag: "text", text: "f", style: ["bold", "italic"] },
                { tag: "text", text: "g", style: ["bold", "underline", "strikethrough"] },
                { tag: "text", text: "h", style: ["link", "bgRed"] },
              ],
            ],
          },
        }),
      },
      {
        name: "links",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "a", text: "T", href: "https://h.example/p?a=1&b=2" },
                { tag: "a", text: "U", href: "" },
                { tag: "a", href: "https://h.example" },
                { tag: "a", text: "V", href: "https://h.example/x(1)" },
              ],
            ],
          },
        }),
      },
      {
        name: "hr and code block",
        event: post({
          zh_cn: {
            title: "",
            content: [[{ tag: "text", text: "a" }, { tag: "hr" }, { tag: "code_block", text: "x=1", language: "js" }, { tag: "text", text: "after" }]],
          },
        }),
      },
      { name: "hr alone", event: post({ zh_cn: { title: "", content: [[{ tag: "hr" }]] } }) },
      { name: "md element", event: post({ zh_cn: { title: "", content: [[{ tag: "md", text: "**raw** md" }]] } }) },
      { name: "text with a newline inside", event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "a\nb  c" }]] } }) },
      { name: "locale other than zh", event: post({ ja_jp: { title: "JP", content: [[{ tag: "text", text: "nihongo" }]] } }) },
      { name: "zh unusable, en used", event: post({ zh_cn: "bad", en_us: { title: "", content: [[{ tag: "text", text: "en" }]] } }) },
      {
        name: "zh preferred over en",
        event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "zh" }]] }, en_us: { title: "", content: [[{ tag: "text", text: "en" }]] } }),
      },
      { name: "content that is not json", event: E({ message_id: "om_pbj", message_type: "post", content: "{not json" }) },
      { name: "no locale", event: post({}) },
      { name: "content is not rows", event: post({ zh_cn: { title: "", content: "oops" } }) },
      { name: "a row is not a list", event: post({ zh_cn: { title: "", content: [{ tag: "text", text: "flat" }] } }) },
      { name: "img without a key", event: post({ zh_cn: { title: "", content: [[{ tag: "img" }]] } }) },
      { name: "media without a key", event: post({ zh_cn: { title: "", content: [[{ tag: "media", file_name: "n1" }]] } }) },
      { name: "unknown element with text", event: post({ zh_cn: { title: "", content: [[{ tag: "foo", text: "x" }]] } }) },
      { name: "unknown element alone", event: post({ zh_cn: { title: "", content: [[{ tag: "foo" }]] } }) },
      { name: "text element without text", event: post({ zh_cn: { title: "", content: [[{ tag: "text" }, { tag: "text", text: "y" }]] } }) },
    ]);
  }, 60_000);

  test("other message types and malformed events", async () => {
    await expectRecorded([
      { name: "image", event: typed("image", { image_key: "img_v3_abc" }) },
      { name: "file", event: typed("file", { file_key: "file_v3_x", file_name: "report.pdf" }) },
      { name: "file without a name", event: typed("file", { file_key: "k" }) },
      { name: "file with an empty name", event: typed("file", { file_key: "k", file_name: "" }) },
      { name: "file without a key", event: typed("file", { file_key: "", file_name: "x" }) },
      { name: "image without a key", event: typed("image", {}) },
      { name: "sticker", event: typed("sticker", { file_key: "img_v3_sticker" }) },
      { name: "audio", event: typed("audio", { file_key: "file_v3_au" }) },
      { name: "video", event: typed("video", { file_key: "file_v3_v", image_key: "img_v3_vt" }) },
      { name: "media", event: typed("media", { file_key: "file_v3_m", file_name: "m.mov" }) },
      { name: "merge_forward", event: typed("merge_forward", { title: "t" }) },
      { name: "share_chat", event: typed("share_chat", { chat_id: "oc_other" }) },
      { name: "share_user", event: typed("share_user", { user_id: "ou_x" }) },
      { name: "location", event: typed("location", { name: "here", latitude: 1, longitude: 2 }) },
      { name: "interactive", event: typed("interactive", { schema: "2.0" }) },
      { name: "system", event: typed("system", { template: "x" }) },
      { name: "img", event: typed("img", { image_key: "img_v3_i" }) },
      { name: "unknown type", event: typed("holography", { x: 1 }) },
    ]);
  }, 60_000);

  test("a message the gateway delivers twice arrives once", async () => {
    const event = E({ message_id: "om_redeliv", content: JSON.stringify({ text: "once?" }) }, { event_id: "e_redeliv" });
    await expectRecorded([
      { name: "first delivery", event },
      { name: "same event again", event },
      {
        name: "same message id under a new event id",
        event: E({ message_id: "om_redeliv", content: JSON.stringify({ text: "once?" }) }, { event_id: "e_other" }),
      },
      { name: "a new message id", event: E({ message_id: "om_redeliv2", content: JSON.stringify({ text: "twice?" }) }, { event_id: "e_third" }) },
    ]);
  }, 60_000);

  test("rich text: empty posts, unreadable elements, attachments, at keys, md elements", async () => {
    await expectRecorded([
      { name: "zero rows", event: post({ zh_cn: { title: "", content: [] } }) },
      { name: "zero rows with a title", event: post({ zh_cn: { title: "T", content: [] } }) },
      { name: "only an emoji", event: post({ zh_cn: { title: "", content: [[{ tag: "emoji", emoji_type: "SMILE" }]] } }) },
      { name: "a title and only an emoji", event: post({ zh_cn: { title: "T", content: [[{ tag: "emoji", emoji_type: "SMILE" }]] } }) },
      { name: "only an image", event: post({ zh_cn: { title: "", content: [[{ tag: "img", image_key: "img_v3_o" }]] } }) },
      { name: "a title and only an image", event: post({ zh_cn: { title: "T", content: [[{ tag: "img", image_key: "img_v3_o" }]] } }) },
      { name: "only a file", event: post({ zh_cn: { title: "", content: [[{ tag: "media", file_key: "f_o" }]] } }) },
      { name: "an empty text element", event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "" }]] } }) },
      {
        name: "an image without a key between text",
        event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "a" }, { tag: "img" }, { tag: "text", text: "b" }]] } }),
      },
      { name: "a file without a key before text", event: post({ zh_cn: { title: "", content: [[{ tag: "media" }, { tag: "text", text: "b" }]] } }) },
      {
        name: "an unknown element alone after text",
        event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "a" }, { tag: "foo" }, { tag: "text", text: "b" }]] } }),
      },
      {
        name: "a row that is an object is skipped",
        event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "a" }], { tag: "text", text: "b" }] } }),
      },
      {
        name: "attachment zone",
        event: post({
          zh_cn: { title: "Files", content: [[{ tag: "text", text: "see attached" }]] },
          files: [{ file_key: "file_v3_a1", file_name: "a.pdf" }, { file_key: "fld_1", file_name: "dir", is_folder: true }, { file_key: "" }],
        }),
      },
      { name: "no locale but attachments", event: post({ files: [{ file_key: "file_v3_a2" }] }) },
      {
        name: "content_v2 preferred",
        event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "v1" }]], content_v2: [[{ tag: "text", text: "v2" }]] } }),
      },
      {
        name: "at whose id is a declared mention of the bot",
        event: post(
          {
            zh_cn: {
              title: "",
              content: [
                [
                  { tag: "at", user_id: "ou_bot" },
                  { tag: "text", text: " go" },
                ],
              ],
            },
          },
          { mentions: [BOT] },
        ),
      },
      {
        name: "at whose id is a declared mention of a user",
        event: post(
          {
            zh_cn: {
              title: "",
              content: [
                [
                  { tag: "at", user_id: "ou_u2" },
                  { tag: "text", text: " go" },
                ],
              ],
            },
          },
          { mentions: [ZED] },
        ),
      },
      {
        name: "at everyone by another spelling",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "at", user_id: "all_members" },
                { tag: "text", text: " x" },
              ],
            ],
          },
        }),
      },
      {
        name: "md with at tags and an image outside a fence",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                {
                  tag: "md",
                  text: 'hi <at user_id="ou_u9">Zed</at> and <at user_id="all">all</at> ![pic](img_v3_md) ```<at user_id="ou_1">In Fence</at>``` after ![p2](img_v3_md2)',
                },
              ],
            ],
          },
        }),
      },
      { name: "md with an unclosed fence", event: post({ zh_cn: { title: "", content: [[{ tag: "md", text: "```js <at user_id=ou_2>X</at>" }]] } }) },
      { name: "code_inline style", event: post({ zh_cn: { title: "", content: [[{ tag: "text", text: "x", style: ["bold", "codeInline"] }]] } }) },
      {
        name: "a link with an empty text",
        event: post({
          zh_cn: {
            title: "",
            content: [
              [
                { tag: "a", text: "", href: "https://h.example" },
                { tag: "text", text: "|" },
              ],
            ],
          },
        }),
      },
      { name: "a numeric title", event: post({ zh_cn: { title: 42, content: [[{ tag: "text", text: "x" }]] } }) },
      { name: "a title that is only spaces", event: post({ zh_cn: { title: "   ", content: [[{ tag: "text", text: "x" }]] } }) },
    ]);
  }, 60_000);

  test("other types with their own converters, and merged forwards with content", async () => {
    const item = (id: string, type: string, content: unknown, over: Record<string, unknown> = {}) => ({
      message_id: id,
      msg_type: type,
      body: { content: typeof content === "string" ? content : JSON.stringify(content) },
      create_time: "1799000000000",
      sender: { id: "ou_u1", sender_type: "user" },
      ...over,
    });
    await expectRecorded([
      { name: "audio", event: typed("audio", { file_key: "file_v3_au", duration: 65000 }) },
      { name: "audio without a key", event: typed("audio", {}) },
      { name: "video with a name", event: typed("video", { file_key: "file_v3_v", file_name: "clip.mov", duration: 2500, image_key: "img_v3_vt" }) },
      { name: "sticker without a key", event: typed("sticker", {}) },
      { name: "system with a template", event: typed("system", { template: "{name} joined {n} chats", name: "Zed", n: ["a", "b"], other: 5 }) },
      { name: "system without a template", event: typed("system", {}) },
      { name: "vote", event: typed("vote", { topic: "Lunch?", options: ["A", "B"] }) },
      { name: "todo", event: typed("todo", { summary: { title: "Ship", content: [[{ tag: "text", text: "the thing" }]] }, due_time: "1799000000000" }) },
      { name: "folder", event: typed("folder", { file_key: "fld_x", file_name: "docs" }) },
      { name: "hongbao", event: typed("hongbao", { text: "恭喜发财" }) },
      { name: "video chat", event: typed("video_chat", { topic: "Standup", meet_number: "123456", start_time: "1799000000000" }) },
      { name: "calendar", event: typed("calendar", { summary: "Review", start_time: "1799000000000", end_time: "1799003600000" }) },
      {
        name: "a card with text",
        event: typed("interactive", {
          schema: "2.0",
          header: { title: { tag: "plain_text", content: "Build failed" } },
          body: {
            elements: [
              { tag: "markdown", content: "**main** broke" },
              { tag: "button", text: { tag: "plain_text", content: "Retry" } },
              { tag: "markdown", content: "**main** broke" },
            ],
          },
        }),
      },
      { name: "a card without text", event: typed("interactive", { schema: "2.0" }) },
      { name: "content that is not json", event: typed("interactive", "{not json") },
      {
        name: "a merged forward with messages",
        before: (fake) =>
          fake.forwards.set("om_mf_full", [
            item("om_mf_full", "merge_forward", {}),
            item("om_s1", "text", { text: "first" }, { upper_message_id: "om_mf_full" }),
            item("om_s2", "image", { image_key: "img_v3_f" }, { upper_message_id: "om_mf_full" }),
            item("om_s3", "text", { text: "reply" }, { upper_message_id: "om_s1" }),
          ]),
        event: typed("merge_forward", {}, { message_id: "om_mf_full" }),
      },
      {
        name: "a merged forward with nothing to show",
        before: (fake) => fake.forwards.set("om_mf_empty", []),
        event: typed("merge_forward", {}, { message_id: "om_mf_empty" }),
      },
      { name: "an unknown type with a text", event: typed("holography", { text: "holo text" }) },
    ]);
  }, 60_000);

  test("random text and rich-text messages, seeded so a disagreement replays", async () => {
    // mulberry32: the seed in the name makes a failure reproducible.
    const seed = 0x5eed2026;
    let state = seed;
    const rnd = () => {
      state = (state + 0x6d2b79f5) >>> 0;
      let t = state;
      t = Math.imul(t ^ (t >>> 15), t | 1);
      t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
    const pick = <T>(items: readonly T[]): T => items[Math.floor(rnd() * items.length)]!;
    const alphabet = [..."abAB01 \t\n\r*_-[]()~`#>+.|\\:\"'!&<>/{}@$%^=?;, 中文😀👍🏽\u00a0\u3000\u200b@_user_1 @_user_2"];
    const words = () => Array.from({ length: Math.floor(rnd() * 40) }, () => pick(alphabet)).join("");
    const mentions = [
      BOT,
      ZED,
      { key: "@_user_9", id: { open_id: "ou_u9" }, name: "Z*ed_[x]" },
      { key: "@_user_5", name: "NameOnly" },
      { key: "@_user_6", id: { open_id: "ou_bot" } },
    ];
    const styles = ["bold", "italic", "underline", "strikethrough", "lineThrough", "link"];
    const element = (): Record<string, unknown> => {
      switch (pick(["text", "md", "a", "at", "img", "media", "emoji", "text", "text"])) {
        case "text":
        case "md":
          return {
            tag: pick(["text", "md"]),
            text: rnd() < 0.4 ? `${words()} ${pick(["", "@_user_1", "@_user_2", "@_user_9", "@_user_5"])} ${words()}` : words(),
            ...(rnd() < 0.3 ? { style: [pick(styles), pick(styles)] } : {}),
          };
        case "a":
          return { tag: "a", text: words(), ...(rnd() < 0.8 ? { href: `https://h.example/${words()}` } : {}) };
        case "at":
          return {
            tag: "at",
            ...(rnd() < 0.8 ? { user_id: pick(["ou_1", "ou_bot", "all"]) } : {}),
            ...(rnd() < 0.8 ? { user_name: words().slice(0, 6) } : {}),
          };
        case "img":
          return { tag: "img", ...(rnd() < 0.85 ? { image_key: `img_v3_${Math.floor(rnd() * 1000)}` } : {}) };
        case "media":
          return {
            tag: "media",
            ...(rnd() < 0.85 ? { file_key: `file_v3_${Math.floor(rnd() * 1000)}` } : {}),
            ...(rnd() < 0.5 ? { file_name: `${words().slice(0, 5)}.bin` } : {}),
          };
        default:
          return { tag: "emoji", emoji_type: "SMILE" };
      }
    };
    const steps: Step[] = [];
    for (let i = 0; i < 90; i++) {
      const messageId = `om_r${i}`;
      if (i % 3 === 0) {
        steps.push({
          name: `text ${i}`,
          event: E({
            message_id: messageId,
            content: JSON.stringify({
              text: rnd() < 0.5 ? `${words()} ${pick(["", "@_user_1", "@_user_2", "@_user_9", "@_user_5", "@_user_6"])} ${words()}` : words(),
            }),
            ...(rnd() < 0.7 ? { mentions } : {}),
          }),
        });
        continue;
      }
      const rows = Array.from({ length: Math.floor(rnd() * 3) }, () => Array.from({ length: Math.floor(rnd() * 4) }, element));
      const locale = { ...(rnd() < 0.5 ? { title: words().slice(0, 8) } : {}), content: rows };
      steps.push({
        name: `post ${i}`,
        event: E({
          message_id: messageId,
          message_type: "post",
          content: JSON.stringify(rnd() < 0.2 ? { en_us: locale } : { zh_cn: locale }),
          ...(rnd() < 0.3 ? { mentions } : {}),
        }),
      });
    }
    await expectRecorded(steps);
  }, 120_000);

  test("outbound: text, cards, replies", async () => {
    await expectRecorded([
      { name: "postText reply", call: (t) => t.postText("oc_chat", "hi there", "om_in_1") },
      { name: "postText top-level", call: (t) => t.postText("oc_chat", "top level") },
      { name: "postText with markdown and a newline", call: (t) => t.postText("oc_chat", "a\nb <at id=all> & *md*") },
      { name: "postText empty", call: (t) => t.postText("oc_chat", "") },
      { name: "postText without a chat", call: (t) => t.postText("", "x") },
      {
        name: "postCard with everything",
        call: (t) => t.postCard("oc_chat", { title: "🔴 Blocked", paragraphs: ["line *1*", "<x> & y"], code: "a\nb", footer: "foot" }),
      },
      { name: "postCard as a reply", call: (t) => t.postCard("oc_chat", { title: "T", paragraphs: ["p"] }, "om_in_1") },
      { name: "postCard without a title", call: (t) => t.postCard("oc_chat", { paragraphs: ["only body"] }) },
      { name: "postCard with only a title", call: (t) => t.postCard("oc_chat", { title: "JustTitle", paragraphs: [] }) },
      { name: "postCard with only code", call: (t) => t.postCard("oc_chat", { paragraphs: [], code: "x=1" }) },
      { name: "postCard with a title and code", call: (t) => t.postCard("oc_chat", { title: "T", paragraphs: [], code: "c" }) },
      { name: "postCard empty", call: (t) => t.postCard("oc_chat", { title: "", paragraphs: [] }) },
      { name: "postCard with only a footer", call: (t) => t.postCard("oc_chat", { paragraphs: [], footer: "> provenance" }) },
    ]);
  }, 60_000);

  test("outbound: reactions, identity, labels, files, downloads", async () => {
    const path = join(mkdtempSync(join(tmpdir(), "rlb-diff-file-")), "note.txt");
    await Bun.write(path, "file body");
    const chats = (fake: FakeFeishu) => {
      fake.chats.set("oc_p2p", { name: "", chat_mode: "p2p" });
      fake.chats.set("oc_err", { code: 99991663, msg: "no permission" });
    };
    await expectRecorded([
      { name: "react", before: chats, call: (t) => t.react("oc_chat", "om_in_1", "OK") },
      { name: "react by short name", call: (t) => t.react("oc_chat", "om_in_1", "thumbs_up") },
      { name: "react with an emoji", call: (t) => t.react("oc_chat", "om_in_1", "👍") },
      { name: "react with a lowercase word", call: (t) => t.react("oc_chat", "om_in_1", "notanemoji") },
      { name: "unreact", call: (t) => t.removeReact("oc_chat", "om_in_1", "OK") },
      { name: "unreact again", call: (t) => t.removeReact("oc_chat", "om_in_1", "OK") },
      { name: "unreact by short name", call: (t) => t.removeReact("oc_chat", "om_in_1", "thumbs_up") },
      { name: "botName", call: (t) => t.botName!() },
      { name: "botOpenId", call: (t) => t.botOpenId!() },
      { name: "chatLabel group", call: (t) => t.chatLabel!("oc_chat") },
      { name: "chatLabel direct message", call: (t) => t.chatLabel!("oc_p2p") },
      { name: "chatLabel refused", call: (t) => t.chatLabel!("oc_err") },
      { name: "chatLabel group again (cached or not)", call: (t) => t.chatLabel!("oc_chat") },
      { name: "postFile", call: (t) => t.postFile!("oc_chat", path) },
      { name: "fetchResources", call: (t) => t.fetchResources!("om_im", [{ type: "image", fileKey: "img_v3_abc" }]) },
    ]);
  }, 60_000);

  test("the transport says whether it is connected, when Feishu last spoke to it, and how often it had to find its way back", async () => {
    const fake = await startFakeFeishu();
    const inboxDir = mkdtempSync(join(tmpdir(), "rlb-lark-health-"));
    const logs: string[] = [];
    const t = createLarkDirectTransport({
      appId: "cli_0000000000BEEF01",
      appSecret: "sec",
      domain: fake.domain as never,
      userName: "fake-bot",
      inboxDir,
      log: (m) => void logs.push(m),
    });
    try {
      await t.start();
      expect(t.health!()).toMatchObject({ connected: true, reconnects: 0 });
      const readyAt = t.health!().lastActivityAt!;
      await Bun.sleep(10);
      fake.push(messageEvent({ message_id: "om_h1", content: JSON.stringify({ text: "hi" }) }));
      await Bun.sleep(120);
      const spokeAt = t.health!().lastActivityAt!;
      expect(spokeAt).toBeGreaterThan(readyAt); // the event itself counts as activity
      fake.dropConnections();
      for (let i = 0; i < 150 && fake.wsConnections() === 0; i++) await Bun.sleep(20);
      await Bun.sleep(150);
      expect(t.health!()).toMatchObject({ connected: true, reconnects: 1 });
      expect(t.health!().lastActivityAt!).toBeGreaterThan(spokeAt);
      expect(logs).toEqual(expect.arrayContaining(["飞书长连接断开，重连中", "飞书长连接已恢复"]));
    } finally {
      await t.stop();
      await fake.stop();
    }
  }, 30_000);
});
