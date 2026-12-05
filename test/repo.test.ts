import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const ROOT = join(import.meta.dir, "..");
const TEXT = /\.(ts|tsx|md|json|sh|plist)$/;

/** Exactly what a push publishes: the files jj tracks. */
function trackedFiles(): string[] {
  const out = Bun.spawnSync(["jj", "file", "list"], { cwd: ROOT, stdout: "pipe", stderr: "pipe" });
  if (out.exitCode !== 0) throw new Error(`jj file list failed: ${out.stderr.toString()}`);
  return out.stdout
    .toString()
    .split("\n")
    .filter((f) => f && TEXT.test(f) && f !== "test/repo.test.ts")
    .map((f) => join(ROOT, f));
}

function hits(root: string, re: RegExp, only?: RegExp): string[] {
  const out: string[] = [];
  for (const f of trackedFiles()) {
    if (only && !only.test(f)) continue;
    readFileSync(f, "utf8")
      .split("\n")
      .forEach((line, i) => {
        if (re.test(line)) out.push(`${f.slice(root.length + 1)}:${i + 1}: ${line.trim().slice(0, 80)}`);
      });
  }
  return out;
}

/** The known live identifiers and names; the ones nobody has typed into the repo yet are what AGENTS.md is for. */
const PRIVATE: [string, RegExp][] = [
  ["app id", /\bcli_[0-9a-f]{16}\b/],
  ["chat id", /\boc_[0-9a-f]{32}\b/],
  ["open id", /\bou_[0-9a-f]{20,}\b/],
  ["message id", /\bom_[0-9a-f]{20,}\b/],
  ["personal path", /\/Users\/gd32/],
  ["identity or group name", /\bpots\b|AMASGO|\bSFC_[A-Z]+|III_V_EDITOR|CodeIsland|财经追踪|PR 追踪/i],
];

describe("the repository is public", () => {
  test("no live Feishu identifier, private path, or real identity or group name appears in source, tests, docs or skill", () => {
    for (const [what, re] of PRIVATE) expect(hits(ROOT, re), what).toEqual([]);
  });

  test("the guard sees a planted identifier and ignores the fixture ones", () => {
    const [, chat] = PRIVATE[1]!;
    expect(chat.test("rex · oc_0af4f30ba295b9dd55a33f902059512a → gd32")).toBe(true);
    expect(chat.test("oc_test / oc_dm / oc_group / oc_home")).toBe(false);
    expect(PRIVATE[5]![1].test("bot Pots served the devin tab")).toBe(true);
  });
});

describe("comments", () => {
  const SHOUT = /IMPORTANT|别删|不要删|DO NOT (DELETE|REMOVE)|\bNOTE:/;
  test("a comment in src never shouts: the markers the comment policy names as a smell", () => {
    expect(hits(ROOT, SHOUT, /\/src\/.*\.(ts|tsx)$/)).toEqual([]);
  });

  test("the guard sees a planted marker", () => {
    expect(SHOUT.test("// IMPORTANT: keep this in sync with db.ts")).toBe(true);
    expect(SHOUT.test("// launchd creates the log before our umask applies")).toBe(false);
  });
});
