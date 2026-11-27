import { existsSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

/** Nearest directory containing `.git`, else the cwd itself. Display label and path for a binding. */
export function workspaceRoot(cwd: string, exists: (p: string) => boolean = existsSync): string {
  const start = resolve(cwd);
  let dir = start;
  for (;;) {
    if (exists(join(dir, ".git"))) return dir;
    const parent = dirname(dir);
    if (parent === dir) return start;
    dir = parent;
  }
}

export function threadId(chatId: string, rootId: string): string {
  return `lark:${chatId}:${rootId}`;
}

export function parseThreadId(id: string): { chatId: string; rootId: string } | null {
  const parts = id.split(":");
  if (parts.length !== 3 || parts[0] !== "lark" || !parts[1]) return null;
  return { chatId: parts[1]!, rootId: parts[2]! };
}

export const COMMANDS = ["bind", "unbind", "status", "monitor", "help"] as const;
export type CommandName = (typeof COMMANDS)[number];

/** Mentions arrive as a leading `@name` token (whatever placeholder the channel keeps). */
export function stripLeadingMention(text: string): string {
  return text.replace(/^\s*@[^\s@]+\s*/u, "");
}

export function parseCommand(text: string): { name: CommandName; arg: string } | null {
  const body = stripLeadingMention(text).trim();
  const sp = body.search(/\s/);
  const first = (sp === -1 ? body : body.slice(0, sp)).toLowerCase();
  if (!(COMMANDS as readonly string[]).includes(first)) return null;
  return { name: first as CommandName, arg: sp === -1 ? "" : body.slice(sp + 1).trim() };
}

/** C0/C1 control characters and line separators never belong in text typed into a terminal. */
export function stripControlChars(s: string): string {
  // eslint-disable-next-line no-control-regex
  return s.replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F\u2028\u2029]/g, "");
}

/** Terminal input is one line: newlines would be submitted as several commands. */
export function normalizeInboundText(text: string): string {
  return stripControlChars(stripLeadingMention(text)).replace(/\s+/g, " ").trim();
}

// No 0/O/1/I: the code is read off a terminal and typed on a phone.
const CODE_ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789";

export function newBindCode(length = 6): string {
  const bytes = crypto.getRandomValues(new Uint8Array(length));
  let out = "";
  for (const b of bytes) out += CODE_ALPHABET[b % CODE_ALPHABET.length];
  return out;
}

export function normalizeCode(code: string): string {
  return code.trim().toUpperCase().replace(/[^A-Z0-9]/g, "");
}
