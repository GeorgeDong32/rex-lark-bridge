import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DEFAULT_PROFILE, isKnownProfile, loadProfiles, parseEnvFile, profilesPath, removeProfile, saveProfile, storedProfiles } from "../src/profiles.ts";

let home: string;
beforeEach(() => {
  home = mkdtempSync(join(tmpdir(), "rlb-profiles-"));
  process.env.REX_LARK_HOME = home;
});
afterEach(() => {
  Bun.spawnSync(["rm", "-rf", home]);
  delete process.env.REX_LARK_HOME;
});

describe("parseEnvFile", () => {
  test("export lines, quotes, comments, CRLF and junk", () => {
    const env = parseEnvFile("# pots\nexport FEISHU_APP_ID=cli_abc\nFEISHU_APP_SECRET='s e c'\r\n\r\nLARK_APP_ID=\"cli_x\"\nthis is not a pair\nA=B=C\n");
    expect(env).toEqual({ FEISHU_APP_ID: "cli_abc", FEISHU_APP_SECRET: "s e c", LARK_APP_ID: "cli_x", A: "B=C" });
  });
});

describe("profiles store", () => {
  test("rex comes from the environment; other profiles live in profiles.json, owner-only", () => {
    expect(loadProfiles({ LARK_APP_ID: "cli_rex", LARK_APP_SECRET: "rex-secret" }).keys().toArray()).toEqual(["rex"]);
    expect(loadProfiles({}).size).toBe(0);
    expect(isKnownProfile("rex")).toBe(true);
    expect(isKnownProfile("pots")).toBe(false);
    saveProfile("pots", { appId: "cli_pots", appSecret: "pots-secret" });
    expect(existsSync(profilesPath())).toBe(true);
    expect(statSync(profilesPath()).mode & 0o777).toBe(0o600);
    expect(JSON.parse(readFileSync(profilesPath(), "utf8"))).toEqual({ profiles: { pots: { appId: "cli_pots", appSecret: "pots-secret" } } });
    expect(storedProfiles()).toEqual(["pots"]);
    expect(isKnownProfile("pots")).toBe(true);
    const all = loadProfiles({ LARK_APP_ID: "cli_rex", LARK_APP_SECRET: "rex-secret" });
    expect([...all.keys()].sort()).toEqual(["pots", "rex"]);
    expect(all.get("pots")).toEqual({ appId: "cli_pots", appSecret: "pots-secret" });
    expect(removeProfile("pots")).toBe(true);
    expect(removeProfile("pots")).toBe(false);
    expect(storedProfiles()).toEqual([]);
  });

  test("rex cannot be stored, names are checked, and a broken entry is skipped rather than crashing", () => {
    expect(() => saveProfile(DEFAULT_PROFILE, { appId: "a", appSecret: "b" })).toThrow(/不能是 rex/);
    expect(() => saveProfile("Bad Name", { appId: "a", appSecret: "b" })).toThrow(/profile 名/);
    expect(() => saveProfile("pots", { appId: "a", appSecret: "" })).toThrow(/不能为空/);
    writeFileSync(profilesPath(), JSON.stringify({ profiles: { broken: { appId: "x" }, rex: { appId: "x", appSecret: "y" } } }));
    expect(loadProfiles({}).size).toBe(0);
    expect(loadProfiles({ LARK_APP_ID: "env", LARK_APP_SECRET: "env" }).get("rex")).toEqual({ appId: "env", appSecret: "env" });
  });
});
