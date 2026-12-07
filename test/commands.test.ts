import { describe, expect, test } from "bun:test";
import { mkdtempSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newBindCode, normalizeCode, normalizeInboundText, parseCommand } from "../src/bridge/commands.ts";
import { workspaceRoot } from "../src/bridge/rex-terminal.ts";
import { stripResourcePlaceholders } from "../src/bridge/lark-events.ts";

describe("workspaceRoot", () => {
  test("walks up to .git, else the cwd itself", () => {
    const tmp = mkdtempSync(join(tmpdir(), "rlb-"));
    mkdirSync(join(tmp, "repo", ".git"), { recursive: true });
    mkdirSync(join(tmp, "repo", "packages", "a"), { recursive: true });
    expect(workspaceRoot(join(tmp, "repo", "packages", "a"))).toBe(join(tmp, "repo"));
    expect(workspaceRoot(tmp)).toBe(tmp);
  });
});

describe("resource placeholders", () => {
  test("image and file placeholders are removed from the text", () => {
    expect(stripResourcePlaceholders('看看 ![image](img_k) 这个 <file key="f1" name="a.pdf"/>')).toBe("看看 这个");
  });
});

describe("bind codes", () => {
  test("six chars from the unambiguous alphabet, normalised from what people type", () => {
    const code = newBindCode();
    expect(code).toMatch(/^[A-HJ-NP-Z2-9]{6}$/);
    expect(normalizeCode(` ${code.toLowerCase()} `)).toBe(code);
    expect(normalizeCode("k7q2-xf")).toBe("K7Q2XF");
  });
});

describe("inbound text", () => {
  test("commands are recognised only by their first word after the mention", () => {
    expect(parseCommand("@rex-mini bind K7Q2XF")).toEqual({ name: "bind", arg: "K7Q2XF" });
    expect(parseCommand("@_user_1 status")).toEqual({ name: "status", arg: "" });
    expect(parseCommand("monitor on")).toEqual({ name: "monitor", arg: "on" });
    expect(parseCommand("help")).toEqual({ name: "help", arg: "" });
    expect(parseCommand("@rex-mini binder is loose")).toBeNull();
    expect(parseCommand("@rex-mini default")).toBeNull();
    expect(parseCommand("continue")).toBeNull();
  });

  test("inbound text becomes a single line without the mention or control characters", () => {
    expect(normalizeInboundText("@rex-mini  run the tests\n\nthen   report")).toBe("run the tests then report");
    expect(normalizeInboundText("@rex-mini")).toBe("");
    expect(normalizeInboundText("stop\u0003 now\u001b[31m ok \u2028 end")).toBe("stop now[31m ok end");
  });

  test("bidi controls and zero-width spaces go: they reorder or hide text for whoever reads the terminal", () => {
    expect(normalizeInboundText("ok \u202Egpj.exe")).toBe("ok gpj.exe");
    expect(normalizeInboundText("\u2066hide\u2069 \u061Cx\u202C \u200Bz")).toBe("hide x z");
  });

  test("marks that carry meaning stay: ZWNJ and ZWJ join Persian words and emoji sequences", () => {
    expect(normalizeInboundText("می\u200Cشود 👨\u200D👩")).toBe("می\u200Cشود 👨\u200D👩");
  });
});
