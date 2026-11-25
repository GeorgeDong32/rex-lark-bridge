import { describe, expect, test } from "bun:test";
import { mkdtempSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  isPathPrefix,
  matchRoute,
  matchWorkspaceName,
  normalizeInboundText,
  parseCommand,
  parseThreadId,
  threadId,
  workspaceRoot,
} from "../src/bridge/commands.ts";

describe("path routing", () => {
  test("prefix matches on path segments only", () => {
    expect(isPathPrefix("/a/b", "/a/b")).toBe(true);
    expect(isPathPrefix("/a/b", "/a/b/c")).toBe(true);
    expect(isPathPrefix("/a/b", "/a/bc")).toBe(false);
    expect(isPathPrefix("/a/b/", "/a/b/c")).toBe(true);
  });

  test("longest route wins, routes are matched against the real cwd", () => {
    const routes: { path: string; chat: string }[] = [
      { path: "/Users/x/Coding/Foo", chat: "A" },
      { path: "/Users/x/Coding", chat: "B" },
    ];
    expect(matchRoute(routes, "/Users/x/Coding/Foo/src")?.chat).toBe("A");
    expect(matchRoute(routes, "/Users/x/Coding/Bar")?.chat).toBe("B");
    expect(matchRoute(routes, "/elsewhere")).toBeUndefined();
  });

  test("workspaceRoot walks up to .git", () => {
    const tmp = mkdtempSync(join(tmpdir(), "rlb-"));
    mkdirSync(join(tmp, "repo", ".git"), { recursive: true });
    mkdirSync(join(tmp, "repo", "packages", "a"), { recursive: true });
    expect(workspaceRoot(join(tmp, "repo", "packages", "a"))).toBe(join(tmp, "repo"));
    expect(workspaceRoot(tmp)).toBe(tmp);
  });

  test("bind name matches basename or path suffix", () => {
    const roots = ["/Users/x/Coding/Foo", "/opt/Foo", "/Users/x/foo", "/Users/x/Coding/my-foo"];
    expect(matchWorkspaceName("Foo", roots)).toEqual(["/Users/x/Coding/Foo", "/opt/Foo"]);
    expect(matchWorkspaceName("Coding/Foo", roots)).toEqual(["/Users/x/Coding/Foo"]);
    expect(matchWorkspaceName("nope", roots)).toEqual([]);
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

describe("inbound text", () => {
  test("commands are recognised only by their first word after the mention", () => {
    expect(parseCommand("@rex-mini bind Foo")).toEqual({ name: "bind", arg: "Foo" });
    expect(parseCommand("@_user_1 status")).toEqual({ name: "status", arg: "" });
    expect(parseCommand("help")).toEqual({ name: "help", arg: "" });
    expect(parseCommand("@rex-mini binder is loose")).toBeNull();
    expect(parseCommand("continue")).toBeNull();
  });

  test("inbound text becomes a single line without the mention", () => {
    expect(normalizeInboundText("@rex-mini  run the tests\n\nthen   report")).toBe("run the tests then report");
    expect(normalizeInboundText("@rex-mini")).toBe("");
  });
});
