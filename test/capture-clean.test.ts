import { describe, expect, test } from "bun:test";
import { cleanCapture, escapeLarkMarkdown, fenceSafe, formatTime, isBorderLine, stripAnsi, truncateTail } from "../src/bridge/capture-clean.ts";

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
