export const COMMANDS = ["bind", "unbind", "status", "monitor", "home", "help"] as const;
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

/**
 * C0/C1 control characters, line separators, bidi controls and zero-width spaces never belong in text
 * typed into a terminal: the agent reads them raw, a person reading the screen sees reordered or hidden text.
 * ZWNJ and ZWJ stay: they join Persian words and emoji sequences.
 */
export function stripControlChars(s: string): string {
  // eslint-disable-next-line no-control-regex
  return s.replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u061C\u007F-\u009F\u200B\u2028\u2029\u202A-\u202E\u2066-\u2069]/g, "");
}

/** Terminal input is one line: newlines would be submitted as several commands. */
export function normalizeInboundText(text: string): string {
  return stripControlChars(stripLeadingMention(text)).replace(/\s+/g, " ").trim();
}

const UNAMBIGUOUS_ALPHABET = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789";

export function newBindCode(length = 6): string {
  const bytes = crypto.getRandomValues(new Uint8Array(length));
  let out = "";
  for (const b of bytes) out += UNAMBIGUOUS_ALPHABET[b % UNAMBIGUOUS_ALPHABET.length];
  return out;
}

export function normalizeCode(code: string): string {
  return code
    .trim()
    .toUpperCase()
    .replace(/[^A-Z0-9]/g, "");
}
