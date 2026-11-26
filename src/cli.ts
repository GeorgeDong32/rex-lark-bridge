#!/usr/bin/env bun
import { existsSync } from "node:fs";
import { basename } from "node:path";
import { dbPath, loadConfig, configPath, readCredentials, saveConfig } from "./config.ts";
import { openDb, Routes } from "./db.ts";
import { resolveRexBin } from "./rex-bin.ts";
import { Bridge } from "./bridge/bridge.ts";
import { normalizePath } from "./bridge/commands.ts";
import { createConsoleTransport } from "./bridge/console.ts";
import { createLarkTransport } from "./bridge/lark.ts";
import { RexCli } from "./bridge/rex-cli.ts";
import { watchRexEvents } from "./bridge/rex-watcher.ts";
import { describeStatus } from "./bridge/status.ts";

const log = (msg: string) => console.error(`[${new Date().toLocaleTimeString("zh-CN", { hour12: false })}] ${msg}`);

const USAGE = `rex-lark — Rex 终端 agent 状态 ↔ 飞书 桥接器

  rex-lark init                       扫码创建本机飞书 bot，打印 LARK_APP_ID / LARK_APP_SECRET 的 export 行
  rex-lark start [--dry-run]          启动 bridge（--dry-run 只打印卡片，不连飞书）
  rex-lark status                     查看绑定、兜底群、线程表
  rex-lark route add <path> --chat <chat_id>
  rex-lark route ls | rm <path>       不经飞书直接管理绑定（dry-run 时 --chat 可填 dry-run）
  rex-lark send --block <id> [--session <id>] "<text>"
                                      与飞书入站相同的注入路径（含 agent 存活校验），本地调试用

配置：${configPath()}（非敏感）  密钥：环境变量 LARK_APP_ID / LARK_APP_SECRET  状态库：${dbPath()}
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
      `然后：飞书客户端建群并拉入 bot → rex-lark start → 群里 @机器人 bind <项目目录名>\n`,
  );
  if (!existsSync(configPath())) saveConfig({});
  console.log(`配置文件：${configPath()}`);
  return 0;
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
      log,
    });
  }
  const bridge = new Bridge({ db, config, cli, transport, log });
  bridge.bindInbound();
  await transport.start();
  log(`${dryRun ? "dry-run " : ""}bridge 已启动，rex=${cli.bin}`);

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
    await bridge.stop();
    await transport.stop();
    db.close();
    log("bridge 已停止");
  }
  return 0;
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

async function cmdRoute(args: string[]): Promise<number> {
  const db = openDb(dbPath());
  const [sub, target] = args;
  try {
    if (sub === "ls" || sub === "list") {
      const routes = Routes.list(db);
      console.log(routes.length ? routes.map((r) => `${r.path}\t${r.chat_id}`).join("\n") : "没有绑定");
      return 0;
    }
    if (!target) {
      console.log(USAGE);
      return 1;
    }
    const path = normalizePath(target);
    if (sub === "add") {
      const i = args.indexOf("--chat");
      const chatId = i !== -1 ? args[i + 1] : undefined;
      if (!chatId) {
        console.error("route add 需要 --chat <chat_id>（dry-run 可填 dry-run）");
        return 1;
      }
      if (!existsSync(path)) {
        console.error(`目录不存在：${target}`);
        return 1;
      }
      Routes.add(db, { path, chatId, label: basename(path) });
      console.log(`已绑定 ${path} → ${chatId}`);
      return 0;
    }
    if (sub === "rm" || sub === "remove") {
      console.log(Routes.remove(db, path) ? `已解绑 ${path}` : `没有绑定 ${path}`);
      return 0;
    }
    console.log(USAGE);
    return 1;
  } finally {
    db.close();
  }
}

async function cmdSend(args: string[]): Promise<number> {
  const flag = (name: string) => {
    const i = args.indexOf(name);
    return i !== -1 ? args[i + 1] : undefined;
  };
  const blockId = flag("--block");
  const sessionId = flag("--session");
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
    let session = sessionId;
    if (!session) {
      const { sessions } = await cli.listSessions();
      for (const s of sessions) {
        if ((await cli.listBlocks(s.session_id).catch(() => ({ blocks: [] }))).blocks.some((b) => b.block_id === blockId)) {
          session = s.session_id;
          break;
        }
      }
    }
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
    case "start":
      return cmdStart(rest.includes("--dry-run"));
    case "status":
      return cmdStatus();
    case "route":
      return cmdRoute(rest);
    case "send":
      return cmdSend(rest);
    default:
      console.log(USAGE);
      return cmd === "help" || cmd === "--help" || cmd === undefined ? 0 : 1;
  }
}

process.exitCode = await main(process.argv.slice(2));
