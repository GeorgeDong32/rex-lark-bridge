#!/usr/bin/env bun
import { existsSync } from "node:fs";
import { basename } from "node:path";
import { dbPath, inboxDir, loadConfig, configPath, readCredentials, saveConfig, sockPath } from "./config.ts";
import { openDb, Bindings } from "./db.ts";
import { resolveRexBin, shortId } from "./rex-bin.ts";
import { Bridge, BIND_TTL_MS } from "./bridge/bridge.ts";
import { workspaceRoot } from "./bridge/commands.ts";
import { createConsoleTransport } from "./bridge/console.ts";
import { createLarkTransport } from "./bridge/lark.ts";
import { startLocalServer } from "./bridge/local-server.ts";
import { RexCli } from "./bridge/rex-cli.ts";
import { watchRexEvents } from "./bridge/rex-watcher.ts";
import { describeStatus } from "./bridge/status.ts";

const log = (msg: string) => console.error(`[${new Date().toLocaleTimeString("zh-CN", { hour12: false })}] ${msg}`);

const USAGE = `rex-lark — Rex 终端 agent 状态 ↔ 飞书 桥接器

  rex-lark init                       扫码创建本机飞书 bot，打印 LARK_APP_ID / LARK_APP_SECRET 的 export 行
  rex-lark bind [--block <id>] [--ttl <分钟>]
                                      在目标终端里运行：打印一次性 bind id，然后去飞书群里发 @机器人 bind <id>
  rex-lark start [--dry-run]          启动 bridge（--dry-run 只打印卡片，不连飞书）
  rex-lark status                     查看绑定、待确认的 bind id、线程表
  rex-lark bindings ls | rm <chat_id> | add --block <id> --chat <chat_id> [--session <id>]
                                      不经飞书直接管理绑定（dry-run 时 --chat 可填 dry-run）
  rex-lark send --block <id> [--session <id>] "<text>"
                                      与飞书入站相同的注入路径（含 agent 存活校验），本地调试用
  rex-lark reply "<text>" | notify "<text>"
                                      agent 用：把回答/通知发回本终端绑定的飞书群（经正在跑的 bridge）

配置：${configPath()}（非敏感）  密钥：环境变量 LARK_APP_ID / LARK_APP_SECRET  状态库：${dbPath()}  socket：${sockPath()}
`;

async function cmdInit(): Promise<number> {
  const { registerLarkApp } = await import("@larksuite/vercel-chat-adapter");
  const qrcode = (await import("qrcode-terminal")).default;
  console.log("用飞书手机端扫码，为本机创建 bot（权限与事件订阅由扫码流程自动配置）：");
  const result = await registerLarkApp({
    onQRCodeReady: ({ url, expireIn }) => {
      console.log(`\n扫码链接（${Math.round(expireIn / 60)} 分钟内有效，可在手机飞书里打开）：\n${url}\n`);
      qrcode.generate(url, { small: true });
    },
    onStatusChange: ({ status }) => console.log("状态:", status),
  });
  console.log(
    `\n完成。把下面两行加入 ~/.zshrc（密钥只放环境变量，不落盘）：\n\n` +
      `export LARK_APP_ID=${result.client_id}\nexport LARK_APP_SECRET=${result.client_secret}\n\n` +
      `然后：飞书客户端建群并拉入 bot → rex-lark start → 在目标终端里 rex-lark bind → 群里 @机器人 bind <id>\n`,
  );
  if (!existsSync(configPath())) saveConfig({});
  console.log(`配置文件：${configPath()}`);
  return 0;
}

/** Find the session that owns a block when only the block id is known (`REX_BLOCK` alone). */
async function resolveSession(cli: RexCli, blockId: string): Promise<string | null> {
  const { sessions } = await cli.listSessions();
  for (const s of sessions) {
    const { blocks } = await cli.listBlocks(s.session_id).catch(() => ({ blocks: [] }));
    if (blocks.some((b) => b.block_id === blockId)) return s.session_id;
  }
  return null;
}

function flag(args: string[], name: string): string | undefined {
  const i = args.indexOf(name);
  return i !== -1 ? args[i + 1] : undefined;
}

async function cmdBind(args: string[]): Promise<number> {
  const blockId = flag(args, "--block") ?? process.env.REX_BLOCK;
  if (!blockId) {
    console.error("请在 Rex 终端里运行（会自动带 REX_BLOCK），或用 --block <id> 指定目标终端。");
    return 1;
  }
  const ttlMin = Number(flag(args, "--ttl") ?? BIND_TTL_MS / 60000);
  const config = loadConfig();
  const db = openDb(dbPath());
  const cli = new RexCli(resolveRexBin(config.rexBin));
  const bridge = new Bridge({ db, config, cli, transport: createConsoleTransport(() => {}), log });
  try {
    const sessionId = flag(args, "--session") ?? (await resolveSession(cli, blockId));
    if (!sessionId) {
      console.error(`找不到窗格 ${blockId}`);
      return 1;
    }
    const req = await bridge.createBindRequest(blockId, sessionId, ttlMin * 60_000);
    console.log(`bind id: ${req.code}   （${ttlMin} 分钟内有效，一次性）`);
    console.log(`目标终端: ${shortId(blockId)} · ${req.path}`);
    console.log(`\n在飞书群里发送：@机器人 bind ${req.code}`);
    return 0;
  } finally {
    db.close();
  }
}

async function cmdBindings(args: string[]): Promise<number> {
  const db = openDb(dbPath());
  const [sub, target] = args;
  try {
    if (sub === "ls" || sub === "list" || sub === undefined) {
      const list = Bindings.list(db);
      console.log(list.length ? list.map((b) => `${b.chat_id}\t${b.label ?? b.path}\t终端 ${shortId(b.block_id)}`).join("\n") : "没有绑定");
      return 0;
    }
    if (!target) {
      console.log(USAGE);
      return 1;
    }
    if (sub === "rm" || sub === "remove") {
      console.log(Bindings.remove(db, target) ? `已解除 ${target}` : `没有绑定 ${target}`);
      return 0;
    }
    if (sub === "add") {
      const chatId = flag(args, "--chat");
      if (!chatId) {
        console.error("bindings add 需要 --chat <chat_id>（dry-run 可填 dry-run）");
        return 1;
      }
      const config = loadConfig();
      const cli = new RexCli(resolveRexBin(config.rexBin));
      const sessionId = flag(args, "--session") ?? (await resolveSession(cli, target));
      if (!sessionId) {
        console.error(`找不到窗格 ${target}`);
        return 1;
      }
      const proc = await cli.blockProcess(target, sessionId);
      const cwd = proc.foreground?.cwd ?? proc.child?.cwd ?? proc.ancestors?.at(-1)?.cwd ?? "/";
      const path = workspaceRoot(cwd);
      Bindings.add(db, { chat_id: chatId, block_id: target, session_id: sessionId, path, label: basename(path) });
      console.log(`已绑定 ${chatId} → ${path}（终端 ${shortId(target)}）`);
      return 0;
    }
    console.log(USAGE);
    return 1;
  } finally {
    db.close();
  }
}

async function cmdStart(dryRun: boolean): Promise<number> {
  const config = loadConfig();
  const db = openDb(dbPath());
  const cli = new RexCli(resolveRexBin(config.rexBin));
  let transport;
  if (dryRun) {
    transport = createConsoleTransport();
  } else {
    const creds = readCredentials();
    if (!creds) {
      log("缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）；只看出站可用 --dry-run");
      return 1;
    }
    transport = createLarkTransport({
      ...creds,
      domain: config.domain,
      userName: process.env.LARK_BOT_USERNAME ?? "rex-lark",
      inboxDir: inboxDir(),
      log,
    });
  }
  const bridge = new Bridge({ db, config, cli, transport, log });
  bridge.bindInbound();
  await transport.start();
  const server = await startLocalServer({ sockPath: sockPath(), send: (b) => bridge.sendFromAgent(b.blockId, b.text, b.kind) });
  log(`${dryRun ? "dry-run " : ""}bridge 已启动，rex=${cli.bin}，socket=${sockPath()}`);

  const controller = new AbortController();
  const stop = () => void controller.abort();
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
  try {
    for await (const ev of watchRexEvents(cli, { log, signal: controller.signal })) {
      try {
        await bridge.handle(ev);
      } catch (err) {
        log(`处理事件失败: ${err instanceof Error ? err.message : String(err)}`);
      }
    }
  } finally {
    await server.stop();
    await bridge.stop();
    await transport.stop();
    db.close();
    log("bridge 已停止");
  }
  return 0;
}

/** `rex-lark reply` / `notify`: hand the text to the running bridge over its Unix socket. */
async function cmdAgentSend(kind: "reply" | "notify", args: string[]): Promise<number> {
  const blockId = flag(args, "--block") ?? process.env.REX_BLOCK;
  const text = args.filter((a) => !a.startsWith("--") && args[args.indexOf(a) - 1] !== "--block").join(" ").trim();
  if (!blockId || !text) {
    console.log(USAGE);
    return 1;
  }
  try {
    const res = await fetch("http://rex-lark/v1/send", {
      unix: sockPath(),
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ blockId, text, kind }),
    });
    const body = (await res.json()) as { ok: boolean; chatId?: string; reason?: string };
    if (body.ok) {
      console.log(`已发到飞书群 ${body.chatId}`);
      return 0;
    }
    console.error(`未发送：${body.reason}`);
    return 1;
  } catch (err) {
    console.error(`bridge 未运行或不可达（先 rex-lark start）：${err instanceof Error ? err.message : String(err)}`);
    return 1;
  }
}

async function cmdStatus(): Promise<number> {
  const config = loadConfig();
  const db = openDb(dbPath());
  const rexBin = (() => {
    try {
      return resolveRexBin(config.rexBin);
    } catch (err) {
      return `不可用：${err instanceof Error ? err.message : String(err)}`;
    }
  })();
  console.log(describeStatus(db, { rexBin, credentials: readCredentials() ? "ok" : "missing" }));
  db.close();
  return 0;
}

async function cmdSend(args: string[]): Promise<number> {
  const blockId = flag(args, "--block");
  const text = args.filter((a, i) => !a.startsWith("--") && args[i - 1] !== "--block" && args[i - 1] !== "--session").join(" ");
  if (!blockId || !text) {
    console.log(USAGE);
    return 1;
  }
  const config = loadConfig();
  const db = openDb(dbPath());
  const cli = new RexCli(resolveRexBin(config.rexBin));
  const bridge = new Bridge({ db, config, cli, transport: createConsoleTransport(() => {}), log });
  try {
    const session = flag(args, "--session") ?? (await resolveSession(cli, blockId));
    if (!session) {
      console.error(`找不到窗格 ${blockId}`);
      return 1;
    }
    const result = await bridge.injectText(blockId, session, text);
    console.log(result.ok ? `已注入 ${blockId}` : `未注入：${result.reason}`);
    return result.ok ? 0 : 1;
  } finally {
    db.close();
  }
}

async function main(argv: string[]): Promise<number> {
  const [cmd, ...rest] = argv;
  switch (cmd) {
    case "init":
      return cmdInit();
    case "bind":
      return cmdBind(rest);
    case "start":
      return cmdStart(rest.includes("--dry-run"));
    case "status":
      return cmdStatus();
    case "bindings":
      return cmdBindings(rest);
    case "send":
      return cmdSend(rest);
    case "reply":
      return cmdAgentSend("reply", rest);
    case "notify":
      return cmdAgentSend("notify", rest);
    default:
      console.log(USAGE);
      return cmd === "help" || cmd === "--help" || cmd === undefined ? 0 : 1;
  }
}

process.exitCode = await main(process.argv.slice(2));
