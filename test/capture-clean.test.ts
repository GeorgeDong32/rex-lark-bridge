import { describe, expect, test } from "bun:test";
import {
  cleanCapture,
  draftPending,
  escapeLarkMarkdown,
  fenceSafe,
  formatTime,
  isBorderLine,
  redactCodes,
  stripAnsi,
  truncateTail,
} from "../src/bridge/capture-clean.ts";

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

describe("truncateTail cuts at a code-point boundary", () => {
  const limits = { tailLines: 30, maxLines: 40, maxChars: 1200 };
  test("a cut that lands inside a surrogate pair drops the whole character: every kept line is well-formed UTF-16", () => {
    const lines = ["😀".repeat(100) + "b".repeat(1001), "👍🏽".repeat(80) + "z".repeat(1045), "x".repeat(1197) + "😀😀" + "b".repeat(50)];
    for (const line of lines) {
      const kept = truncateTail([line], limits).lines;
      expect(kept.length).toBe(1);
      expect(kept[0]!.startsWith("…")).toBe(true);
      expect(kept[0]!.isWellFormed()).toBe(true);
    }
    for (let cut = 0; cut < 8; cut++) {
      const line = "a".repeat(1196 - cut) + "😀😀😀" + "b".repeat(20 + cut);
      expect(truncateTail([line], limits).lines[0]!.isWellFormed()).toBe(true);
    }
  });
});

describe("redactCodes covers every spelling that redeems", () => {
  test("a live code is masked in the exact form and in the case and separator variants normalizeCode accepts", () => {
    const out = redactCodes("bind K7Q2XF / k7q2xf / K7Q2-XF / k7---q2xf / k7_q2 xf / ok 7 q 2 x f", ["K7Q2XF"]);
    expect(out).toBe("bind ▪▪▪▪▪▪ / ▪▪▪▪▪▪ / ▪▪▪▪▪▪▪ / ▪▪▪▪▪▪▪▪▪ / ▪▪▪▪▪▪▪▪ / o▪▪▪▪▪▪▪▪▪▪▪"); // "ok 7 q 2 x f" contains a redeemable spelling too
    expect(out).not.toMatch(/[kK][^A-Za-z0-9]{0,3}7[^A-Za-z0-9]{0,3}[qQ]/);
  });
  test("a code-like word that does not redeem stays", () => {
    expect(redactCodes("K7Q2XG stays", ["K7Q2XF"])).toBe("K7Q2XG stays");
    expect(redactCodes("k    7q2xf", ["K7Q2XF"])).toBe("k    7q2xf"); // beyond three separator characters: the documented limit
    expect(redactCodes("no codes", [])).toBe("no codes");
  });
});

describe("cleanCapture keeps only printable text", () => {
  test("DCS, APC and two-byte escape sequences go, and so does any control character left in a line", () => {
    expect(cleanCapture("a\x1b7b")).toEqual(["ab"]);
    expect(cleanCapture("\x1bP$qm\x1b\\text")).toEqual(["text"]);
    expect(cleanCapture("\x1b_GaGVsbG8=\x1b\\x\x1b]8;;https://x\x1b\\y")).toEqual(["xy"]);
    expect(cleanCapture("a\u0000b\rc")).toEqual(["abc"]);
    expect(cleanCapture("tab\tstays")).toEqual(["tab\tstays"]);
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
    "acme-app | devin/workbench | Gemini 4 Neon",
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
