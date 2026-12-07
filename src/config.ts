import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { homedir, hostname } from "node:os";
import { join } from "node:path";
import type { ProgramState } from "./types.ts";

export interface Config {
  hostLabel: string;
  domain: "feishu" | "lark";
  /** How the bridge talks to Feishu: its own transport on the official long connection, or the Chat SDK stack it replaced. */
  larkTransport: "direct" | "sdk";
  notifyStates: ProgramState[];
  notifyBlockClosed: boolean;
  /** Base prefix for injected text; `{prefix}` in `inboundTemplate` becomes `【rex-lark 飞书投递】` or `【rex-lark 飞书投递·name】`. */
  inboundPrefix: string;
  /** One line injected into the terminal. `{prefix}`, `{text}`; single-line or the TUI submits it in pieces. The hint precedes the text so an explicit instruction inside the text has the last word. */
  inboundTemplate: string;
  /** Gap between typing the text and the Enter that submits it: TUIs drop an Enter that races the paste. */
  submitDelayMs: number;
  /** How long to wait for evidence that the Enter submitted before trying again. */
  submitVerifyMs: number;
  /** Skip the Done card when the agent already posted a reply or notice this recently: no stacked cards. */
  doneSuppressAfterReplyMs: number;
  /** A `working` that starts this soon after an injection counts as a Feishu-started turn. */
  remoteTurnWindowMs: number;
  /** Total budget for downloaded attachments; the oldest are evicted beyond it. */
  inboxMaxBytes: number;
  /** Tell every bound terminal when the user leaves (one injected line each); coming back is silent. */
  monitorBroadcast: boolean;
  monitorAwayText: string;
  rexBin: string | null;
  debounceMs: number;
  /** A `blocked` notifies only if it lasts this long: menus and pickers the user opens and closes are reported as blocked too. */
  blockedHoldMs: number;
  tailLines: number;
  maxLines: number;
  maxChars: number;
}

export const ALL_STATES: ProgramState[] = ["blocked", "error", "done"];

export const DEFAULT_CONFIG: Config = {
  hostLabel: hostname().replace(/\.local$/, ""),
  domain: "feishu",
  larkTransport: "sdk",
  // blocked needs the human; done is a one-line "turn finished" so a phone user knows to look.
  notifyStates: ["blocked", "done"],
  notifyBlockClosed: true,
  inboundPrefix: "【rex-lark 飞书投递】",
  inboundTemplate: "{prefix}（默认用 rex-lark reply 回复）{text}",
  submitDelayMs: 1200,
  submitVerifyMs: 2500,
  doneSuppressAfterReplyMs: 60_000,
  remoteTurnWindowMs: 60_000,
  inboxMaxBytes: 200 * 1024 * 1024,
  monitorBroadcast: true,
  monitorAwayText:
    "【rex-lark 系统提示】用户已离开（monitor on），无需回复这条。之后每轮结束用 rex-lark reply 把结果摘要发到本群；需要用户决定的事也发飞书。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要。",
  rexBin: null,
  debounceMs: 800,
  blockedHoldMs: 30_000,
  tailLines: 30,
  maxLines: 40,
  maxChars: 1200,
};

export function configDir(): string {
  return process.env.REX_LARK_HOME ?? join(homedir(), ".config", "rex-lark");
}
export function configPath(): string {
  return join(configDir(), "config.json");
}
export function dbPath(): string {
  return join(configDir(), "state.db");
}
export function sockPath(): string {
  return join(configDir(), "bridge.sock");
}
export function inboxDir(): string {
  return join(configDir(), "inbox");
}

export function loadConfig(): Config {
  const file = configPath();
  if (!existsSync(file)) return { ...DEFAULT_CONFIG };
  const raw = JSON.parse(readFileSync(file, "utf8")) as Partial<Record<keyof Config, unknown>>;
  const num = (v: unknown, fallback: number) => (typeof v === "number" && Number.isFinite(v) ? v : fallback);
  const states = Array.isArray(raw.notifyStates)
    ? (raw.notifyStates as string[]).filter((s): s is ProgramState => ALL_STATES.includes(s as ProgramState))
    : DEFAULT_CONFIG.notifyStates;
  return {
    hostLabel: typeof raw.hostLabel === "string" && raw.hostLabel ? raw.hostLabel : DEFAULT_CONFIG.hostLabel,
    domain: raw.domain === "lark" ? "lark" : "feishu",
    larkTransport: raw.larkTransport === "direct" ? "direct" : "sdk",
    notifyStates: states,
    notifyBlockClosed: typeof raw.notifyBlockClosed === "boolean" ? raw.notifyBlockClosed : DEFAULT_CONFIG.notifyBlockClosed,
    inboundPrefix: typeof raw.inboundPrefix === "string" ? raw.inboundPrefix : DEFAULT_CONFIG.inboundPrefix,
    inboundTemplate: typeof raw.inboundTemplate === "string" && raw.inboundTemplate.includes("{text}") ? raw.inboundTemplate : DEFAULT_CONFIG.inboundTemplate,
    submitDelayMs: typeof raw.submitDelayMs === "number" ? raw.submitDelayMs : DEFAULT_CONFIG.submitDelayMs,
    submitVerifyMs: typeof raw.submitVerifyMs === "number" ? raw.submitVerifyMs : DEFAULT_CONFIG.submitVerifyMs,
    doneSuppressAfterReplyMs: typeof raw.doneSuppressAfterReplyMs === "number" ? raw.doneSuppressAfterReplyMs : DEFAULT_CONFIG.doneSuppressAfterReplyMs,
    remoteTurnWindowMs: typeof raw.remoteTurnWindowMs === "number" ? raw.remoteTurnWindowMs : DEFAULT_CONFIG.remoteTurnWindowMs,
    inboxMaxBytes: typeof raw.inboxMaxBytes === "number" ? raw.inboxMaxBytes : DEFAULT_CONFIG.inboxMaxBytes,
    monitorBroadcast: typeof raw.monitorBroadcast === "boolean" ? raw.monitorBroadcast : DEFAULT_CONFIG.monitorBroadcast,
    monitorAwayText: typeof raw.monitorAwayText === "string" ? raw.monitorAwayText : DEFAULT_CONFIG.monitorAwayText,
    rexBin: typeof raw.rexBin === "string" && raw.rexBin ? raw.rexBin : null,
    debounceMs: num(raw.debounceMs, DEFAULT_CONFIG.debounceMs),
    blockedHoldMs: num(raw.blockedHoldMs, DEFAULT_CONFIG.blockedHoldMs),
    tailLines: num(raw.tailLines, DEFAULT_CONFIG.tailLines),
    maxLines: num(raw.maxLines, DEFAULT_CONFIG.maxLines),
    maxChars: num(raw.maxChars, DEFAULT_CONFIG.maxChars),
  };
}

export function saveConfig(patch: Partial<Config>): Config {
  const next = { ...loadConfig(), ...patch };
  mkdirSync(configDir(), { recursive: true });
  writeFileSync(configPath(), JSON.stringify(next, null, 2) + "\n", { mode: 0o600 });
  return next;
}

export interface Credentials {
  appId: string;
  appSecret: string;
}

/** Secrets never touch config.json; the adapter also reads these names directly. */
export function readCredentials(): Credentials | null {
  const appId = process.env.LARK_APP_ID;
  const appSecret = process.env.LARK_APP_SECRET;
  if (appId && appSecret) return { appId, appSecret };
  return null;
}
