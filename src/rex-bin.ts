import { existsSync } from "node:fs";
import { homedir } from "node:os";

// `rex` ships inside the Rex app bundle and is not on PATH; `rex run` blocks export REX_BIN_DIR.
const DEFAULT_REX_BIN =
  `${homedir()}/Library/Application Support/com.superlogical.rex/` +
  `RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex`;

export function resolveRexBin(configured?: string | null): string {
  const fromEnv = process.env.REX_BIN_DIR ? `${process.env.REX_BIN_DIR}/rex` : null;
  const candidates = [configured, fromEnv, DEFAULT_REX_BIN, Bun.which("rex")];
  for (const c of candidates) {
    if (c && existsSync(c)) return c;
  }
  throw new Error(
    "找不到 rex 可执行文件。请在 config.json 设置 rexBin，或从 Rex 终端里启动（会带 REX_BIN_DIR）。",
  );
}

/** `block:01a1976e-...-019bd86d2` -> `dd86d2`, matching what `rex ls` prints. */
export function shortId(id: string): string {
  const hex = id.replace(/^block:/, "");
  return hex.slice(-6);
}
