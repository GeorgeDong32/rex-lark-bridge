export const MAX_EVENT_LINE = 1 << 20;
/** How many things are asked of the `rex` CLI at once, when several could be: more does not answer sooner. */
export const REX_CONCURRENCY = 5;

/**
 * Split a byte stream into lines with a per-line cap. A line that exceeds the cap is dropped whole,
 * even when its newline arrives in the same chunk or only several chunks later (discard state).
 */
export function createLineSplitter(max: number) {
  let buf = "";
  let discarding = false;
  const drain = (): string[] => {
    const out: string[] = [];
    for (;;) {
      const nl = buf.indexOf("\n");
      if (nl === -1) {
        if (buf.length > max) {
          buf = "";
          discarding = true;
        }
        break;
      }
      const line = buf.slice(0, nl);
      buf = buf.slice(nl + 1);
      if (discarding) {
        discarding = false; // that newline ended the oversized line
        continue;
      }
      if (line.length <= max) out.push(line);
    }
    return out;
  };
  return {
    push(chunk: string): string[] {
      buf += chunk;
      return drain();
    },
    /** Whatever is left after the stream ended (nothing when the stream is well-formed). */
    end(): string {
      const rest = discarding ? "" : buf;
      buf = "";
      discarding = false;
      return rest;
    },
  };
}

import type { BlockInfo, ProcessInfo, ProgramStatus, SessionInfo } from "../types.ts";

export class RexCliError extends Error {
  constructor(
    message: string,
    readonly args: string[],
    readonly stderr: string,
    readonly exitCode: number,
  ) {
    super(message);
  }
}

/** The only place that spawns `rex`. Every call is a short-lived CLI invocation (~20ms). */
export class RexCli {
  constructor(readonly bin: string) {}

  async run(args: string[]): Promise<string> {
    const proc = Bun.spawn([this.bin, ...args], { stdout: "pipe", stderr: "pipe", stdin: "ignore" });
    const [stdout, stderr, exitCode] = await Promise.all([new Response(proc.stdout).text(), new Response(proc.stderr).text(), proc.exited]);
    if (exitCode !== 0) throw new RexCliError(`rex ${args[0]} 退出码 ${exitCode}`, args, stderr.trim(), exitCode);
    return stdout;
  }

  async json<T>(args: string[]): Promise<T> {
    const out = await this.run(args);
    try {
      return JSON.parse(out) as T;
    } catch {
      throw new RexCliError(`rex ${args.join(" ")} 输出不是 JSON`, args, out.slice(0, 200), 0);
    }
  }

  listSessions(): Promise<{ sessions: SessionInfo[] }> {
    return this.json(["ls", "--json"]);
  }

  listBlocks(sessionId: string): Promise<{ blocks: BlockInfo[] }> {
    return this.json(["block", "ls", "-s", sessionId, "--json"]);
  }

  async inspectBlock(blockId: string, sessionId: string): Promise<{ session_id: string; block: BlockInfo } | null> {
    try {
      return await this.json(["block", "inspect", blockId, "-s", sessionId, "--json"]);
    } catch (err) {
      if (err instanceof RexCliError && /not found/i.test(err.stderr)) return null;
      throw err;
    }
  }

  blockProcess(blockId: string, sessionId: string): Promise<ProcessInfo> {
    return this.json(["block", "call", "-b", blockId, "-s", sessionId, "process"]);
  }

  programStatus(blockId: string, sessionId: string): Promise<ProgramStatus> {
    return this.json(["block", "call", "-b", blockId, "-s", sessionId, "program_status"]);
  }

  capture(blockId: string, sessionId: string): Promise<string> {
    return this.run(["capture", "-b", blockId, "-s", sessionId, "--trim", "--unwrap"]);
  }

  send(blockId: string, sessionId: string, text: string): Promise<void> {
    return this.run(["send", "-b", blockId, "-s", sessionId, text]).then(() => undefined);
  }

  sendKey(blockId: string, sessionId: string, key: string): Promise<void> {
    return this.run(["send-key", "-b", blockId, "-s", sessionId, key]).then(() => undefined);
  }

  /** Lines of `rex events --all --json` until the stream ends or `signal` aborts. Reconnecting is the caller's job. */
  async *events(signal: AbortSignal): AsyncGenerator<string> {
    const proc = Bun.spawn([this.bin, "events", "--all", "--json"], {
      stdout: "pipe",
      // Never pipe stderr here: nobody reads it, and a full pipe would stall the event stream silently.
      stderr: "ignore",
      stdin: "ignore",
      signal,
    });
    const decoder = new TextDecoder();
    const lines = createLineSplitter(MAX_EVENT_LINE);
    const reader = proc.stdout.getReader();
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        for (const line of lines.push(decoder.decode(value, { stream: true }))) yield line;
      }
      for (const line of lines.push(decoder.decode())) yield line;
      const rest = lines.end();
      if (rest.trim()) yield rest;
    } finally {
      reader.releaseLock();
      if (proc.exitCode === null) proc.kill();
      await proc.exited.catch(() => undefined);
    }
  }
}
