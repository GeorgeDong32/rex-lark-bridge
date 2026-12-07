#!/usr/bin/env bun
import { existsSync, chmodSync, mkdirSync, readFileSync, realpathSync, symlinkSync, unlinkSync, writeFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { configDir, dbPath, inboxDir, loadConfig, configPath, readCredentials, saveConfig, sockPath, type Config } from "./config.ts";
import { openDb, Bindings, BlockState, Monitor } from "./db.ts";
import type { Database } from "bun:sqlite";
import { resolveRexBin, shortId } from "./rex-bin.ts";
import { Bridge } from "./bridge/bridge.ts";
import { BIND_TTL_MS, cleanStreamLabel, requestBind, requestStreamBind } from "./bridge/bind.ts";
import { createRexTerminal } from "./bridge/rex-terminal.ts";
import { SocketInUseError, startLocalServer } from "./bridge/local-server.ts";
import { createBridgeClient } from "./bridge/bridge-client.ts";
import { createConsoleTransport } from "./bridge/console.ts";
import { createLarkDirectTransport } from "./bridge/lark-direct.ts";
import { createLarkTransport } from "./bridge/lark.ts";
import { createLarkRest } from "./bridge/lark-rest.ts";
import { Home, chatLabelFrom, withinMs } from "./bridge/channels.ts";
import { createLineSplitter } from "./bridge/rex-cli.ts";
import type { InboundFrame } from "./bridge/stream.ts";
import type { Binding, InjectBinding } from "./types.ts";
import type { Transport } from "./bridge/transport.ts";
import { DEFAULT_PROFILE, isKnownProfile, loadProfiles, parseEnvFile, profilesPath, removeProfile, saveProfile, storedProfiles } from "./profiles.ts";
import { RexCli } from "./bridge/rex-cli.ts";
import { watchRexEvents } from "./bridge/rex-watcher.ts";
import { formatLiveBinding, liveBindings, liveStateText, localStatus } from "./bridge/status.ts";

const log = (msg: string) => console.error(`[${new Date().toLocaleTimeString("zh-CN", { hour12: false })}] ${msg}`);

const USAGE = `rex-lark — Rex 终端 agent 状态 ↔ 飞书 桥接器

  rex-lark init                       扫码创建本机飞书 bot，打印 LARK_APP_ID / LARK_APP_SECRET 的 export 行
  rex-lark skill install [--dir <skills 目录>]
                                      把 agent skill 软链到 ~/.pi/agent/skills/rex-lark（其他 agent 用 --dir 指定它的 skills 目录）
  rex-lark bind [--block <id>] [--ttl <分钟>] [--profile <名字>] [--home]
                                      在目标终端里运行：打印一次性 bind id，然后去飞书（群或私聊，不用 @）对 profile 的机器人发 bind <id>
                                      --profile 缺省 rex；其他身份先 rex-lark profile add；--home 把兑换的会话设为该终端的主渠道
  rex-lark bind --mode stream --label <名字> [--ttl <分钟>] [--profile <名字>]
                                      不在终端里运行的 agent：兑换后本群的消息不进任何终端，由 rex-lark listen 的进程接收
  rex-lark listen --chat <chat_id> [--chat <chat_id>…] [--profile <名字>]
                                      stream 绑定的接收端：把消息一行一条 JSON 写到 stdout，直到绑定解除（退出码 0）；桥重启会自动重连
  rex-lark start [--dry-run]          启动 bridge（--dry-run 只打印卡片，不连飞书）
  rex-lark monitor [on|off]           本机全局：本地发起的轮次结束是否也发 ✅ Done（离开前 on、回来 off；不带参数显示状态）
  rex-lark status                     bridge 存活、按 profile 分档的绑定、每个终端的 agent 与状态、monitor
  rex-lark bindings ls | rm <chat_id> | add --block <id> --chat <chat_id> [--session <id>] [--profile <名字>] [--home]
                                      不经飞书直接管理绑定（dry-run 时 --chat 可填 dry-run）；stream 绑定：add --chat <chat_id> --mode stream --label <名字>
  rex-lark profile ls | add <名字> --env-file <.env 路径> [--id-key <变量名> --secret-key <变量名>] | rm <名字>
                                      第二个飞书身份：把它的 FEISHU_APP_ID / FEISHU_APP_SECRET 拷进 ~/.config/rex-lark/profiles.json（600）
  rex-lark send --block <id> [--session <id>] "<text>"
                                      与飞书入站相同的注入路径（含 agent 存活校验），本地调试用
  rex-lark reply "<text>" [--to <渠道>] [--file <路径>[,…]] | notify "<text>" [--to <渠道>] [--file …]
                                      agent 用：把回答/通知发回本终端绑定的飞书会话（经正在跑的 bridge）；本终端绑了多个渠道时
                                      不带 --to 发主渠道，--to 填 chat_id（rex-lark status 列出「渠道名（chat_id）」）或 home；
                                      --file 后面紧跟图片/文件消息（图片 ≤10 MiB，文件 ≤30 MiB，一次 ≤4 个）
                                      stream 绑定的进程：把 --block 换成 --chat <chat_id> [--profile <名字>]（身份按绑定，没有 --to）
  rex-lark launchd install | uninstall | restart | status
                                      装成 launchd 用户代理：登录即起、崩溃自动拉起，日志在 ~/.config/rex-lark/launchd.log
                                      install 把当前 shell 里的 LARK_APP_ID / LARK_APP_SECRET 写进 ~/.config/rex-lark/env.sh（600）

配置：${configPath()}（非敏感）  密钥：rex 走环境变量 LARK_APP_ID / LARK_APP_SECRET，其他 profile 在 ${profilesPath()}  状态库：${dbPath()}  socket：${sockPath()}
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
  const mode = flag(args, "--mode") ?? "inject";
  if (mode !== "inject" && mode !== "stream") {
    console.error("--mode 只能是 inject（终端）或 stream（进程）");
    return 1;
  }
  const ttlMin = Number(flag(args, "--ttl") ?? BIND_TTL_MS / 60000);
  const profile = flag(args, "--profile") ?? DEFAULT_PROFILE;
  if (!isKnownProfile(profile)) {
    console.error(`profile ${profile} 未配置：rex-lark profile add ${profile} --env-file <含 FEISHU_APP_ID / FEISHU_APP_SECRET 的 .env>`);
    return 1;
  }
  if (mode === "stream") {
    if (args.includes("--home")) {
      console.error("stream 绑定只有一个渠道，没有主渠道：去掉 --home");
      return 1;
    }
    const db = openDb(dbPath());
    try {
      let req: ReturnType<typeof requestStreamBind>;
      try {
        req = requestStreamBind(db, profile, flag(args, "--label") ?? "", ttlMin * 60_000);
      } catch (err) {
        console.error(err instanceof Error ? err.message : String(err));
        return 1;
      }
      const botName = await botNameFromBridge(profile);
      console.log(`bind id: ${req.code}   （profile ${profile}，stream 绑定「${req.label}」，${ttlMin} 分钟内有效，一次性）`);
      console.log(`\n在飞书里对 ${botName ?? (profile === DEFAULT_PROFILE ? "机器人" : `${profile} 机器人`)} 发（群或私聊，不用 @）：bind ${req.code}`);
      return 0;
    } finally {
      db.close();
    }
  }
  const blockId = flag(args, "--block") ?? process.env.REX_BLOCK;
  if (!blockId) {
    console.error("请在 Rex 终端里运行（会自动带 REX_BLOCK），或用 --block <id> 指定目标终端。");
    return 1;
  }
  const config = loadConfig();
  const db = openDb(dbPath());
  const cli = new RexCli(resolveRexBin(config.rexBin));
  try {
    const sessionId = flag(args, "--session") ?? (await resolveSession(cli, blockId));
    if (!sessionId) {
      console.error(`找不到窗格 ${blockId}`);
      return 1;
    }
    const home = args.includes("--home");
    const req = await requestBind(db, createRexTerminal(cli, { ...config, log }), blockId, sessionId, profile, ttlMin * 60_000, { home });
    const botName = await botNameFromBridge(profile);
    console.log(`bind id: ${req.code}   （profile ${req.profile}${home ? "，兑换后设为主渠道" : ""}，${ttlMin} 分钟内有效，一次性）`);
    console.log(`目标终端: ${shortId(blockId)} · ${req.path}`);
    console.log(`\n在飞书里对 ${botName ?? (profile === DEFAULT_PROFILE ? "机器人" : `${profile} 机器人`)} 发（群或私聊，不用 @）：bind ${req.code}`);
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
      const names = await channelNames(list);
      const streams = new Map(((await createBridgeClient(sockPath()).status())?.streams ?? []).map((x) => [`${x.profile}:${x.chatId}`, x]));
      const inject = list.filter((b): b is InjectBinding => b.mode === "inject");
      const live = await liveBindings(cli, inject);
      let i = 0;
      for (const b of list) {
        if (b.mode === "stream") {
          const st = streams.get(`${b.profile}:${b.chat_id}`);
          console.log(
            `${b.profile}\t${names[b.chat_id] ?? b.chat_id}\t${b.chat_id}\t${b.label ?? "stream"}\tstream · ${st?.listening ? "监听中" : "无监听者"}`,
          );
          continue;
        }
        console.log(
          `${b.profile}\t${names[b.chat_id] ?? b.chat_id}\t${b.chat_id}\t${b.label ?? b.path}\t${liveStateText(live[i++]!)}${Home.get(db, b.profile, b.block_id) === b.chat_id ? "\t主渠道" : ""}`,
        );
      }
      return 0;
    }
    if (!target) {
      console.log(USAGE);
      return 1;
    }
    if (sub === "rm" || sub === "remove") {
      const profiles = [
        ...new Set(
          Bindings.list(db)
            .filter((b) => b.chat_id === target)
            .map((b) => b.profile),
        ),
      ];
      if (await anotherBridgeIsRunning()) {
        const client = createBridgeClient(sockPath());
        for (const profile of profiles) await client.unbind(profile, target);
      } else {
        for (const profile of profiles) Bindings.remove(db, profile, target);
      }
      Home.clearChat(db, target);
      console.log(profiles.length ? `已解除 ${target}（${profiles.length} 个 profile）` : `没有绑定 ${target}`);
      return 0;
    }
    if (sub === "add") {
      const chatId = flag(args, "--chat");
      if (!chatId) {
        console.error("bindings add 需要 --chat <chat_id>（dry-run 可填 dry-run）");
        return 1;
      }
      const profile = flag(args, "--profile") ?? DEFAULT_PROFILE;
      if (flag(args, "--mode") === "stream") {
        let label: string;
        try {
          label = cleanStreamLabel(flag(args, "--label") ?? "");
        } catch (err) {
          console.error(err instanceof Error ? err.message : String(err));
          return 1;
        }
        if (Bindings.byChat(db, profile, chatId)?.mode === "stream" && (await anotherBridgeIsRunning()))
          await createBridgeClient(sockPath()).unbind(profile, chatId);
        const bound = Bindings.bind(db, { profile, chat_id: chatId, mode: "stream", label });
        if (!bound.ok) {
          console.error(bound.reason);
          return 1;
        }
        console.log(`已绑定 ${profile}/${chatId} → stream「${label}」：rex-lark listen --chat ${chatId}`);
        return 0;
      }
      const blockId = flag(args, "--block") ?? target;
      const config = loadConfig();
      const cli = new RexCli(resolveRexBin(config.rexBin));
      const sessionId = flag(args, "--session") ?? (await resolveSession(cli, blockId));
      if (!sessionId) {
        console.error(`找不到窗格 ${blockId}`);
        return 1;
      }
      const ws = await createRexTerminal(cli, { ...config, log })
        .workspace(blockId, sessionId)
        .catch((err: unknown) => {
          console.error(err instanceof Error ? err.message : String(err));
          return null;
        });
      if (!ws) return 1;
      const bound = Bindings.bind(db, { profile, chat_id: chatId, block_id: blockId, session_id: sessionId, path: ws.path, label: ws.label });
      if (!bound.ok) {
        console.error(bound.reason);
        return 1;
      }
      if (args.includes("--home")) Home.set(db, profile, blockId, chatId);
      console.log(`已绑定 ${profile}/${chatId} → ${ws.path}（终端 ${shortId(blockId)}）${args.includes("--home") ? "，主渠道" : ""}`);
      return 0;
    }
    console.log(USAGE);
    return 1;
  } finally {
    db.close();
  }
}

async function channelNames(bindings: Binding[], timeoutMs = 2000): Promise<Record<string, string>> {
  const profiles = loadProfiles();
  const rests = new Map<string, ReturnType<typeof createLarkRest>>();
  const restFor = (profile: string) => {
    const creds = profiles.get(profile);
    if (!creds) return undefined;
    return rests.get(profile) ?? (rests.set(profile, createLarkRest({ ...creds, domain: loadConfig().domain })), rests.get(profile));
  };
  const entries = await Promise.all(
    [...new Map(bindings.map((b) => [b.chat_id, b])).values()].map(async (b): Promise<[string, string] | null> => {
      const rest = restFor(b.profile);
      if (!rest) return null;
      const lookup = rest
        .get(`/open-apis/im/v1/chats/${b.chat_id}`)
        .then((r) => r.json() as Promise<{ code?: number; data?: { chat_mode?: string; name?: string } }>)
        .then((body) => chatLabelFrom(body, b.chat_id) ?? b.chat_id)
        .catch(() => b.chat_id);
      return [b.chat_id, await withinMs(lookup, timeoutMs, b.chat_id)];
    }),
  );
  return Object.fromEntries(entries.filter((e): e is [string, string] => e !== null));
}

async function cmdProfile(args: string[]): Promise<number> {
  const [sub, name] = args;
  if (sub === "ls" || sub === undefined) {
    console.log(`${DEFAULT_PROFILE}\t（环境变量 LARK_APP_ID / LARK_APP_SECRET）`);
    for (const n of storedProfiles()) console.log(`${n}\t${profilesPath()}`);
    return 0;
  }
  if (!name || !(sub === "add" || sub === "rm" || sub === "remove")) {
    console.log(USAGE);
    return 1;
  }
  if (sub !== "add") {
    console.log(removeProfile(name) ? `已删除 profile ${name}` : `没有 profile ${name}`);
    return 0;
  }
  const envFile = flag(args, "--env-file");
  if (!envFile) {
    console.error("profile add 需要 --env-file <含 FEISHU_APP_ID / FEISHU_APP_SECRET 的 .env 路径>（密钥不走命令行参数）");
    return 1;
  }
  const env = parseEnvFile(readFileSync(envFile, "utf8"));
  const appId = env[flag(args, "--id-key") ?? "FEISHU_APP_ID"] ?? env.LARK_APP_ID;
  const appSecret = env[flag(args, "--secret-key") ?? "FEISHU_APP_SECRET"] ?? env.LARK_APP_SECRET;
  if (!appId || !appSecret) {
    console.error(`${envFile} 里没有 FEISHU_APP_ID / FEISHU_APP_SECRET（或用 --id-key / --secret-key 指定变量名）`);
    return 1;
  }
  saveProfile(name, { appId, appSecret });
  console.log(`已保存 profile ${name}（appId ${appId}）到 ${profilesPath()}（600）；新身份在 bridge 下次启动时生效：rex-lark launchd restart`);
  return 0;
}

export interface ServeBridgeDeps {
  db: Database;
  config: Config;
  cli: RexCli;
  transports: Map<string, Transport>;
  log: (msg: string) => void;
  /** What `rex-lark status` reports: every connected identity, and the default one's bot name. */
  identity: { name: string; botName?: string }[];
  sockPath: string;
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
  const bridge = new Bridge({ db, config, cli, transports, log });
  await bridge.bindInbound();
  const startedAt = new Date().toISOString();
  const botName = deps.identity.find((c) => c.name === DEFAULT_PROFILE)?.botName;
  let server: Awaited<ReturnType<typeof startLocalServer>>;
  try {
    server = await startLocalServer({
      sockPath: deps.sockPath,
      status: () => ({ startedAt, bindings: Bindings.list(db).length, botName, profiles: deps.identity, streams: bridge.streamStatuses() }),
      send: (b) =>
        b.chatId !== undefined
          ? bridge.sendFromAgent({ profile: b.profile ?? DEFAULT_PROFILE, chatId: b.chatId }, b.text, b.kind, b.files ?? [])
          : bridge.sendFromAgent(b.blockId, b.text, b.kind, b.files ?? [], b.to),
      monitor: (on) => bridge.setMonitor(on),
      inbound: (profile, chats) => bridge.attachListener(profile, chats),
      unbind: (profile, chatId) => bridge.releaseChat(profile, chatId),
    });
  } catch (err) {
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

async function cmdStart(dryRun: boolean): Promise<number> {
  const config = loadConfig();
  const db = openDb(dbPath());
  const cli = new RexCli(resolveRexBin(config.rexBin));
  const profiles = loadProfiles();
  if (!dryRun && !profiles.has(DEFAULT_PROFILE)) {
    log("缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）；只看出站可用 --dry-run");
    return 1;
  }
  if (await anotherBridgeIsRunning()) {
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
    const transport = (config.larkTransport === "direct" ? createLarkDirectTransport : createLarkTransport)({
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
  const served = await serveBridge({ db, config, cli, transports, log, identity: connected, sockPath: sockPath() }, { watch: true, dryRun }).catch(
    (err: unknown) => {
      if (err instanceof SocketInUseError) {
        log(`已有 bridge 在运行或 socket 被占用（${err.message}）；两个实例会分摊飞书事件并重复注入，先停掉它`);
        return null;
      }
      throw err;
    },
  );
  if (!served) return 1;
  const stop = () => void served.stop();
  process.on("SIGINT", stop);
  process.on("SIGTERM", stop);
  await served.done;
  await served.stop();
  return 0;
}

/** `rex-lark reply` / `notify`: hand the text to the running bridge over its Unix socket. */
async function cmdAgentSend(kind: "reply" | "notify", args: string[]): Promise<number> {
  const chatId = flag(args, "--chat");
  const profile = flag(args, "--profile");
  const blockId = chatId ? undefined : (flag(args, "--block") ?? process.env.REX_BLOCK);
  if (chatId && flag(args, "--block")) {
    console.error("--block 和 --chat 只能给一个");
    return 1;
  }
  if (chatId && flag(args, "--to")) {
    console.error("stream 绑定只有一个渠道，没有 --to");
    return 1;
  }
  if (profile && !chatId) {
    console.error("--profile 跟 --chat 一起用");
    return 1;
  }
  const files = args.flatMap((a, i) =>
    args[i - 1] === "--file"
      ? a
          .split(",")
          .map((f) => f.trim())
          .filter(Boolean)
      : [],
  );
  const to = flag(args, "--to");
  const text = args
    .filter(
      (a, i) =>
        !a.startsWith("--") &&
        args[i - 1] !== "--block" &&
        args[i - 1] !== "--file" &&
        args[i - 1] !== "--to" &&
        args[i - 1] !== "--chat" &&
        args[i - 1] !== "--profile",
    )
    .join(" ")
    .trim();
  if ((!blockId && !chatId) || (!text && files.length === 0)) {
    console.log(USAGE);
    return 1;
  }
  try {
    const body = await createBridgeClient(sockPath()).send(
      chatId ? { chatId, profile: profile || DEFAULT_PROFILE, text, kind, files } : { blockId: blockId!, text, kind, files, to },
    );
    if (body.ok) {
      console.log(
        `已发到飞书${body.channel && body.channel !== body.chatId ? `「${body.channel}」（${body.chatId}）` : `群 ${body.chatId}`}${body.files?.sent.length ? `，文件 ${body.files.sent.join("、")}` : ""}`,
      );
      for (const f of body.files?.failed ?? []) console.error(`文件未发：${f}`);
      return 0;
    }
    console.error(`未发送：${body.reason}`); // the bridge answered and refused: not "bridge down" below
    return 1;
  } catch (err) {
    console.error(`bridge 未运行或不可达（先 rex-lark start）：${err instanceof Error ? err.message : String(err)}`);
    return 1;
  }
}

/**
 * `rex-lark listen`: frames to stdout, one JSON per line, notes to stderr. Exits 0 when the binding
 * ends, 2 when the binding is not a stream's, 3 when another listener holds it; when the bridge goes
 * away it reconnects with backoff, so the process survives a restart.
 */
async function cmdListen(args: string[]): Promise<number> {
  const chats = args.flatMap((a, i) => (args[i - 1] === "--chat" ? [a] : []));
  if (!chats.length) {
    console.error("listen 需要 --chat <chat_id>（可重复）");
    return 2;
  }
  const profile = flag(args, "--profile") ?? DEFAULT_PROFILE;
  const client = createBridgeClient(sockPath());
  const ac = new AbortController();
  const decoder = new TextDecoder();
  process.on("SIGINT", () => ac.abort());
  process.on("SIGTERM", () => ac.abort());
  let backoff = 1000;
  while (!ac.signal.aborted) {
    let res: Awaited<ReturnType<typeof client.inbound>>;
    try {
      res = await client.inbound(profile, chats, ac.signal);
    } catch (err) {
      if (ac.signal.aborted) return 0;
      console.error(`bridge 不可达（${err instanceof Error ? err.message : String(err)}），${backoff / 1000} s 后重试`);
      await Bun.sleep(backoff);
      backoff = Math.min(backoff * 2, 30_000);
      continue;
    }
    if (res.status !== 200 || !res.body) {
      console.error(
        res.status === 409 ? `已有监听者：${res.message}` : res.status === 404 ? `没有 stream 绑定：${res.message}` : `不是 stream 绑定：${res.message}`,
      );
      return res.status === 409 ? 3 : 2;
    }
    backoff = 1000;
    console.error(`listen：profile ${profile}，${chats.length} 个会话`);
    const reader = res.body.getReader();
    const lines = createLineSplitter(64 * 1024);
    let ended = false;
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        for (const line of lines.push(decoder.decode(value, { stream: true }))) {
          let frame: InboundFrame;
          try {
            frame = JSON.parse(line) as InboundFrame;
          } catch {
            continue;
          }
          if (frame.type === "end") {
            if (frame.reason !== "unbind") {
              console.error(`listen：${frame.chatId} 的流结束（${frame.reason}），重连`);
              break; // out of the line loop: the connection is closing, the outer loop reconnects
            }
            console.error(`listen：${frame.chatId} 的绑定已解除`);
            ended = true;
            ac.abort();
            break;
          }
          console.log(JSON.stringify(frame));
        }
        if (ended) break;
      }
    } catch (err) {
      if (ac.signal.aborted && !ended) return 0;
      if (ended) break;
      console.error(`listen：连接断开（${err instanceof Error ? err.message : String(err)}），重连`);
    }
    if (ended) return 0;
  }
  return 0;
}

/** Fail here, before a second Feishu connection is opened; `startLocalServer` is the authority on the socket itself. */
async function anotherBridgeIsRunning(): Promise<boolean> {
  return (await createBridgeClient(sockPath()).status()) !== null;
}

/** Bot name as the running bridge reports it; undefined when no bridge is up. */
async function botNameFromBridge(profile = DEFAULT_PROFILE): Promise<string | undefined> {
  const s = await createBridgeClient(sockPath()).status();
  return s?.profiles?.find((p) => p.name === profile)?.botName ?? (profile === DEFAULT_PROFILE ? s?.botName : undefined);
}

/** Ask whoever owns the Unix socket; a refused connection means no bridge is running. */
type LiveStatus = Awaited<ReturnType<ReturnType<typeof createBridgeClient>["status"]>>;
async function bridgeStatus(s?: LiveStatus): Promise<string> {
  s ??= await createBridgeClient(sockPath()).status();
  if (!s) return "bridge：未运行（rex-lark start 或 rex-lark launchd install）";
  const bots = s.profiles?.length ? s.profiles.map((p) => p.botName ?? p.name).join("、") : s.botName;
  return `bridge：运行中（pid ${s.pid}，启动于 ${new Date(s.startedAt).toLocaleTimeString("zh-CN", { hour12: false })}${bots ? `，bot ${bots}` : ""}）`;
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
    console.error(
      "当前 shell 里没有 LARK_APP_ID / LARK_APP_SECRET，无法写 env.sh。\n它们在 ~/.zshrc 里（只对交互式 zsh 生效）：在终端 tab 里先 `source ~/.zshrc` 或新开一个 tab，再运行。",
    );
    return 1;
  }
  const bin = Bun.which("rex-lark");
  if (!bin) {
    console.error("找不到 rex-lark 可执行文件（先 bun link）");
    return 1;
  }
  // Two bridges would split the Feishu event stream between them and double-inject.
  if ((await anotherBridgeIsRunning()) && !process.argv.includes("--force")) {
    console.error("已有 bridge 在运行（比如 Rex 窗格里的 rex-lark start）。先停掉它再 install，或加 --force。");
    return 1;
  }
  mkdirSync(configDir(), { recursive: true });
  writeFileSync(
    envShPath(),
    `# sourced by ~/.config/rex-lark/launchd.sh (launchd) and optionally by ~/.zshrc\nexport LARK_APP_ID=${creds.appId}\nexport LARK_APP_SECRET=${creds.appSecret}\n`,
    { mode: 0o600 },
  );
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
  // launchd finishes a bootout asynchronously; bootstrapping before the old service is gone fails with
  // "Input/output error" and leaves nothing running, so wait for it to go and retry the bootstrap.
  for (let i = 0; i < 50 && sh(["launchctl", "print", `${domain}/${LAUNCHD_LABEL}`]).code === 0; i++) await Bun.sleep(100);
  let r = sh(["launchctl", "bootstrap", domain, launchdPlist()]);
  for (let i = 0; r.code !== 0 && i < 3; i++) {
    await Bun.sleep(1000);
    r = sh(["launchctl", "bootstrap", domain, launchdPlist()]);
  }
  if (r.code !== 0) {
    console.error(`launchctl bootstrap 失败：${r.out}`);
    return 1;
  }
  for (let i = 0; i < 100 && !(await anotherBridgeIsRunning()); i++) await Bun.sleep(100);
  if (!(await anotherBridgeIsRunning())) {
    console.error(`launchd 代理已装上但 bridge 没有应答；看日志 ${logPath()}`);
    return 1;
  }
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
      console.log(
        `monitor ${Monitor.get(db) ? "on" : "off"}：本机所有终端本地发起的轮次结束${Monitor.get(db) ? "会" : "不会"}发 ✅ Done（飞书发起的轮次总会发）`,
      );
      return 0;
    }
    if (arg !== "on" && arg !== "off") {
      console.log(USAGE);
      return 1;
    }
    const on = arg === "on";
    // Through the running bridge when possible: it owns the broadcast and the Done suppression.
    const r = await createBridgeClient(sockPath()).monitor(on);
    if (r.reached) {
      const b = r.broadcast;
      console.log(
        `monitor ${arg}（本机全局）${b ? `：已通知 ${b.delivered.length} 个终端${b.skipped.length ? `，跳过 ${b.skipped.length} 个：${b.skipped.join("；")}` : ""}` : "：只有从飞书发起的轮次结束才发 ✅ Done"}`,
      );
      return 0;
    }
    Monitor.set(db, on);
    console.log(`monitor ${arg}（本机全局）：bridge 未运行，只切了开关、没有通知终端`);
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
  const live = await createBridgeClient(sockPath()).status();
  console.log(await bridgeStatus(live));
  const bindings = Bindings.list(db);
  console.log(
    localStatus(db, {
      rexBin: rexBin ?? `不可用：${rexBinError}`,
      credentials: readCredentials() ? "ok" : "missing",
      profiles: [...new Set([DEFAULT_PROFILE, ...loadProfiles().keys(), ...storedProfiles()])].sort(),
      chatNames: await channelNames(bindings),
      homes: Home.chatIds(db),
      streams: live?.streams,
    }),
  );
  const tabs = [...new Map(bindings.filter((b): b is InjectBinding => b.mode === "inject").map((b) => [b.block_id, b])).values()];
  if (tabs.length && rexBin) {
    console.log("终端现状：");
    for (const l of await liveBindings(new RexCli(rexBin), tabs)) console.log(formatLiveBinding(l));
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
  try {
    const session = flag(args, "--session") ?? (await resolveSession(cli, blockId));
    if (!session) {
      console.error(`找不到窗格 ${blockId}`);
      return 1;
    }
    const result = await createRexTerminal(cli, { ...config, log }).inject(blockId, session, text);
    if (!result.ok && result.gone) BlockState.delete(db, blockId);
    console.log(result.ok ? `已注入 ${blockId}` : `未注入：${result.reason}`);
    return result.ok ? 0 : 1;
  } finally {
    db.close();
  }
}

export async function main(argv: string[]): Promise<number> {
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
    case "profile":
    case "profiles":
      return cmdProfile(rest);
    case "send":
      return cmdSend(rest);
    case "reply":
      return cmdAgentSend("reply", rest);
    case "notify":
      return cmdAgentSend("notify", rest);
    case "listen":
      return cmdListen(rest);
    case "launchd":
      return cmdLaunchd(rest[0] ?? "");
    case "monitor":
      return cmdMonitor(rest[0]);
    default:
      console.log(USAGE);
      return cmd === "help" || cmd === "--help" || cmd === undefined ? 0 : 1;
  }
}

if (import.meta.main) process.exitCode = await main(process.argv.slice(2));
