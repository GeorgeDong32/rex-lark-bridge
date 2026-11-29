#!/usr/bin/env bun
import { existsSync, chmodSync, mkdirSync, realpathSync, symlinkSync, unlinkSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { basename, dirname, join } from "node:path";
import { configDir, dbPath, inboxDir, loadConfig, configPath, readCredentials, saveConfig, sockPath } from "./config.ts";
import { openDb, Bindings, Monitor } from "./db.ts";
import { resolveRexBin, shortId } from "./rex-bin.ts";
import { Bridge, BIND_TTL_MS } from "./bridge/bridge.ts";
import { SocketInUseError, startLocalServer } from "./bridge/local-server.ts";
import { workspaceRoot } from "./bridge/commands.ts";
import { createConsoleTransport } from "./bridge/console.ts";
import { createLarkTransport } from "./bridge/lark.ts";
import { RexCli } from "./bridge/rex-cli.ts";
import { watchRexEvents } from "./bridge/rex-watcher.ts";
import { describeLiveBindings, describeStatus } from "./bridge/status.ts";

const log = (msg: string) => console.error(`[${new Date().toLocaleTimeString("zh-CN", { hour12: false })}] ${msg}`);

const USAGE = `rex-lark — Rex 终端 agent 状态 ↔ 飞书 桥接器

  rex-lark init                       扫码创建本机飞书 bot，打印 LARK_APP_ID / LARK_APP_SECRET 的 export 行
  rex-lark skill install [--dir <skills 目录>]
                                      把 agent skill 软链到 ~/.pi/agent/skills/rex-lark（其他 agent 用 --dir 指定它的 skills 目录）
  rex-lark bind [--block <id>] [--ttl <分钟>]
                                      在目标终端里运行：打印一次性 bind id，然后去飞书（群或私聊，不用 @）发 bind <id>
  rex-lark start [--dry-run]          启动 bridge（--dry-run 只打印卡片，不连飞书）
  rex-lark monitor [on|off]           本机全局：本地发起的轮次结束是否也发 ✅ Done（离开前 on、回来 off；不带参数显示状态）
  rex-lark status                     bridge 存活、绑定、每个终端的 agent 与状态、monitor
  rex-lark bindings ls | rm <chat_id> | add --block <id> --chat <chat_id> [--session <id>]
                                      不经飞书直接管理绑定（dry-run 时 --chat 可填 dry-run）
  rex-lark send --block <id> [--session <id>] "<text>"
                                      与飞书入站相同的注入路径（含 agent 存活校验），本地调试用
  rex-lark reply "<text>" [--file <路径>[,…]] | notify "<text>" [--file …]
                                      agent 用：把回答/通知发回本终端绑定的飞书群（经正在跑的 bridge）；
                                      --file 后面紧跟图片/文件消息（图片 ≤10 MiB，文件 ≤30 MiB，一次 ≤4 个）
  rex-lark launchd install | uninstall
                                      装成 launchd 用户代理：登录即起、崩溃自动拉起，日志在 ~/Library/Logs/rex-lark-bridge.log
                                      install 把当前 shell 里的 LARK_APP_ID / LARK_APP_SECRET 写进 ~/.config/rex-lark/env.sh（600）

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
    const botName = await botNameFromBridge();
    console.log(`bind id: ${req.code}   （${ttlMin} 分钟内有效，一次性）`);
    console.log(`目标终端: ${shortId(blockId)} · ${req.path}`);
    console.log(`\n在飞书里对 ${botName ?? "机器人"} 发（群或私聊，不用 @）：bind ${req.code}`);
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
      if (!list.length) {
        console.log("没有绑定");
        return 0;
      }
      const config = loadConfig();
      const cli = new RexCli(resolveRexBin(config.rexBin));
      for (const b of list) {
        const live = (await describeLiveBindings(cli, [b])).trim();
        console.log(`${b.chat_id}\t${b.label ?? b.path}\t${live.replace(/^.*终端 \w+：/, "")}`);
      }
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
      inboxMaxBytes: config.inboxMaxBytes,
      log,
    });
  }
  if ((await bridgeStatus()).includes("运行中")) {
    log("已有 bridge 在运行（socket 有响应）；两个实例会分摊飞书事件并重复注入，先停掉它");
    return 1;
  }
  const bridge = new Bridge({ db, config, cli, transport, log });
  bridge.bindInbound();
  await transport.start();
  const startedAt = new Date().toISOString();
  const botName = await transport.botName?.().catch(() => undefined);
  if (botName) log(`bot：${botName}`);
  let server: Awaited<ReturnType<typeof startLocalServer>>;
  try {
    // The server re-checks the socket itself: the pre-check above can race, and must not be skippable by a flag.
    server = await startLocalServer({
      sockPath: sockPath(),
      status: () => ({ startedAt, bindings: Bindings.list(db).length, botName }),
      send: (b) => bridge.sendFromAgent(b.blockId, b.text, b.kind, b.files ?? []),
      monitor: async (on) => {
        Monitor.set(db, on);
        return on && config.monitorBroadcast ? bridge.broadcastMonitor() : null;
      },
    });
  } catch (err) {
    await transport.stop();
    db.close();
    if (err instanceof SocketInUseError) {
      log(`已有 bridge 在运行或 socket 被占用（${err.message}）；两个实例会分摊飞书事件并重复注入，先停掉它`);
      return 1;
    }
    throw err;
  }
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
  const files = args.flatMap((a, i) => (args[i - 1] === "--file" ? a.split(",").map((f) => f.trim()).filter(Boolean) : []));
  const text = args.filter((a, i) => !a.startsWith("--") && args[i - 1] !== "--block" && args[i - 1] !== "--file").join(" ").trim();
  if (!blockId || (!text && files.length === 0)) {
    console.log(USAGE);
    return 1;
  }
  try {
    const res = await fetch("http://rex-lark/v1/send", {
      unix: sockPath(),
      method: "POST",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ blockId, text, kind, files }),
    });
    const body = (await res.json()) as { ok: boolean; chatId?: string; reason?: string; files?: { sent: string[]; failed: string[] } };
    if (body.ok) {
      console.log(`已发到飞书群 ${body.chatId}${body.files?.sent.length ? `，文件 ${body.files.sent.join("、")}` : ""}`);
      for (const f of body.files?.failed ?? []) console.error(`文件未发：${f}`);
      return 0;
    }
    console.error(`未发送：${body.reason}`);
    return 1;
  } catch (err) {
    console.error(`bridge 未运行或不可达（先 rex-lark start）：${err instanceof Error ? err.message : String(err)}`);
    return 1;
  }
}

/** Bot name as the running bridge reports it; undefined when no bridge is up. */
async function botNameFromBridge(): Promise<string | undefined> {
  try {
    const res = await fetch("http://rex-lark/v1/status", { unix: sockPath(), signal: AbortSignal.timeout(1500) });
    return ((await res.json()) as { botName?: string }).botName;
  } catch {
    return undefined;
  }
}

/** Ask whoever owns the Unix socket; a refused connection means no bridge is running. */
async function bridgeStatus(): Promise<string> {
  try {
    const res = await fetch("http://rex-lark/v1/status", { unix: sockPath(), signal: AbortSignal.timeout(1500) });
    const b = (await res.json()) as { pid: number; startedAt: string; bindings: number; botName?: string };
    return `bridge：运行中（pid ${b.pid}，启动于 ${new Date(b.startedAt).toLocaleTimeString("zh-CN", { hour12: false })}${b.botName ? `，bot ${b.botName}` : ""}）`;
  } catch {
    return "bridge：未运行（rex-lark start 或 rex-lark launchd install）";
  }
}

const LAUNCHD_LABEL = "rex-lark-bridge";
const launchdPlist = () => join(homedir(), "Library", "LaunchAgents", `${LAUNCHD_LABEL}.plist`);
const envShPath = () => join(configDir(), "env.sh");
const wrapperPath = () => join(configDir(), "launchd.sh");
const logPath = () => join(configDir(), "launchd.log"); // inside the 700 config dir: launchd creates the file before our umask applies

async function cmdLaunchd(sub: string): Promise<number> {
  const uid = process.getuid?.();
  if (uid === undefined) {
    console.error("launchd 只在 macOS 上可用");
    return 1;
  }
  const domain = `gui/${uid}`;
  const sh = (cmd: string[]) => {
    const r = Bun.spawnSync(cmd, { stdout: "pipe", stderr: "pipe" });
    return { code: r.exitCode, out: (r.stdout.toString() + r.stderr.toString()).trim() };
  };
  if (sub === "uninstall") {
    const r = sh(["launchctl", "bootout", `${domain}/${LAUNCHD_LABEL}`]);
    if (existsSync(launchdPlist())) unlinkSync(launchdPlist());
    console.log(r.code === 0 ? "已停止并移除 launchd 代理（env.sh 保留，密钥未动）" : `launchctl: ${r.out || "未加载"}；plist 已移除（如存在）`);
    return 0;
  }
  if (sub === "status" || sub === "restart") {
    if (sub === "restart") {
      const r = sh(["launchctl", "kickstart", "-k", `${domain}/${LAUNCHD_LABEL}`]);
      if (r.code !== 0) {
        console.error(`重启失败：${r.out}`);
        return 1;
      }
      console.log("已重启 launchd 代理");
    }
    console.log(await bridgeStatus());
    console.log(existsSync(launchdPlist()) ? `launchd：已安装（${launchdPlist()}）\n日志：${logPath()}` : "launchd：未安装");
    return 0;
  }
  if (sub !== "install") {
    console.log(USAGE);
    return 1;
  }
  const creds = readCredentials();
  if (!creds) {
    console.error("当前 shell 里没有 LARK_APP_ID / LARK_APP_SECRET，无法写 env.sh。\n它们在 ~/.zshrc 里（只对交互式 zsh 生效）：在终端 tab 里先 `source ~/.zshrc` 或新开一个 tab，再运行。");
    return 1;
  }
  const bin = Bun.which("rex-lark");
  if (!bin) {
    console.error("找不到 rex-lark 可执行文件（先 bun link）");
    return 1;
  }
  // Two bridges would split the Feishu event stream between them and double-inject.
  if ((await bridgeStatus()).includes("运行中") && !process.argv.includes("--force")) {
    console.error("已有 bridge 在运行（比如 Rex 窗格里的 rex-lark start）。先停掉它再 install，或加 --force。");
    return 1;
  }
  mkdirSync(configDir(), { recursive: true });
  writeFileSync(envShPath(), `# sourced by ~/.config/rex-lark/launchd.sh (launchd) and optionally by ~/.zshrc\nexport LARK_APP_ID=${creds.appId}\nexport LARK_APP_SECRET=${creds.appSecret}\n`, { mode: 0o600 });
  chmodSync(envShPath(), 0o600);
  // Bun reads tsconfig.json (jsxImportSource) from the cwd, so run from the package directory.
  const packageDir = dirname(dirname(realpathSync(bin)));
  writeFileSync(
    wrapperPath(),
    `#!/bin/zsh
# launchd entry for rex-lark: credentials live in env.sh (600), never in the plist.
set -a; source "${envShPath()}"; set +a
export PATH="${join(homedir(), ".bun", "bin")}:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
cd "${packageDir}"
exec "${bin}" start >> "${logPath()}" 2>&1
`,
    { mode: 0o700 },
  );
  mkdirSync(join(homedir(), "Library", "LaunchAgents"), { recursive: true });
  writeFileSync(
    launchdPlist(),
    `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>${LAUNCHD_LABEL}</string>
  <key>ProgramArguments</key>
  <array><string>/bin/zsh</string><string>${wrapperPath()}</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>WorkingDirectory</key><string>${homedir()}</string>
  <key>StandardOutPath</key><string>${logPath()}</string>
  <key>StandardErrorPath</key><string>${logPath()}</string>
</dict>
</plist>
`,
  );
  sh(["launchctl", "bootout", `${domain}/${LAUNCHD_LABEL}`]);
  const r = sh(["launchctl", "bootstrap", domain, launchdPlist()]);
  if (r.code !== 0) {
    console.error(`launchctl bootstrap 失败：${r.out}`);
    return 1;
  }
  await Bun.sleep(2500);
  console.log(`已安装并启动 launchd 代理 ${LAUNCHD_LABEL}
  plist：${launchdPlist()}
  密钥：${envShPath()}（600）
  日志：${logPath()}
${await bridgeStatus()}
之后：rex-lark launchd restart 重启（更新代码后）；rex-lark launchd uninstall 卸载。
~/.zshrc 里的两行 export 可以换成 source ${envShPath()}`);
  return 0;
}

async function cmdMonitor(arg: string | undefined): Promise<number> {
  const db = openDb(dbPath());
  try {
    if (arg === undefined) {
      console.log(`monitor ${Monitor.get(db) ? "on" : "off"}：本机所有终端本地发起的轮次结束${Monitor.get(db) ? "会" : "不会"}发 ✅ Done（飞书发起的轮次总会发）`);
      return 0;
    }
    if (arg !== "on" && arg !== "off") {
      console.log(USAGE);
      return 1;
    }
    const on = arg === "on";
    // Through the running bridge when possible: it owns the broadcast and the Done suppression.
    let viaBridge = false;
    try {
      const res = await fetch("http://rex-lark/v1/monitor", { unix: sockPath(), method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ on }), signal: AbortSignal.timeout(120_000) });
      if (res.ok) {
        const r = (await res.json()) as { delivered?: string[]; skipped?: string[] };
        console.log(`monitor ${arg}（本机全局）${r.delivered ? `：已通知 ${r.delivered.length} 个终端${r.skipped?.length ? `，跳过 ${r.skipped.length} 个：${r.skipped.join("；")}` : ""}` : "：只有从飞书发起的轮次结束才发 ✅ Done"}`);
        viaBridge = true;
      }
    } catch {
      // no bridge: fall through to the local switch
    }
    Monitor.set(db, on);
    if (!viaBridge) console.log(`monitor ${arg}（本机全局）：bridge 未运行，只切了开关、没有通知终端`);
    return 0;
  } finally {
    db.close();
  }
}

/** `rex-lark skill install`: symlink the bundled agent skill into an agent's skills directory. */
async function cmdSkillInstall(args: string[]): Promise<number> {
  const dir = flag(args, "--dir") ?? join(homedir(), ".pi", "agent", "skills");
  const source = join(import.meta.dir, "..", "skill");
  const target = join(dir, "rex-lark");
  if (!existsSync(join(source, "SKILL.md"))) {
    console.error(`找不到 skill：${source}`);
    return 1;
  }
  mkdirSync(dir, { recursive: true });
  if (existsSync(target)) {
    if (realpathSync(target) === realpathSync(source)) {
      console.log(`已经装好：${target} → ${source}`);
      return 0;
    }
    console.error(`${target} 已存在且不是本包的 skill，先处理它`);
    return 1;
  }
  symlinkSync(source, target);
  console.log(`已安装：${target} → ${source}`);
  return 0;
}

async function cmdStatus(): Promise<number> {
  const config = loadConfig();
  const db = openDb(dbPath());
  let rexBin: string | null = null;
  let rexBinError: string | null = null;
  try {
    rexBin = resolveRexBin(config.rexBin);
  } catch (err) {
    rexBinError = err instanceof Error ? err.message : String(err);
  }
  console.log(await bridgeStatus());
  const bindings = Bindings.list(db);
  console.log(
    describeStatus(db, {
      rexBin: rexBin ?? `不可用：${rexBinError}`,
      credentials: readCredentials() ? "ok" : "missing",
    }),
  );
  if (bindings.length && rexBin) {
    console.log("终端现状：");
    console.log(await describeLiveBindings(new RexCli(rexBin), bindings));
  }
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
  if (typeof Bun === "undefined") {
    console.error("rex-lark 需要 Bun 运行时（https://bun.sh）；用 bun 运行或 bun add -g 安装。");
    return 1;
  }
  // Everything this process creates (state db, socket, inbox files) is owner-only.
  process.umask(0o077);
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
    case "skill":
      return rest[0] === "install" ? cmdSkillInstall(rest) : (console.log(USAGE), 1);
    case "bindings":
      return cmdBindings(rest);
    case "send":
      return cmdSend(rest);
    case "reply":
      return cmdAgentSend("reply", rest);
    case "notify":
      return cmdAgentSend("notify", rest);
    case "launchd":
      return cmdLaunchd(rest[0] ?? "");
    case "monitor":
      return cmdMonitor(rest[0]);
    default:
      console.log(USAGE);
      return cmd === "help" || cmd === "--help" || cmd === undefined ? 0 : 1;
  }
}

process.exitCode = await main(process.argv.slice(2));
