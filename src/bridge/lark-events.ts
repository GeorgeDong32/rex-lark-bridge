import type { ResourceRef } from "./lark-resources.ts";
import type { CardSpec } from "./cards.ts";
import type { InboundMessage } from "./transport.ts";

/** A parsed Feishu payload: an object with string keys, whatever the schema says. */
type Json = Record<string, unknown>;
const obj = (v: unknown): Json | null => (v !== null && typeof v === "object" && !Array.isArray(v) ? (v as Json) : null);
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);
const str = (v: unknown): string => (typeof v === "string" ? v : "");
/** A string or a number as Feishu prints it; anything else as nothing. */
const scalar = (v: unknown): string => (typeof v === "string" || typeof v === "number" ? String(v) : "");
const safeParse = (raw: unknown): unknown => {
  if (!raw || typeof raw !== "string") return undefined;
  try {
    return JSON.parse(raw) as unknown;
  } catch {
    return undefined;
  }
};
const escapeAttr = (s: string): string => s.replace(/"/g, "&quot;");
const escapeRegex = (s: string): string => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

// ---- mentions: Feishu puts a placeholder key in the text and describes it in `mentions` ----

interface Mention {
  key: string;
  openId?: string;
  userId?: string;
  name?: string;
  isBot: boolean;
}
interface Mentions {
  byKey: Map<string, Mention>;
  byOpenId: Map<string, Mention>;
  /** Everyone named, `@_all` excepted. */
  named: Mention[];
}
/** Null when `mentions` is not a list: such a message cannot be read. */
function extractMentions(raw: unknown, botOpenId: string | undefined): Mentions | null {
  if (raw !== undefined && raw !== null && !Array.isArray(raw)) return null;
  const out: Mentions = { byKey: new Map(), byOpenId: new Map(), named: [] };
  for (const m of list(raw)) {
    const r = obj(m);
    const key = str(r?.key);
    if (!r || !key) continue;
    if (key === "@_all") {
      out.byKey.set(key, { key, name: r.name as string | undefined, isBot: false });
      continue;
    }
    const id = obj(r.id);
    const openId = str(id?.open_id);
    const info: Mention = {
      key,
      openId: openId || undefined,
      userId: id?.user_id as string | undefined,
      name: r.name as string | undefined,
      isBot: Boolean(botOpenId && openId === botOpenId),
    };
    out.byKey.set(key, info);
    if (openId) out.byOpenId.set(openId, info);
    out.named.push(info);
  }
  return out;
}
/** The placeholders become names; the bot's own name goes, with a space on either side. */
function resolveMentions(content: string, mentions: Mentions): string {
  if (!content || mentions.byKey.size === 0) return content;
  let out = content;
  for (const [key, info] of mentions.byKey) {
    if (info.isBot) {
      out = out.replace(new RegExp(`\\s?${escapeRegex(key)}\\s?`, "g"), " ");
      continue;
    }
    out = out.split(key).join(info.name ? `@${info.name}` : key);
  }
  return out.replace(/[ \t]{2,}/g, " ").trim();
}

// ---- converters: one per message type, the text and resources a message carries ----

/** Everything a resource is on the wire; the bridge downloads images and files only. */
export type LarkResource = {
  type: "image" | "file" | "audio" | "video" | "sticker";
  fileKey: string;
  fileName?: string;
  durationMs?: unknown;
  coverImageKey?: string;
};
interface Converted {
  content: string;
  resources: LarkResource[];
}
interface ConvertContext {
  messageId: string;
  mentions: Mentions;
  /** The messages a merged forward carries (`im.v1.message.get`); absent, the forward shows as a placeholder. */
  fetchSubMessages?: (messageId: string) => Promise<unknown[]>;
}

function formatDuration(ms: unknown): string | undefined {
  if (ms == null || !Number.isFinite(ms as number) || (ms as number) < 0) return undefined;
  const n = ms as number;
  if (n < 1e3) return `${Math.round(n)}ms`;
  if (n % 1e3 === 0) return `${n / 1e3}s`;
  return `${(n / 1e3).toFixed(1)}s`;
}
/** Feishu shows Beijing time; the forwarded-message header is printed the way the client shows it. */
const beijing = (n: number): Date => new Date(n + 8 * 36e5);
const pad = (n: number): string => String(n).padStart(2, "0");
function millisToDatetime(ms: unknown): string | undefined {
  if (ms == null) return undefined;
  const n = typeof ms === "string" ? parseInt(ms, 10) : (ms as number);
  if (!Number.isFinite(n) || n <= 0) return undefined;
  const d = beijing(n);
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())} ${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;
}
function formatRFC3339Beijing(ms: number): string {
  const d = beijing(ms);
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}T${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}:${pad(d.getUTCSeconds())}+08:00`;
}
const indentLines = (text: string, indent: string): string =>
  text
    .split("\n")
    .map((line) => `${indent}${line}`)
    .join("\n");

/** Styles wrap in a fixed order, emphasis innermost. */
function applyStyle(text: string, style: unknown): string {
  const s = list(style);
  if (!s.length) return text;
  let out = text;
  if (s.includes("bold")) out = `**${out}**`;
  if (s.includes("italic")) out = `*${out}*`;
  if (s.includes("underline")) out = `<u>${out}</u>`;
  if (s.includes("lineThrough") || s.includes("strikethrough")) out = `~~${out}~~`;
  if (s.includes("codeInline") || s.includes("code")) out = `\`${out}\``;
  return out;
}

const LOCALE_PRIORITY = ["zh_cn", "en_us", "ja_jp"];
function unwrapLocale(parsed: Json): Json | undefined {
  if ("title" in parsed || "content" in parsed) return parsed;
  for (const loc of LOCALE_PRIORITY) {
    const hit = obj(parsed[loc]);
    if (hit) return hit;
  }
  const first = Object.values(parsed).find((v) => obj(v) !== null);
  return obj(first) ?? undefined;
}
/** The attachment zone of a post (`files`): entries without a usable key are skipped. */
function topLevelAttachments(parsed: Json): { fileKey: string; fileName?: string; isFolder: boolean }[] {
  const out: { fileKey: string; fileName?: string; isFolder: boolean }[] = [];
  for (const f of list(parsed.files)) {
    const rec = obj(f);
    if (!rec || typeof rec.file_key !== "string" || !rec.file_key) continue;
    out.push({ fileKey: rec.file_key, fileName: typeof rec.file_name === "string" ? rec.file_name : undefined, isFolder: rec.is_folder === true });
  }
  return out;
}

const atMentionRe = /<at(\s+)user_id(\s*)=(\s*)"(.*?)">(.*?)<\/at>/g;
const imageKeyRe = /!\[(.*?)\]\(([^)]+)\)/g;
/** An `md` element is markdown; `<at>` tags become names and images become resources outside code fences. */
function processMdText(text: string, resources: LarkResource[]): string {
  const parts = text.split("```");
  const total = parts.length;
  for (const [i, part] of parts.entries()) {
    let inside = i % 2 === 1;
    if (inside && total % 2 === 0 && i === total - 1) inside = false;
    if (inside) continue;
    parts[i] = part.replace(atMentionRe, (_match, _sp1, _sp2, _sp3, userId: string, name: string) => {
      if (userId === "all" || userId === "all_members") return "@all";
      return name ? `@${name}` : `@${userId}`;
    });
    imageKeyRe.lastIndex = 0;
    for (let m = imageKeyRe.exec(parts[i]!); m !== null; m = imageKeyRe.exec(parts[i]!)) {
      if (m[2]) resources.push({ type: "image", fileKey: m[2] });
    }
  }
  return parts.join("```");
}

function renderElement(el: unknown, ctx: ConvertContext, resources: LarkResource[]): string {
  const e = obj(el);
  if (!e) return "";
  switch (e.tag) {
    case "text":
      return applyStyle(str(e.text), e.style);
    case "a": {
      const label = e.text ?? e.href ?? "";
      return e.href ? `[${scalar(label)}](${scalar(e.href)})` : scalar(label);
    }
    case "at": {
      const userId = str(e.user_id);
      if (userId === "all" || userId === "all_members") return "@all";
      const info = ctx.mentions.byOpenId.get(userId);
      if (info) return info.key;
      return str(e.user_name) ? `@${str(e.user_name)}` : `@${userId}`;
    }
    case "img":
      if (str(e.image_key)) {
        resources.push({ type: "image", fileKey: str(e.image_key) });
        return `![image](${str(e.image_key)})`;
      }
      return "";
    case "media":
      if (str(e.file_key)) {
        resources.push({ type: "file", fileKey: str(e.file_key) });
        return `<file key="${str(e.file_key)}"/>`;
      }
      return "";
    case "code_block":
      return `\n\`\`\`${str(e.language)}\n${str(e.text)}\n\`\`\`\n`;
    case "hr":
      return "\n---\n";
    case "md":
      return processMdText(str(e.text), resources);
    default:
      return str(e.text);
  }
}

const placeholder = "[rich text message]";
const rich: Converted = { content: placeholder, resources: [] };
function convertPost(raw: unknown, ctx: ConvertContext): Converted {
  const parsed = safeParse(raw);
  const p = obj(parsed);
  if (!p) return rich;
  const attachments = topLevelAttachments(p);
  const body = unwrapLocale(p);
  if (!body && attachments.length === 0) return rich;
  const v2 = list(body?.content_v2);
  const paragraphs = v2.length ? v2 : list(body?.content);
  const resources: LarkResource[] = [];
  const lines: string[] = [];
  if (body?.title) lines.push(`**${str(body.title) || scalar(body.title)}**`, "");
  for (const paragraph of paragraphs) {
    if (!Array.isArray(paragraph)) continue;
    lines.push(paragraph.map((el) => renderElement(el, ctx, resources)).join(""));
  }
  for (const att of attachments) {
    lines.push(`<${att.isFolder ? "folder" : "file"} key="${escapeAttr(att.fileKey)}"${att.fileName ? ` name="${escapeAttr(att.fileName)}"` : ""}/>`);
    if (!att.isFolder) resources.push({ type: "file", fileKey: att.fileKey, fileName: att.fileName });
  }
  return { content: lines.join("\n").trim() || placeholder, resources };
}

function walkCard(node: unknown, out: string[]): void {
  if (node == null || typeof node !== "object") return;
  if (Array.isArray(node)) {
    for (const child of node) walkCard(child, out);
    return;
  }
  const n = node as Json;
  const tag = str(n.tag);
  if (tag === "plain_text" || tag === "lark_md" || tag === "markdown") {
    if (typeof n.content === "string") out.push(n.content);
    return;
  }
  const headerTitle = obj(n.header)?.title;
  if (headerTitle) walkCard(headerTitle, out);
  if (n.text) walkCard(n.text, out);
  if (tag === "button" && n.text) walkCard(n.text, out);
  if (n.label) walkCard(n.label, out);
  if (n.placeholder) walkCard(n.placeholder, out);
  for (const opt of list(n.options)) walkCard(obj(opt)?.text, out);
  for (const key of ["elements", "fields", "actions", "columns"]) for (const el of list(n[key])) walkCard(el, out);
  if (n.body) walkCard(n.body, out);
}
function convertInteractive(raw: unknown): Converted {
  const p = obj(safeParse(raw));
  if (!p) return { content: "[interactive card]", resources: [] };
  const pieces: string[] = [];
  walkCard(p, pieces);
  const seen = new Set<string>();
  const out: string[] = [];
  for (const piece of pieces) {
    const key = piece.trim();
    if (!key || seen.has(key)) continue;
    seen.add(key);
    out.push(piece);
  }
  return { content: out.join("\n") || "[interactive card]", resources: [] };
}

const MAX_FORWARDED = 50;
/** A merged forward: the messages it carries, fetched and printed as a tree under `<forwarded_messages>`. */
async function convertMergeForward(_raw: unknown, ctx: ConvertContext): Promise<Converted> {
  if (!ctx.fetchSubMessages) return { content: "<forwarded_messages/>", resources: [] };
  let items: unknown[];
  try {
    items = await ctx.fetchSubMessages(ctx.messageId);
  } catch {
    return { content: '<forwarded_messages status="fetch_failed"/>', resources: [] };
  }
  if (!items.length) return { content: "<forwarded_messages/>", resources: [] };
  const capped = items.slice(0, MAX_FORWARDED);
  return formatSubTree(ctx.messageId, buildChildrenMap(capped, ctx.messageId), ctx, items.length > MAX_FORWARDED);
}
function buildChildrenMap(items: unknown[], rootId: string): Map<string, Json[]> {
  const map = new Map<string, Json[]>();
  for (const it of items) {
    const item = obj(it);
    if (!item) continue;
    if (item.message_id === rootId && !item.upper_message_id) continue;
    const pid = str(item.upper_message_id) || rootId;
    const arr = map.get(pid) ?? [];
    arr.push(item);
    map.set(pid, arr);
  }
  for (const arr of map.values()) arr.sort((a, b) => parseInt(String(a.create_time ?? "0"), 10) - parseInt(String(b.create_time ?? "0"), 10));
  return map;
}
/** A forward that lists itself among its own messages (garbage from the API) is cut off rather than followed for ever. */
const MAX_FORWARD_DEPTH = 20;
async function formatSubTree(parentId: string, map: Map<string, Json[]>, ctx: ConvertContext, truncated = false, depth = 0): Promise<Converted> {
  const children = depth < MAX_FORWARD_DEPTH ? map.get(parentId) : undefined;
  if (!children?.length) return { content: "<forwarded_messages/>", resources: [] };
  const parts: string[] = [];
  const resources: LarkResource[] = [];
  for (const item of children) {
    try {
      const sub = await renderItem(item, map, ctx, depth + 1);
      if (sub.content) parts.push(sub.content);
      resources.push(...sub.resources);
    } catch {
      // one unreadable message leaves the others readable
    }
  }
  if (!parts.length) return { content: "<forwarded_messages/>", resources };
  return { content: `<forwarded_messages>\n${parts.join("\n")}${truncated ? "\n... (truncated)" : ""}\n</forwarded_messages>`, resources };
}
async function renderItem(item: Json, map: Map<string, Json[]>, ctx: ConvertContext, depth: number): Promise<Converted> {
  const msgType = str(item.msg_type) || "text";
  const senderId = str(obj(item.sender)?.id) || "unknown";
  const createMs = parseInt(String(item.create_time ?? "0"), 10);
  const timestamp = createMs > 0 ? formatRFC3339Beijing(createMs) : "unknown";
  let content: string;
  let resources: LarkResource[] = [];
  if (msgType === "merge_forward") {
    const nested = await formatSubTree(str(item.message_id), map, ctx, false, depth);
    content = nested.content;
    resources = nested.resources;
  } else {
    const converted = await dispatchConvert(obj(item.body)?.content ?? "{}", msgType, ctx);
    content = converted.content;
    resources = converted.resources;
  }
  return { content: `[${timestamp}] ${senderId}:\n${indentLines(content, "    ")}`, resources };
}

function calendarLines(raw: unknown): string {
  const parsed = obj(safeParse(raw));
  if (!parsed) return "[calendar event]";
  const lines: string[] = [];
  if (parsed.summary) lines.push(`📅 ${str(parsed.summary)}`);
  const start = millisToDatetime(parsed.start_time);
  const end = millisToDatetime(parsed.end_time);
  if (start && end) lines.push(`🕙 ${start} ~ ${end}`);
  else if (start) lines.push(`🕙 ${start}`);
  return lines.length ? lines.join("\n") : "[calendar event]";
}

type Converter = (raw: unknown, ctx: ConvertContext) => Converted | Promise<Converted>;
const converters = new Map<string, Converter>([
  ["text", (raw) => ({ content: str(obj(safeParse(raw))?.text), resources: [] })],
  ["post", convertPost],
  [
    "image",
    (raw) => {
      const key = str(obj(safeParse(raw))?.image_key);
      return key ? { content: `![image](${key})`, resources: [{ type: "image", fileKey: key }] } : { content: "[image]", resources: [] };
    },
  ],
  [
    "file",
    (raw) => {
      const parsed = obj(safeParse(raw));
      const key = str(parsed?.file_key);
      if (!key) return { content: "[file]", resources: [] };
      const fileName = typeof parsed?.file_name === "string" ? parsed.file_name : undefined;
      return { content: `<file key="${key}"${fileName ? ` name="${escapeAttr(fileName)}"` : ""}/>`, resources: [{ type: "file", fileKey: key, fileName }] };
    },
  ],
  [
    "audio",
    (raw) => {
      const parsed = obj(safeParse(raw));
      const key = str(parsed?.file_key);
      if (!key) return { content: "[audio]", resources: [] };
      const duration = parsed?.duration;
      const dur = formatDuration(duration);
      return { content: `<audio key="${key}"${dur ? ` duration="${dur}"` : ""}/>`, resources: [{ type: "audio", fileKey: key, durationMs: duration }] };
    },
  ],
  ["video", convertVideo],
  ["media", convertVideo],
  [
    "sticker",
    (raw) => {
      const key = str(obj(safeParse(raw))?.file_key);
      return key ? { content: `<sticker key="${key}"/>`, resources: [{ type: "sticker", fileKey: key }] } : { content: "[sticker]", resources: [] };
    },
  ],
  ["interactive", convertInteractive],
  ["merge_forward", convertMergeForward],
  ["share_chat", (raw) => ({ content: `<group_card id="${str(obj(safeParse(raw))?.chat_id)}"/>`, resources: [] })],
  ["share_user", (raw) => ({ content: `<contact_card id="${str(obj(safeParse(raw))?.user_id)}"/>`, resources: [] })],
  [
    "location",
    (raw) => {
      const parsed = obj(safeParse(raw));
      const name = parsed?.name;
      const lat = parsed?.latitude;
      const lng = parsed?.longitude;
      return {
        content: `<location${name ? ` name="${escapeAttr(scalar(name))}"` : ""}${lat && lng ? ` coords="lat:${scalar(lat)},lng:${scalar(lng)}"` : ""}/>`,
        resources: [],
      };
    },
  ],
  [
    "system",
    (raw) => {
      const parsed = obj(safeParse(raw));
      if (!parsed?.template) return { content: "[system message]", resources: [] };
      const text = str(parsed.template).replace(/\{([a-z_]+)\}/g, (match, name: string) => {
        const val = parsed[name];
        if (Array.isArray(val)) return val.map(scalar).join(", ");
        if (typeof val === "string") return val;
        if (val == null) return "";
        return match;
      });
      return { content: text.trim() || "[system message]", resources: [] };
    },
  ],
  [
    "vote",
    (raw) => {
      const parsed = obj(safeParse(raw));
      if (!parsed || (!parsed.topic && !list(parsed.options).length)) return { content: "<vote>\n[vote]\n</vote>", resources: [] };
      const lines: string[] = [];
      if (parsed.topic) lines.push(str(parsed.topic));
      for (const opt of list(parsed.options)) lines.push(`• ${scalar(opt)}`);
      return { content: `<vote>\n${lines.join("\n")}\n</vote>`, resources: [] };
    },
  ],
  [
    "todo",
    (raw) => {
      const parsed = obj(safeParse(raw));
      const summary = obj(parsed?.summary);
      if (!summary) return { content: "<todo>\n[todo]\n</todo>", resources: [] };
      const lines: string[] = [];
      if (summary.title) lines.push(str(summary.title));
      const body: string[] = [];
      for (const paragraph of list(summary.content)) {
        if (!Array.isArray(paragraph)) continue;
        const parts: string[] = [];
        for (const el of paragraph) {
          const e = obj(el);
          if (e?.tag === "text" && e.text) parts.push(str(e.text));
          else if (e?.tag === "a" && e.text) parts.push(str(e.text));
        }
        if (parts.length) body.push(parts.join(""));
      }
      if (body.length) lines.push(body.join("\n"));
      const due = millisToDatetime(parsed?.due_time);
      if (due) lines.push(`Due: ${due}`);
      return { content: `<todo>\n${lines.length ? lines.join("\n") : "[todo]"}\n</todo>`, resources: [] };
    },
  ],
  ["calendar", (raw) => ({ content: `<calendar_invite>\n${calendarLines(raw)}\n</calendar_invite>`, resources: [] })],
  ["general_calendar", (raw) => ({ content: `<calendar>\n${calendarLines(raw)}\n</calendar>`, resources: [] })],
  ["share_calendar_event", (raw) => ({ content: `<calendar_share>\n${calendarLines(raw)}\n</calendar_share>`, resources: [] })],
  [
    "folder",
    (raw) => {
      const parsed = obj(safeParse(raw));
      const key = str(parsed?.file_key);
      if (!key) return { content: "[folder]", resources: [] };
      return { content: `<folder key="${key}"${parsed?.file_name ? ` name="${escapeAttr(scalar(parsed.file_name))}"` : ""}/>`, resources: [] };
    },
  ],
  [
    "hongbao",
    (raw) => ({ content: `<hongbao${obj(safeParse(raw))?.text ? ` text="${escapeAttr(scalar(obj(safeParse(raw))!.text))}"` : ""}/>`, resources: [] }),
  ],
  [
    "video_chat",
    (raw) => {
      const parsed = obj(safeParse(raw));
      if (!parsed) return { content: "<meeting>\n[video chat]\n</meeting>", resources: [] };
      const lines: string[] = [];
      if (parsed.topic) lines.push(`📹 ${str(parsed.topic)}`);
      if (parsed.meet_number) lines.push(`🔢 ${str(parsed.meet_number)}`);
      const start = millisToDatetime(parsed.start_time);
      if (start) lines.push(`🕙 ${start}`);
      return { content: `<meeting>\n${lines.length ? lines.join("\n") : "[video chat]"}\n</meeting>`, resources: [] };
    },
  ],
]);
function convertVideo(raw: unknown): Converted {
  const parsed = obj(safeParse(raw));
  const key = str(parsed?.file_key);
  if (!key) return { content: "[video]", resources: [] };
  const fileName = typeof parsed?.file_name === "string" ? parsed.file_name : undefined;
  const dur = formatDuration(parsed?.duration);
  return {
    content: `<video key="${key}"${fileName ? ` name="${escapeAttr(fileName)}"` : ""}${dur ? ` duration="${dur}"` : ""}/>`,
    resources: [{ type: "video", fileKey: key, fileName, durationMs: parsed?.duration, coverImageKey: str(parsed?.image_key) || undefined }],
  };
}
function convertUnknown(raw: unknown): Converted {
  const parsed = obj(safeParse(raw));
  if (parsed && typeof parsed.text === "string") return { content: parsed.text, resources: [] };
  return { content: "[unsupported message]", resources: [] };
}
/** The converter for the type, or the unknown one; a converter that throws gives the unknown one's answer. */
async function dispatchConvert(raw: unknown, messageType: unknown, ctx: ConvertContext): Promise<Converted> {
  const convert = converters.get(str(messageType)) ?? convertUnknown;
  try {
    return await convert(raw, ctx);
  } catch {
    return convertUnknown(raw);
  }
}

// ---- the message: the pipeline the Chat SDK adapter ran, end to end ----

/**
 * Feishu's long connection delivers `im.message.receive_v1` (event schema 2.0: `{ header, event }`); the official
 * dispatcher hands it to handlers flattened, the header's fields and the event's body on one level, so both shapes
 * are read. The message's mentions are resolved, its content converted, and the placeholders for resources
 * stripped. Names of senders are not in the event, so `authorName` is never filled in. The bot's own messages are
 * dropped: nothing it sent is something it should answer.
 */
export async function toInboundMessage(
  event: unknown,
  opts: { botOpenId: string | undefined; fetchSubMessages?: ConvertContext["fetchSubMessages"] },
): Promise<InboundMessage | null> {
  const root = obj(event) ?? {};
  const header = obj(root.header);
  const flat = header ? { ...header, ...obj(root.event) } : root;
  if (flat.event_type !== "im.message.receive_v1") return null;
  const msg = obj(flat.message);
  if (!msg || str(msg.message_id) === "") return null;
  const sender = obj(flat.sender);
  const senderOpenId = str(obj(sender?.sender_id)?.open_id);
  if (!sender || !obj(sender.sender_id)) return null;
  if (opts.botOpenId && senderOpenId === opts.botOpenId) return null;
  const mentions = extractMentions(msg.mentions, opts.botOpenId);
  if (!mentions) return null;

  const ctx: ConvertContext = { messageId: str(msg.message_id), mentions, fetchSubMessages: opts.fetchSubMessages };
  const { content, resources } = await dispatchConvert(msg.content, msg.message_type, ctx);
  const downloadable = resources.filter((r): r is ResourceRef => (r.type === "image" || r.type === "file") && !!r.fileKey);
  return {
    chatId: String(msg.chat_id),
    messageId: str(msg.message_id),
    replyTo: str(msg.root_id) || str(msg.message_id),
    text: stripResourcePlaceholders(resolveMentions(content, mentions)),
    authorIsMe: false,
    resources: downloadable.length ? downloadable : undefined,
    mentions: mentions.named.map((m) => ({ openId: m.openId, name: m.name })),
  };
}

/** Strip the placeholders for resources (`![image](key)`, `<file key=… name=…/>`) from the text. */
export function stripResourcePlaceholders(text: string): string {
  return text
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    .replace(/<(?:file|audio|video|img|media)[^>]*\/>/g, "")
    .replace(/\s{2,}/g, " ")
    .trim();
}

// ---- outbound: what goes on the wire for the two shapes of reply the bridge sends ----

/** A text reply is a rich-text message of one markdown element, as the Chat SDK sent it. */
export const postMessageContent = (text: string): string => JSON.stringify({ zh_cn: { title: "", content: [[{ tag: "md", text }]] } });

/** A card of markdown elements under a plain-text title; a card with nothing to show goes as a text line instead. */
export function cardMessage(spec: CardSpec): { msg_type: "interactive" | "post"; content: string } {
  const elements = [...spec.paragraphs, ...(spec.code !== undefined ? ["```\n" + spec.code + "\n```"] : []), ...(spec.footer ? [spec.footer] : [])].filter(
    Boolean,
  );
  if (!elements.length) return { msg_type: "post", content: postMessageContent(spec.title ? `*${spec.title}*` : "") };
  const summary = [spec.title && `*${spec.title}*`, ...spec.paragraphs, spec.code !== undefined && "```\n" + spec.code + "\n```", spec.footer]
    .filter(Boolean)
    .join("\n");
  return {
    msg_type: "interactive",
    content: JSON.stringify({
      schema: "2.0",
      config: { update_multi: true, summary: { content: summary } },
      body: { elements: elements.map((content) => ({ tag: "markdown", content })) },
      ...(spec.title ? { header: { title: { tag: "plain_text", content: spec.title } } } : {}),
    }),
  };
}
