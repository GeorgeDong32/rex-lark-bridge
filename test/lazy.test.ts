import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";

const root = resolve(import.meta.dir, "..");

/** What a file loads when it is evaluated: its static imports. `import type` is erased, `import()` is not followed. */
function staticImports(file: string): string[] {
  const out: string[] = [];
  for (const m of readFileSync(file, "utf8").matchAll(/^\s*(?:import|export)\s+(type\s+)?[^;]*?\sfrom\s*["']([^"']+)["']|^\s*import\s*["']([^"']+)["']/gm)) {
    if (!m[1]) out.push(m[2] ?? m[3]!);
  }
  return out;
}

/** Every file a module evaluates before its first command runs, and every package among them (`pkg:`…). */
function staticGraph(entry: string): Set<string> {
  const seen = new Set<string>();
  for (const file = [entry]; file.length;) {
    const current = file.pop()!;
    if (seen.has(current)) continue;
    seen.add(current);
    if (current.startsWith("pkg:")) continue;
    for (const spec of staticImports(current))
      file.push(
        spec.startsWith(".")
          ? resolve(dirname(current), spec)
          : `pkg:${spec
              .split("/")
              .slice(0, spec.startsWith("@") ? 2 : 1)
              .join("/")}`,
      );
  }
  return seen;
}

describe("the CLI loads the Feishu SDK for `start` and `init` only", () => {
  test("the modules `main` evaluates before it reads the command never reach the Feishu SDK stack, the transports or the JSX cards", () => {
    const graph = [...staticGraph(join(root, "src/cli.ts"))];
    const packages = graph.filter((g) => g.startsWith("pkg:"));
    expect(packages.filter((p) => /chat|larksuite|remark|unified|react|qrcode|mdast|micromark/.test(p))).toEqual([]);
    expect(graph.filter((g) => /\/bridge\/lark(-direct)?\.ts$|\/serve\.ts$|cards/.test(g))).toEqual([]);
  });
});
