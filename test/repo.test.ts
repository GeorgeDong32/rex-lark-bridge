import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { DEFAULT_CONFIG } from "../src/config.ts";

const ROOT = join(import.meta.dir, "..");
const TEXT = /\.(ts|tsx|md|json|sh|plist)$/;
const SKIP = /^(node_modules|\.git|\.jj|coverage|bun.lockb)$/;

/** Exactly what a push publishes: the files jj tracks, or every text file outside the ignored directories in a snapshot without jj. */
function trackedFiles(): string[] {
  const out = Bun.spawnSync(["jj", "file", "list"], { cwd: ROOT, stdout: "pipe", stderr: "pipe" });
  const names =
    out.exitCode === 0
      ? out.stdout.toString().split("\n")
      : [...new Bun.Glob("**/*").scanSync({ cwd: ROOT, onlyFiles: true, dot: true })].filter((f) => !SKIP.test(f.split("/")[0]!) && !f.includes("fixtures/"));
  return names.filter((f) => f && TEXT.test(f) && f !== "test/repo.test.ts").map((f) => join(ROOT, f));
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
    const planted = ["oc_0af4f30b", "a295b9dd", "55a33f9c", "00000001"].join(""); // not a live id: the shape of one
    expect(chat.test(`rex · ${planted} → gd32`)).toBe(true);
    expect(chat.test("oc_test / oc_dm / oc_group / oc_home")).toBe(false);
    expect(PRIVATE[5]![1].test(`bot ${["Po", "ts"].join("")} served the devin tab`)).toBe(true);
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

describe("docs defer to the code", () => {
  const text = (f: string) => readFileSync(join(ROOT, f), "utf8");
  const render = (v: unknown) => (Array.isArray(v) ? `[${v.map((x) => `"${x}"`).join(", ")}]` : v === null ? "null" : String(v));
  const UNDOCUMENTED = new Set(["hostLabel", "rexBin", "inboundPrefix", "monitorAwayText"]);

  test("README's config table carries every default, and no other value", () => {
    const rows = text("README.md")
      .split("\n")
      .filter((l) => l.startsWith("| `"));
    for (const [key, value] of Object.entries(DEFAULT_CONFIG)) {
      if (UNDOCUMENTED.has(key)) continue;
      const row = rows.find((l) => l.includes("`" + key + "`"));
      expect(row, key).toBeDefined();
      expect(row!.split("|")[2]!.includes("`" + render(value) + "`"), key).toBe(true);
    }
  });

  test("DESIGN.md points at db.ts, config.ts and --help instead of repeating them", () => {
    const design = text("DESIGN.md");
    expect(design).not.toMatch(/CREATE TABLE|```json|```sql|\| `rex-lark [a-z]+ /);
    expect(design).toContain("`src/db.ts`、`src/config.ts`、`rex-lark --help`");
  });

  test("the skill leaves the run-time messages to the run time", () => {
    const skill = text("skill/SKILL.md");
    expect(skill).not.toContain("用户已离开");
    expect(skill).not.toContain("默认用 rex-lark reply 回复）");
    expect(skill).toContain("`rex-lark --help`");
  });
});
