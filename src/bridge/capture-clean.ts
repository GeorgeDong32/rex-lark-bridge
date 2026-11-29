import type { ProgramState, StatusRecord } from "../types.ts";

/** Terminal output as Rex prints it is mostly plain, but styled runs can leak escape bytes. */
// eslint-disable-next-line no-control-regex
const ANSI = /\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[()][A-Za-z0-9]/g;

export function stripAnsi(s: string): string {
  return s.replace(ANSI, "");
}

// Box-drawing only; plain `----` or `====` separators are content and stay.
const BORDER_LINE = /^[\s│┃─━═╭╮╰╯┏┓┗┛├┤┬┴┼╱╲▁▂▃▄▅▆▇█▏▎▍▌▋▊▉]+$/u;
const HAS_BOX_CHAR = /[│┃─━═╭╮╰╯┏┓┗┛├┤┬┴┼╱╲▁▂▃▄▅▆▇█▏▎▍▌▋▊▉]/u;

export function isBorderLine(line: string): boolean {
  const t = line.trim();
  return t.length > 0 && BORDER_LINE.test(t) && HAS_BOX_CHAR.test(t);
}

/** Lines of a capture with ANSI removed, borders dropped, blank runs collapsed to one, ends trimmed. */
export function cleanCapture(text: string): string[] {
  const out: string[] = [];
  let blank = false;
  for (const raw of stripAnsi(text).split(/\r?\n/)) {
    const line = raw.replace(/\s+$/, "");
    if (isBorderLine(line)) continue;
    if (line.trim() === "") {
      if (out.length > 0 && !blank) out.push("");
      blank = true;
      continue;
    }
    blank = false;
    out.push(line);
  }
  while (out.length && out[out.length - 1] === "") out.pop();
  return out;
}

export interface TailLimits {
  tailLines: number;
  maxLines: number;
  maxChars: number;
}

export interface Tail {
  lines: string[];
  omitted: number;
}

/** Keep everything when small; otherwise the last `tailLines`, then shedding whole lines from the top until under `maxChars`. */
export function truncateTail(lines: string[], limits: TailLimits): Tail {
  const chars = (ls: string[]) => ls.reduce((n, l) => n + l.length + 1, 0);
  if (lines.length <= limits.maxLines && chars(lines) <= limits.maxChars) return { lines, omitted: 0 };
  const kept = lines.slice(-limits.tailLines);
  const omitted = lines.length - kept.length;
  while (kept.length > 1 && chars(kept) > limits.maxChars) kept.shift();
  if (kept.length && chars(kept) > limits.maxChars) {
    const over = chars(kept) - limits.maxChars;
    kept[0] = `…${kept[0]!.slice(over + 1)}`;
  }
  return { lines: kept, omitted: omitted + (lines.length - kept.length - omitted) };
}

/** The capture goes inside a ``` fence, so it must not contain one of its own. */
export function fenceSafe(code: string): string {
  return code.replace(/`{3,}/g, (m) => "ˋ".repeat(m.length));
}

/** Live bind codes never leave the machine inside a card: each occurrence becomes a same-length placeholder. */
export function redactCodes(s: string, codes: string[]): string {
  let out = s;
  for (const c of codes) if (c) out = out.split(c).join("▪".repeat(c.length));
  return out;
}

const MARKDOWN_SPECIALS = /[&<>*~`[\]\\_]/g;

/**
 * For prose we render ourselves (labels, messages), not for fenced code. Lark card markdown
 * understands HTML entities (`&#95;`) but not backslash escapes, so `\_` would show literally.
 */
export function escapeLarkMarkdown(s: string): string {
  return s.replace(MARKDOWN_SPECIALS, (c) => `&#${c.charCodeAt(0)};`);
}

export function stateEmoji(state: ProgramState): string {
  switch (state) {
    case "blocked":
      return "⛔";
    case "error":
      return "❌";
    case "done":
      return "✅";
    case "working":
      return "⏳";
    default:
      return "💬";
  }
}

export function rootRecord(records: StatusRecord[]): StatusRecord | undefined {
  return records.find((r) => !r.id);
}

export function formatTime(iso: string, tz = "Asia/Shanghai"): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString("zh-CN", { hour: "2-digit", minute: "2-digit", timeZone: tz });
}

const PROMPT_LINE = /^\s*(?:[>❯❭❮›]|│|╭|╰|\$)\s?/;
const BOX_BORDER_LINE = /^\s*[│╭╰]/;

/**
 * Is the draft still sitting in the input box? Only the box around the last prompt line counts:
 * TUIs such as Antigravity echo a submitted message into the transcript as `> text`, which looks
 * exactly like a prompt and sits within the last lines of the screen.
 */
export function draftPending(screen: string, draft: string): boolean {
  if (!draft) return false;
  const lines = stripAnsi(screen).split("\n");
  while (lines.length && !lines.at(-1)!.trim()) lines.pop();
  let i = lines.length - 1;
  while (i >= 0 && !PROMPT_LINE.test(lines[i]!)) i--;
  if (i < 0) return lines.slice(-6).join("\n").includes(draft);
  let start = i;
  while (start > 0 && BOX_BORDER_LINE.test(lines[start - 1]!)) start--;
  let end = i;
  while (end + 1 < lines.length && BOX_BORDER_LINE.test(lines[end + 1]!)) end++;
  return lines.slice(start, end + 1).join("\n").includes(draft);
}
