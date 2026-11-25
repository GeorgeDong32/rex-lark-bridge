import { existsSync, realpathSync } from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";

export function expandHome(p: string): string {
  if (p === "~") return homedir();
  if (p.startsWith("~/")) return join(homedir(), p.slice(2));
  return p;
}

/** Absolute, symlink-resolved, no trailing slash; falls back to the plain resolve when the path is gone. */
export function normalizePath(p: string): string {
  const abs = resolve(expandHome(p));
  try {
    return realpathSync(abs);
  } catch {
    return abs;
  }
}

export function isPathPrefix(prefix: string, full: string): boolean {
  return full === prefix || full.startsWith(prefix.endsWith("/") ? prefix : `${prefix}/`);
}

/** Routes are expected longest-path-first (that is how `Routes.list` orders them). */
export function matchRoute<T extends { path: string }>(routes: T[], cwd: string): T | undefined {
  const real = normalizePath(cwd);
  return routes.find((r) => isPathPrefix(r.path, real));
}

/** Nearest directory containing `.git`, else the cwd itself. */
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

/** `bind foo` matches `/x/foo` by basename or any path suffix `/foo`. */
export function matchWorkspaceName(name: string, roots: string[]): string[] {
  const n = name.replace(/\/+$/, "");
  if (!n) return [];
  const out = new Set<string>();
  for (const r of roots) {
    if (basename(r) === n || r.endsWith(`/${n}`)) out.add(r);
  }
  return [...out];
}

export function threadId(chatId: string, rootId: string): string {
  return `lark:${chatId}:${rootId}`;
}

export function parseThreadId(id: string): { chatId: string; rootId: string } | null {
  const parts = id.split(":");
  if (parts.length !== 3 || parts[0] !== "lark" || !parts[1]) return null;
  return { chatId: parts[1]!, rootId: parts[2]! };
}

export const COMMANDS = ["bind", "default", "unbind", "status", "help"] as const;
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

/** Terminal input is one line: newlines would be submitted as several commands. */
export function normalizeInboundText(text: string): string {
  return stripLeadingMention(text).replace(/\s+/g, " ").trim();
}
