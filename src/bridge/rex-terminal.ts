/**
 * Everything the bridge does to one Rex terminal tab: find its workspace, read its screen, and type
 * one line into it safely. `RexCli` is the only thing that spawns `rex`; this is the only place that
 * decides what gets typed (control characters never reach a TUI) and whether an Enter landed.
 */
import { existsSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";
import { draftPending, rootRecord } from "./capture-clean.ts";
import { stripControlChars } from "./commands.ts";
import { shortId } from "../rex-bin.ts";
import type { Config } from "../config.ts";
import type { RexCli } from "./rex-cli.ts";

export type InjectResult = { ok: true } | { ok: false; reason: string; /** The tab is gone: nothing left to inject into. */ gone?: true };

/** Nearest directory containing `.git`, else the cwd itself. */
export function workspaceRoot(cwd: string, exists: (p: string) => boolean = existsSync): string {
  const start = resolve(cwd);
  let dir = start;
  for (;;) {
    if (exists(join(dir, ".git"))) return dir;
    const parent = dirname(dir);
    if (parent === dir) return start;
    dir = parent;
  }
}

export interface Workspace {
  path: string;
  label: string;
}

export interface RexTerminalOptions extends Pick<Config, "submitDelayMs" | "submitVerifyMs"> {
  log: (msg: string) => void;
}

export interface RexTerminal {
  /** The tab's foreground process: the workspace root shown on cards and stored as a binding's label. */
  workspace(blockId: string, sessionId: string): Promise<Workspace>;
  /** The tab's label as Rex shows it; "" once the tab is gone. */
  label(blockId: string, sessionId: string): Promise<string>;
  /** The screen as text; "" when it cannot be read (logged). */
  screen(blockId: string, sessionId: string): Promise<string>;
  /** Type one line into the tab and press Enter; verifies that the draft left the input box. */
  inject(blockId: string, sessionId: string, text: string): Promise<InjectResult>;
}

export function createRexTerminal(cli: RexCli, opts: RexTerminalOptions): RexTerminal {
  const chains = new Map<string, Promise<void>>();

  /** Run `fn` after everything already queued for this tab. */
  const serialize = <T>(blockId: string, fn: () => Promise<T>): Promise<T> => {
    const prev = chains.get(blockId) ?? Promise.resolve();
    const run = prev.then(fn, fn);
    chains.set(
      blockId,
      run.then(
        () => undefined,
        () => undefined,
      ),
    );
    return run;
  };

  /**
   * Did the Enter submit? Either the 7501 root state moved (idle -> working is the usual answer to a
   * submitted message) or the screen no longer shows the draft in its last lines.
   */
  const submitted = async (blockId: string, sessionId: string, stateBefore: string | undefined, text: string): Promise<"yes" | "no" | "gone"> => {
    const deadline = Date.now() + opts.submitVerifyMs;
    // Short enough to stay on the prompt line even with double-width characters.
    const draft = text.slice(0, 20);
    for (;;) {
      const screen = await cli.capture(blockId, sessionId).catch(() => null);
      if (screen === null) return "gone";
      const status = await cli.programStatus(blockId, sessionId).catch(() => null);
      const state = status ? rootRecord(status.records)?.state : undefined;
      if ((state && state !== stateBefore) || !draftPending(screen, draft)) return "yes";
      const remaining = deadline - Date.now();
      if (remaining <= 0) return "no";
      await Bun.sleep(Math.min(400, remaining));
    }
  };

  return {
    async workspace(blockId, sessionId) {
      const info = await cli.inspectBlock(blockId, sessionId);
      if (!info) throw new Error(`窗格 ${blockId} 不存在`);
      const p = await cli.blockProcess(blockId, sessionId);
      const cwd = p.foreground?.cwd ?? p.child?.cwd ?? p.ancestors?.at(-1)?.cwd ?? info.block.label ?? "/";
      const path = workspaceRoot(cwd);
      return { path, label: basename(path) || path };
    },
    label: async (blockId, sessionId) => (await cli.inspectBlock(blockId, sessionId).catch(() => null))?.block.label ?? "",
    screen: (blockId, sessionId) =>
      cli.capture(blockId, sessionId).catch((err: unknown) => {
        opts.log(`[${shortId(blockId)}] capture 失败: ${err instanceof Error ? err.message : String(err)}`);
        return "";
      }),
    inject(blockId, sessionId, text) {
      // One line of printable characters only: a stray Ctrl-C, ESC or newline would be a keypress.
      // Tabs are C0 too and would be a completion keypress in a TUI: whitespace, but one line.
      const safe = stripControlChars(text).replace(/[\t\r\n]+/g, " ").trim();
      if (!safe) return Promise.resolve({ ok: false, reason: "没有可注入的文字" });
      return serialize(blockId, async () => {
        const info = await cli.inspectBlock(blockId, sessionId);
        if (!info) return { ok: false, reason: "终端已退出", gone: true as const };
        const [status, proc] = await Promise.all([cli.programStatus(blockId, sessionId), cli.blockProcess(blockId, sessionId)]);
        const root = rootRecord(status.records);
        const fg = proc.foreground;
        // Text + Enter only when the process that reported the 7501 root record is still the foreground
        // process, so a reply never lands in a bare shell after the agent has exited.
        if (!root?.owner?.pid || !fg || root.owner.pid !== fg.pid) return { ok: false, reason: "agent 已退出，未注入" };
        // Same recipe as rex-flow's flow-send: `rex send` only types; the Enter is separate and TUIs
        // drop it when it races the text. Then verify, and press Enter once more if the draft lingers.
        await cli.send(blockId, sessionId, safe);
        await Bun.sleep(opts.submitDelayMs);
        const stateBefore = root.state;
        for (let attempt = 1; ; attempt++) {
          await cli.sendKey(blockId, sessionId, "enter");
          const verdict = await submitted(blockId, sessionId, stateBefore, safe);
          if (verdict === "yes") return { ok: true };
          if (verdict === "gone") return { ok: false, reason: "终端已退出", gone: true };
          if (attempt >= 2) return { ok: false, reason: "按了两次回车，输入框里仍有文字（可能未提交），请到终端看一眼" };
          opts.log(`[${shortId(blockId)}] 回车后输入框仍有文字，再补一次回车`);
          await Bun.sleep(opts.submitDelayMs);
        }
      });
    },
  };
}
