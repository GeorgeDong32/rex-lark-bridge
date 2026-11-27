import { existsSync, mkdtempSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { msUntilNextLocalHour, pruneInbox } from "../src/bridge/lark-resources.ts";
import { describe, expect, test } from "bun:test";
import { cleanCapture, draftPending, escapeLarkMarkdown, fenceSafe, formatTime, isBorderLine, stripAnsi, truncateTail } from "../src/bridge/capture-clean.ts";

describe("capture cleaning", () => {
  test("strips ANSI escape sequences", () => {
    expect(stripAnsi("\x1b[31mred\x1b[0m \x1b]0;title\x07plain")).toBe("red plain");
  });

  test("drops box-drawing borders but keeps plain separators", () => {
    expect(isBorderLine("╭──────────╮")).toBe(true);
    expect(isBorderLine("│  yes     │")).toBe(false);
    expect(isBorderLine("──────")).toBe(true);
    expect(isBorderLine("------")).toBe(false);
    expect(isBorderLine("======")).toBe(false);
  });

  test("collapses blank runs and trims ends", () => {
    const out = cleanCapture("a\n\n\n\nb\n\n");
    expect(out).toEqual(["a", "", "b"]);
  });

  test("removes pure borders inside a TUI frame, keeps titled ones", () => {
    const tui = ["╭─ Allow? ─╮", "│ 1. Yes   │", "────────────", "│ 2. No    │", "╰──────────╯", "", "> done"].join("\n");
    const out = cleanCapture(tui);
    expect(out).toEqual(["╭─ Allow? ─╮", "│ 1. Yes   │", "│ 2. No    │", "", "> done"]);
  });
});

describe("truncateTail", () => {
  const limits = { tailLines: 3, maxLines: 5, maxChars: 1000 };
  test("keeps everything when small", () => {
    const r = truncateTail(["1", "2"], limits);
    expect(r).toEqual({ lines: ["1", "2"], omitted: 0 });
  });
  test("keeps only the tail when too many lines", () => {
    const r = truncateTail(["1", "2", "3", "4", "5", "6"], limits);
    expect(r).toEqual({ lines: ["4", "5", "6"], omitted: 3 });
  });
  test("keeps only the tail when too many chars, shedding lines from the top", () => {
    const r = truncateTail(["x".repeat(600), "y".repeat(600), "z"], limits);
    expect(r).toEqual({ lines: ["y".repeat(600), "z"], omitted: 1 });
    const huge = truncateTail(["a".repeat(5000)], limits);
    expect(huge.lines[0]!.length).toBeLessThanOrEqual(5001 - 4000);
  });
});

describe("markdown safety", () => {
  test("fenceSafe breaks inner fences", () => {
    expect(fenceSafe("a```b````c")).toBe("aˋˋˋbˋˋˋˋc");
  });
  test("escapeLarkMarkdown escapes markup characters", () => {
    expect(escapeLarkMarkdown("**bold** [x](y) <at id=all> a_b & c")).toBe("&#42;&#42;bold&#42;&#42; &#91;x&#93;(y) &#60;at id=all&#62; a&#95;b &#38; c");
  });
  test("formatTime renders HH:mm in UTC+8", () => {
    expect(formatTime("2026-11-25T15:14:51.011125+00:00")).toBe("23:14");
  });
});

describe("draftPending", () => {
  const agySubmitted = [
    "──────────────────────────────",
    "> 【rex-lark 飞书投递】 我准备休息了，你审计完之后推进优化吧。",
    "  优化完之后再审一轮（请用 rex-lark reply 回复）",
    "○ Thought for 1m 38s (Active assignments across all workers…)",
    "● Ran 7 commands (+6 · rex-flow wait …)",
    "──────────────────────────────",
    ">",
    "──────────────────────────────",
    "  ● [00:12:40] rex-flow wait asgn_0000c58ff53f running",
    "SFC_AMASGO | devin/workbench | Gemini 4 Neon",
  ].join("\n");
  // Same screen with the message typed into the input box instead of submitted.
  const agyStuck = agySubmitted.replace("\n>\n────", "\n> 【rex-lark 飞书投递】 我准备休息了，你审计完之后推进优化吧。\n────");
  const piSubmitted = ["❯", "────────────", "✽ Processing… (1m 26s)", "────────────", "❯", "────────────", "rex-lark-bridge | main"].join("\n");
  const piStuck = ["❯", "────────────", "❯ 【rex-lark 飞书投递】 run the tests", "────────────", "rex-lark-bridge | main"].join("\n");

  test("a message echoed into the transcript (Antigravity steering) is not a pending draft", () => {
    expect(draftPending(agySubmitted, "【rex-lark 飞书投递】 我准备休息了")).toBe(false);
  });
  test("a draft still in the input box is pending, whatever the prompt style", () => {
    expect(draftPending(agyStuck, "【rex-lark 飞书投递】 我准备休息了")).toBe(true);
    expect(draftPending(piStuck, "【rex-lark 飞书投递】 run the t")).toBe(true);
    expect(draftPending(piSubmitted, "【rex-lark 飞书投递】 run the t")).toBe(false);
  });
  test("Devin's ❭ prompt and a boxed draft are recognised as pending", () => {
    expect(draftPending("⏺ ~/Coding/x\n──────────\n❭ hello stuck\n──────────\nSWE-2.1 Max", "hello stuck")).toBe(true);
    expect(draftPending("╭──────╮\n│ ❯ hello stuck   │\n╰──────╯\nfooter", "hello stuck")).toBe(true);
    expect(draftPending("╭──────╮\n│ ❯ ▏             │\n╰──────╯\nfooter", "hello stuck")).toBe(false);
  });
  test("without any prompt line it falls back to the last lines", () => {
    expect(draftPending("plain terminal\nhello stuck", "hello stuck")).toBe(true);
    expect(draftPending("plain terminal\nhello sent", "hello stuck")).toBe(false);
  });
});

describe("inbox retention", () => {
  test("msUntilNextLocalHour lands on the next HH:00 local time", () => {
    const at = (h: number, m: number, s = 0) => new Date(2026, 10, 26, h, m, s);
    expect(msUntilNextLocalHour(3, at(2, 59, 0))).toBe(60_000);
    expect(msUntilNextLocalHour(3, at(3, 0, 30))).toBe(24 * 3600_000 - 30_000);
    expect(msUntilNextLocalHour(3, at(15, 0, 0))).toBe(12 * 3600_000);
  });

  test("pruneInbox deletes only files older than the retention", () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-inbox-"));
    writeFileSync(join(dir, "old.png"), "x", { mode: 0o600 });
    writeFileSync(join(dir, "new.png"), "x", { mode: 0o600 });
    const now = Date.now();
    expect(pruneInbox(dir, now)).toEqual({ expired: 0, evicted: 0 });
    expect(pruneInbox(dir, now + 7 * 24 * 3600_1000)).toEqual({ expired: 2, evicted: 0 });
    expect(pruneInbox(join(dir, "missing"), now)).toEqual({ expired: 0, evicted: 0 });
  });

  test("beyond the size budget the oldest files go first", () => {
    const dir = mkdtempSync(join(tmpdir(), "rlb-inbox-"));
    const files = ["a", "b", "c"].map((n, i) => {
      const p = join(dir, `${n}.bin`);
      writeFileSync(p, Buffer.alloc(600, 1), { mode: 0o600 });
      const t = new Date(Date.now() - (10 - i) * 60_000); // a oldest, c newest
      utimesSync(p, t, t);
      return p;
    });
    expect(pruneInbox(dir, Date.now(), 1500)).toEqual({ expired: 0, evicted: 1 }); // a goes
    expect(existsSync(files[0]!)).toBe(false);
    expect(existsSync(files[2]!)).toBe(true);
    expect(pruneInbox(dir, Date.now(), 100)).toEqual({ expired: 0, evicted: 2 }); // everything over budget
  });
});
