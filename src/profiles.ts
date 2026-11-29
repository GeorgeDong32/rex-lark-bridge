/**
 * Identities the bridge can serve. `rex` is the original one and keeps coming from the environment
 * (LARK_APP_ID / LARK_APP_SECRET), so existing shells and launchd need no change. Every other profile
 * is a name plus a copy of its app credentials in profiles.json (600). Credentials never leave this
 * module in logs or output.
 */
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { configDir } from "./config.ts";

export const DEFAULT_PROFILE = "rex";
export const PROFILE_NAME = /^[a-z0-9][a-z0-9_-]{0,31}$/;

export interface ProfileCredentials {
  appId: string;
  appSecret: string;
}

interface ProfilesFile {
  profiles: Record<string, ProfileCredentials>;
}

export function profilesPath(): string {
  return join(configDir(), "profiles.json");
}

function readProfilesFile(): ProfilesFile {
  const file = profilesPath();
  if (!existsSync(file)) return { profiles: {} };
  return { profiles: (JSON.parse(readFileSync(file, "utf8")) as Partial<ProfilesFile>).profiles ?? {} };
}

function writeProfilesFile(data: ProfilesFile): void {
  mkdirSync(configDir(), { recursive: true });
  const file = profilesPath();
  writeFileSync(file, JSON.stringify(data, null, 2) + "\n", { mode: 0o600 });
  chmodSync(file, 0o600);
}

/** Names stored in profiles.json (rex is not stored; it lives in the environment). */
export function storedProfiles(): string[] {
  return Object.keys(readProfilesFile().profiles).sort();
}

/**
 * Every profile this bridge can serve right now: `rex` when the environment carries its credentials,
 * plus each stored profile. A profile without credentials is simply absent.
 */
export function loadProfiles(env: Record<string, string | undefined> = process.env): Map<string, ProfileCredentials> {
  const out = new Map<string, ProfileCredentials>();
  if (env.LARK_APP_ID && env.LARK_APP_SECRET) out.set(DEFAULT_PROFILE, { appId: env.LARK_APP_ID, appSecret: env.LARK_APP_SECRET });
  for (const [name, c] of Object.entries(readProfilesFile().profiles)) {
    if (name !== DEFAULT_PROFILE && PROFILE_NAME.test(name) && c?.appId && c?.appSecret) out.set(name, { appId: c.appId, appSecret: c.appSecret });
  }
  return out;
}

/** `rex` always exists (it is the default identity); any other name must be stored first. */
export function isKnownProfile(name: string): boolean {
  return name === DEFAULT_PROFILE || storedProfiles().includes(name);
}

export function saveProfile(name: string, creds: ProfileCredentials): void {
  if (name === DEFAULT_PROFILE || !PROFILE_NAME.test(name)) throw new Error(`profile 名只能是 ${PROFILE_NAME}，且不能是 ${DEFAULT_PROFILE}`);
  if (!creds.appId || !creds.appSecret) throw new Error("appId / appSecret 不能为空");
  const data = readProfilesFile();
  data.profiles[name] = creds;
  writeProfilesFile(data);
}

export function removeProfile(name: string): boolean {
  const data = readProfilesFile();
  if (!data.profiles[name]) return false;
  delete data.profiles[name];
  writeProfilesFile(data);
  return true;
}

/** `KEY=VALUE` lines with or without `export`, values optionally quoted: the usual .env shapes. */
export function parseEnvFile(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("#")) continue;
    const m = /^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$/.exec(line);
    if (!m) continue;
    let value = m[2]!.trim();
    if (value.length >= 2 && ((value.startsWith('"') && value.endsWith('"')) || (value.startsWith("'") && value.endsWith("'")))) value = value.slice(1, -1);
    out[m[1]!] = value;
  }
  return out;
}
