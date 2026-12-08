/** `rex-lark start`: the bridge with its Feishu transports. Loaded only for that command, so no other command pays for the Feishu SDK. */
import { dbPath, inboxDir, loadConfig, sockPath, type Config } from "./config.ts";
import { openDb, Bindings } from "./db.ts";
import { DEFAULT_PROFILE, loadProfiles, storedProfiles } from "./profiles.ts";
import type { Database } from "bun:sqlite";
import { resolveRexBin } from "./rex-bin.ts";
import { Bridge } from "./bridge/bridge.ts";
import { createInboxSweeper, type Timers } from "./bridge/inbox.ts";
import { createConsoleTransport } from "./bridge/console.ts";
import { createLarkDirectTransport } from "./bridge/lark-direct.ts";
import { bridgeIsRunning } from "./bridge/bridge-client.ts";
import { SocketInUseError, startLocalServer } from "./bridge/local-server.ts";
import { RexCli } from "./bridge/rex-cli.ts";
import { watchRexEvents } from "./bridge/rex-watcher.ts";
import type { Transport } from "./bridge/transport.ts";

export interface ServeBridgeDeps {
  db: Database;
  config: Config;
  cli: RexCli;
  transports: Map<string, Transport>;
  log: (msg: string) => void;
  /** What `rex-lark status` reports: every connected identity, and the default one's bot name. */
  identity: { name: string; botName?: string }[];
  sockPath: string;
  /** Called when the watchdog gives up on a Feishu connection. */
  onFatal?: (reason: string) => void;
  /** Timers the bridge runs on; the host's when left out. */
  timers?: Timers;
}

/**
 * The one adapter between the Unix socket and the bridge: every route the CLI can reach goes through
 * here. With `watch` it also runs the Rex event loop until `stop()`.
 */
export async function serveBridge(
  deps: ServeBridgeDeps,
  opts: { watch: boolean; dryRun?: boolean },
): Promise<{ bridge: Bridge; done: Promise<void>; stop(): Promise<void> }> {
  const { db, config, cli, transports, log } = deps;
  const inbox = createInboxSweeper({ dir: inboxDir(), maxBytes: config.inboxMaxBytes, onLog: log });
  const bridge = new Bridge({ db, config, cli, transports, log, inbox, onFatal: deps.onFatal, timers: deps.timers });
  await bridge.bindInbound();
  const startedAt = new Date().toISOString();
  const botName = deps.identity.find((c) => c.name === DEFAULT_PROFILE)?.botName;
  let server: Awaited<ReturnType<typeof startLocalServer>>;
  try {
    server = await startLocalServer({
      sockPath: deps.sockPath,
      status: () => {
        bridge.warmChatLabels();
        return {
          startedAt,
          bindings: Bindings.list(db).length,
          botName,
          profiles: deps.identity,
          streams: bridge.streamStatuses(),
          chatLabels: bridge.chatLabels(),
          rssBytes: process.memoryUsage().rss,
          rexEventsConnected: bridge.rexEventsConnected(),
          health: bridge.transportHealth(),
        };
      },
      send: (b) =>
        b.chatId !== undefined
          ? bridge.sendFromAgent({ profile: b.profile ?? DEFAULT_PROFILE, chatId: b.chatId }, b.text, b.kind, b.files ?? [])
          : bridge.sendFromAgent(b.blockId, b.text, b.kind, b.files ?? [], b.to),
      monitor: (on) => bridge.setMonitor(on),
      inbound: (profile, chats) => bridge.attachListener(profile, chats),
      unbind: (profile, chatId) => bridge.releaseChat(profile, chatId),
    });
  } catch (err) {
    await bridge.stop();
    for (const t of transports.values()) await t.stop();
    db.close();
    throw err;
  }
  log(`${opts.dryRun ? "dry-run " : ""}bridge 已启动，rex=${cli.bin}，socket=${deps.sockPath}`);
  const controller = new AbortController();
  const done = opts.watch
    ? (async () => {
        for await (const ev of watchRexEvents(cli, { log, signal: controller.signal })) {
          try {
            await bridge.handle(ev);
          } catch (err) {
            log(`处理事件失败: ${err instanceof Error ? err.message : String(err)}`);
          }
        }
      })()
    : Promise.resolve();
  let stopped: Promise<void> | null = null;
  return {
    bridge,
    done,
    stop() {
      stopped ??= (async () => {
        controller.abort();
        await done.catch(() => undefined);
        await bridge.stop(); // the listeners get their end frames while the socket still serves them
        await server.stop();
        for (const t of transports.values()) await t.stop();
        db.close();
        log("bridge 已停止");
      })();
      return stopped;
    },
  };
}

/** `rex-lark start`: connect every profile to Feishu, then serve the bridge until SIGINT or SIGTERM. */
export async function startBridge(dryRun: boolean, log: (msg: string) => void): Promise<number> {
  const config = loadConfig();
  const db = openDb(dbPath());
  const cli = new RexCli(resolveRexBin(config.rexBin));
  const profiles = loadProfiles();
  if (!dryRun && !profiles.has(DEFAULT_PROFILE)) {
    log("缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）；只看出站可用 --dry-run");
    return 1;
  }
  if (await bridgeIsRunning(sockPath())) {
    log("已有 bridge 在运行（socket 有响应）；两个实例会分摊飞书事件并重复注入，先停掉它");
    return 1;
  }
  const transports = new Map<string, Transport>();
  const connected: { name: string; botName?: string }[] = [];
  for (const profile of dryRun ? new Set([DEFAULT_PROFILE, ...storedProfiles()]) : profiles.keys()) {
    if (dryRun) {
      const t = createConsoleTransport(profile);
      await t.start();
      transports.set(profile, t);
      connected.push({ name: profile });
      continue;
    }
    const transport = createLarkDirectTransport({
      ...profiles.get(profile)!,
      domain: config.domain,
      userName: profile === DEFAULT_PROFILE ? (process.env.LARK_BOT_USERNAME ?? "rex-lark") : profile,
      inboxDir: inboxDir(),
      inboxMaxBytes: config.inboxMaxBytes,
      log,
    });
    try {
      await transport.start();
    } catch (err) {
      if (profile === DEFAULT_PROFILE) throw err;
      log(`profile ${profile} 连接失败，该身份本次不服务：${err instanceof Error ? err.message : String(err)}`);
      continue;
    }
    transports.set(profile, transport);
    const botName = await transport.botName?.().catch(() => undefined);
    if (botName) log(`bot（${profile}）：${botName}`);
    connected.push({ name: profile, botName });
  }
  let giveUp: (code: number) => void = () => undefined;
  const served = await serveBridge(
    {
      db,
      config,
      cli,
      transports,
      log,
      identity: connected,
      sockPath: sockPath(),
      onFatal: (reason) => {
        log(reason);
        giveUp(1);
      },
    },
    { watch: true, dryRun },
  ).catch((err: unknown) => {
    if (err instanceof SocketInUseError) {
      log(`已有 bridge 在运行或 socket 被占用（${err.message}）；两个实例会分摊飞书事件并重复注入，先停掉它`);
      return null;
    }
    throw err;
  });
  if (!served) return 1;
  return runUntilStopped(served, (stop) => void (giveUp = stop));
}

/**
 * Serve until SIGINT, SIGTERM, or the watchdog giving up on a Feishu connection, which is the one way out with
 * a non-zero exit code: launchd then starts the bridge again. The exit code is what `rex-lark start` returns.
 */
export async function runUntilStopped(
  served: { done: Promise<void>; stop(): Promise<void> },
  registerGiveUp: (stop: (code: number) => void) => void,
): Promise<number> {
  let exitCode = 0;
  const stop = (code = 0) => {
    exitCode = code;
    void served.stop();
  };
  // A signal handler is called with the signal's name, which is not an exit code.
  const onSignal = () => stop();
  registerGiveUp(stop);
  process.on("SIGINT", onSignal);
  process.on("SIGTERM", onSignal);
  try {
    await served.done;
    await served.stop();
  } finally {
    process.removeListener("SIGINT", onSignal);
    process.removeListener("SIGTERM", onSignal);
  }
  return exitCode;
}
