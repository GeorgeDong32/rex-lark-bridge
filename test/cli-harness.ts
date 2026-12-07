import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { openDb } from "../src/db.ts";
import type { InjectBindingInput, StreamBindingInput } from "../src/db.ts";
import { DEFAULT_CONFIG, sockPath, type Config } from "../src/config.ts";
import { serveBridge } from "../src/serve.ts";
import type { Bridge } from "../src/bridge/bridge.ts";
import { BLOCK, BLOCK2, CLOCK0, fakeCli, recordingTransport, type Harness, seed } from "./harness.ts";
import type { TransportHealth } from "../src/bridge/transport.ts";

export interface HarnessOptions {
  profiles?: string[];
  /** The connection each recording transport reports; changed per profile afterwards to move the watchdog. */
  health?: Record<string, TransportHealth>;
  bindings?: (InjectBindingInput | StreamBindingInput)[];
  config?: Partial<Config>;
}

/**
 * A real bridge behind the real socket adapter, in a throwaway `REX_LARK_HOME` and without Feishu credentials, with recording
 * transports: `main([...])` from cli.ts runs against it exactly as the `rex-lark` binary would.
 */
/** Answers the Rex CLI the way a live tab would, for the known tabs; anything else is "not found". */
const rexStub = (known: string[]) => `#!/usr/bin/env bun
const KNOWN = ${JSON.stringify(known)};
const a = Bun.argv;
const flag = (name) => a[a.indexOf(name) + 1];
const out = (v) => console.log(JSON.stringify(v));
if (a.includes("inspect")) { const id = a[a.indexOf("inspect") + 1]; out(KNOWN.includes(id) ? { session_id: flag("-s"), block: { block_id: id, label: "shell", flavor: "com.superlogical.terminal", window_id: "w" } } : null); }
else if (a.includes("program_status")) out({ records: [] });
else if (a.includes("process")) out({ foreground: { pid: 4242, name: "zsh", argv0: "zsh", cwd: "/tmp/rlb-cli-cwd" }, child: null, ancestors: [] });
else if (a.includes("ls")) out(a.includes("-s") && flag("-s") ? { blocks: [] } : { sessions: [] });
else if (a.includes("capture")) console.log("❯ _");
`;

export async function startHarness(opts: HarnessOptions = {}) {
  const home = mkdtempSync(join(tmpdir(), "rlb-cli-"));
  const prevHome = process.env.REX_LARK_HOME;
  const prevBin = process.env.REX_BIN_DIR;
  const creds = ["LARK_APP_ID", "LARK_APP_SECRET"].map((k) => [k, process.env[k]] as const);
  process.env.REX_LARK_HOME = home;
  for (const [k] of creds) delete process.env[k];
  writeFileSync(join(home, "rex"), rexStub([BLOCK, BLOCK2]), { mode: 0o755 });
  process.env.REX_BIN_DIR = home;
  let db = openDb(join(home, "state.db"));
  const h: Harness = {
    posted: { cards: [], texts: [], reactions: [], unreacts: [], files: [] },
    byProfile: {},
    sent: [],
    keys: [],
    fetched: [],
    injected: [],
    logs: [],
    chatLabels: {},
    labelLookups: [],
    botIds: {},
    health: opts.health,
    emit: async () => undefined,
    emitAs: async () => undefined,
  };
  h.posted = h.byProfile.rex!;
  const profiles = opts.profiles ?? ["rex"];
  const transports = new Map(profiles.map((p) => [p, recordingTransport(h, p)]));
  h.emit = (msg) => h.emitAs("rex", msg);
  for (const b of opts.bindings ?? []) seed(db, b);
  const cli = fakeCli();
  const log = (m: string) => void h.logs.push(m);
  const start = () =>
    serveBridge(
      {
        db: (db = openDb(join(home, "state.db"))),
        config: { ...DEFAULT_CONFIG, hostLabel: "rlb-test-host", debounceMs: 30, blockedHoldMs: 40, submitDelayMs: 5, submitVerifyMs: 60, ...opts.config },
        cli,
        transports,
        log,
        identity: profiles.map((name) => ({ name, botName: `bot-${name}` })),
        sockPath: sockPath(),
      },
      { watch: false },
    );
  let served = await start();
  return {
    home,
    h,
    get db() {
      return db;
    },
    sockPath: sockPath(),
    bridge: (): Bridge => served.bridge,
    /** The bridge process going away and coming back, on the same socket path. */
    restart: async () => {
      await served.stop();
      served = await start();
    },
    stop: async () => {
      await served.stop();
      if (prevHome === undefined) delete process.env.REX_LARK_HOME;
      else process.env.REX_LARK_HOME = prevHome;
      if (prevBin === undefined) delete process.env.REX_BIN_DIR;
      else process.env.REX_BIN_DIR = prevBin;
      for (const [k, v] of creds) {
        if (v !== undefined) process.env[k] = v;
      }
      rmSync(home, { recursive: true, force: true });
    },
  };
}

export type CliHarness = Awaited<ReturnType<typeof startHarness>>;

export interface CliResult {
  code: number;
  out: string[];
  err: string[];
}

/** `main(argv)` with stdout and stderr captured; `env` is set for the call and restored after it. */
export async function cli(args: string[], env: Record<string, string | undefined> = {}): Promise<CliResult> {
  const out: string[] = [];
  const err: string[] = [];
  const log = console.log;
  const error = console.error;
  console.log = (...a: unknown[]) => void out.push(a.join(" "));
  console.error = (...a: unknown[]) => void err.push(a.join(" "));
  const prev = Object.fromEntries(Object.keys(env).map((k) => [k, process.env[k]]));
  for (const [k, v] of Object.entries(env)) {
    if (v === undefined) delete process.env[k];
    else process.env[k] = v;
  }
  try {
    const { main } = await import("../src/cli.ts");
    const code = await main(args);
    return { code, out, err };
  } finally {
    console.log = log;
    console.error = error;
    for (const [k, v] of Object.entries(prev)) {
      if (v === undefined) delete process.env[k];
      else process.env[k] = v;
    }
  }
}

export { CLOCK0 };
