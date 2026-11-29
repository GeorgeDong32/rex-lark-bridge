import { describe, expect, test } from "bun:test";
import { mkdtempSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newBindCode, normalizeCode, normalizeInboundText, parseCommand, parseThreadId, threadId } from "../src/bridge/commands.ts";
import { workspaceRoot } from "../src/bridge/rex-terminal.ts";
import { stripResourcePlaceholders } from "../src/bridge/lark-resources.ts";

describe("workspaceRoot", () => {
  test("walks up to .git, else the cwd itself", () => {
    const tmp = mkdtempSync(join(tmpdir(), "rlb-"));
    mkdirSync(join(tmp, "repo", ".git"), { recursive: true });
    mkdirSync(join(tmp, "repo", "packages", "a"), { recursive: true });
    expect(workspaceRoot(join(tmp, "repo", "packages", "a"))).toBe(join(tmp, "repo"));
    expect(workspaceRoot(tmp)).toBe(tmp);
  });
});

describe("thread ids", () => {
  test("round trip, reject malformed", () => {
    expect(parseThreadId(threadId("oc_1", "om_2"))).toEqual({ chatId: "oc_1", rootId: "om_2" });
    expect(parseThreadId("lark:oc_1:")).toEqual({ chatId: "oc_1", rootId: "" });
    expect(parseThreadId("lark:oc_1")).toBeNull();
    expect(parseThreadId("slack:C1:x")).toBeNull();
  });
});

describe("resource placeholders", () => {
  test("image and file placeholders are removed from the text", () => {
    expect(stripResourcePlaceholders("看看 ![image](img_k) 这个 <file key=\"f1\" name=\"a.pdf\"/>")).toBe("看看 这个");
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
});
