# rex-lark-bridge 技术方案设计文档

> **定位**：基于 **Bun**、**Vercel Chat SDK（飞书官方适配器）** 与 **Superlogical Rex** 构建的轻量、快速、单机独立运行的 Agent ↔ 飞书全双工桥接器。

---

## 1. 背景与核心目标

在实验室 MacBook Air 与家里 Mac mini 上，通过 [Superlogical Rex](https://www.superlogical.com/rex/docs/reference/cli) 托管了大量 Agent 终端，并已通过协作机制将需要与人直接沟通的 Agent 收敛到约 5 个核心角色。当人离开工位或屏幕被 Windows 游戏机占用时，需要通过手机端飞书/Lark 实时接收关键进展与阻塞确认，并直接回复指令驱动 Agent 继续执行。

### 核心目标
1. **单机独立、零跨机运维**：MacBook Air 与 Mac mini 各自运行独立的本地桥接进程与独立飞书 Bot，互不依赖，无需维护内网穿透或跨机单点中心。
2. **极轻极快（Bun 单进程）**：冷启动 < 100ms、常驻内存低，使用 Bun 原生 `bun:sqlite`、`Bun.serve` 与 `Bun.spawn`，零外部数据库或消息队列依赖。
3. **清晰隔离、绝不串台**：支持「工作区 CWD 绑定专属飞书群」优先，未绑定工作区自动回落到本机默认飞书话题群（1 `block_id` = 1 Topic），并发收发零混淆。
4. **全双工且零侵入 Agent 内核**：
   - **出站（Agent → 手机）**：优先接收 Agent 原生 Hook 的结构化消息；在 Agent 处于 `blocked` 挂起状态时，由外部通过 `rex events` + 增量 `rex capture` 自动捞取问题并清洗截断。
   - **入站（手机 → Agent）**：手机点击飞书卡片按钮或回复文字，直接通过 `rex send` / `rex send-key` 回注到对应 Rex 终端窗格。
5. **移动端友好（打游戏场景）**：交互卡片提供单手快捷审批按钮（允许 / 拒绝 / Ctrl+C / 刷新屏幕），并支持免打扰分级过滤。

---

## 2. 架构边界（In Scope vs Out of Scope）

| 维度 | In Scope（本项目负责） | Out of Scope（明确不做） |
| :--- | :--- | :--- |
| **部署模型** | 单机独立桥接进程（一机一桥、一机一飞书 Bot） | 跨机中心化网关、多机集群负载均衡、云端中继服务 |
| **IM 平台** | 飞书 / Lark 主力支持（通过 Vercel Chat SDK 保留未来扩展 [Slack Socket Mode](https://www.npmjs.com/package/@chat-adapter/slack?activeTab=code) 的抽象边界） | 同时维护多 IM 平台的特有 UI 差异、多租户 SaaS 分发 |
| **终端控制** | 通过 [Rex CLI](https://www.superlogical.com/rex/docs/reference/cli) 读取事件、截屏、注入文本与按键 | 替代 Rex 管理 PTY、自行实现终端复用器或修改 Claude Code / Codex / Pi 源码 |
| **路由隔离** | `CWD（Git 根）↔ chat_id` 映射、默认话题群 `block_id ↔ root_id` 映射 | 复杂的多 Agent 任务编排（仍由现有 Rex 协作机制负责） |
| **内容提取** | Hook 结构化接入、`rex capture` 增量 Diff 与 TUI 噪音清洗、长度截断与按需展开 | 强制依赖 LLM 做全量日志总结（小模型摘要仅作为可选插件位，MVP 默认关闭） |
| **离线队列** | 本机进程重启后的路由与线程状态持久化（`bun:sqlite`） | 机器合盖休眠期间的云端离线消息托管 |

---

## 3. 整体架构与 Bun 轻量技术栈

### 3.1 技术选型
- **运行时**：Bun（TypeScript 原生执行，内置 `bun:sqlite`、`Bun.serve`、`Bun.spawn`，单仓库零构建开销）。
- **IM 适配层**：[Vercel Chat SDK](https://chat-sdk.dev/) (`chat`) + 飞书官方适配器 [`@larksuite/vercel-chat-adapter`](https://www.npmjs.com/package/@larksuite/vercel-chat-adapter)（详见 [Chat SDK Lark 文档](https://chat-sdk.dev/adapters/vendor-official/lark) 与 [飞书开放平台集成指南](https://open.larksuite.com/document/mcp_open_tools/integrating-agents-with-feishu/vercel-chat-sdk-lark-message-publish)）。
  - **关键优势**：内置飞书 WebSocket 长连接（无需公网 IP/Webhook）、`registerLarkApp` 扫码一键建应用、CardKit 流式输出与交互卡片回调。
  - **关键约束应对**：飞书单应用长连接采用集群随机负载均衡模式（不支持广播，详见 [飞书长连接文档](https://feishu.apifox.cn/doc-7518429)），因此 **MacBook Air 与 Mac mini 必须各自使用独立的 `LARK_APP_ID`**，彻底规避事件乱飘；同时因适配器暂未实现 `postChannelMessage()`（[Chat SDK Lark 文档](https://chat-sdk.dev/adapters/vendor-official/lark)），向指定群主动发起新消息时通过底层原生客户端或已有 `chat_id` 发送首条消息，再以 `lark:{chatId}:{rootId}` 接管后续线程。
- **终端集成层**：[Superlogical Rex CLI](https://www.superlogical.com/rex/docs/reference/cli)（`rex events --all --json`、`rex capture`、`rex send`、`rex send-key`、`rex block inspect`）。
- **状态存储**：`bun:sqlite`（单文件 `~/.config/rex-lark/state.db`），同时承载路由配置缓存、Chat SDK 线程订阅状态、增量截屏快照与防重记录。

### 3.2 单机进程模型
每台 Mac 运行单一常驻进程 `rex-lark-bridge`，内部由 4 个解耦模块构成：

1. **Lark Transport（Chat SDK）**：维持唯一一条飞书出站 WebSocket 长连接，收发消息与卡片按钮回调。
2. **Rex Event Watcher**：通过 `Bun.spawn(["rex", "events", "--all", "--json"])` 持续消费 NDJSON 事件流，异常退出时指数退避自动重连。
3. **Local Ingress Server**：`Bun.serve` 监听本机 Unix Socket（`~/.config/rex-lark/bridge.sock`）或 `127.0.0.1:<port>`，接收 Agent Hook（`POST /v1/hook`）与本地 CLI 指令（`POST /v1/notify`、`POST /v1/bind`）。
4. **Router & Delivery Engine**：维护 `CWD / block_id ↔ chat_id / root_id` 双向映射，执行去重、TUI 清洗、长度截断与 `rex send` 串行回注。

---

## 4. 两级飞书隔离与路由设计

### 4.1 路由优先级（双层回落）
当某个 Rex 窗格（`block_id`）需要向飞书推送消息时，按以下顺序解析目标会话：

1. **优先级 1：CWD 专属飞书群**
   - 通过 Rex 事件 `terminal.pwd_changed` 或 `rex block inspect -b <block_id> --json` 获取窗格当前目录 `cwd`，向上查找 `.git` 目录归一化为 `workspace_root`（无 git 则取 `cwd` 本身）。
   - 查询本地 `workspace_routes` 表（也支持项目根目录下的 `.rex-lark.json` 覆写）。
   - 命中则直接发送到对应的 `chat_id`（`oc_*`）。若同一工作区下并发存在多个 Agent 窗格，首次推送时记录 `root_id`，后续对该窗格的回复通过飞书线程 `lark:{chatId}:{rootId}` 精确区分。
2. **优先级 2：本机默认飞书话题群（Topic Group）**
   - 若该 `workspace_root` 尚未绑定专属群，自动回落到本机配置中预设的 `default_topic_chat_id`（需在飞书客户端手动建 1 个话题群并拉入本机 Bot，因飞书 [`POST /open-apis/im/v1/chats`](https://open.feishu.cn/document/uAjLw4CM/ukTMukTMukTM/reference/im-v1/chat/create) 仅支持创建普通群）。
   - 每个 `block_id` 首次推送时发一条主帖（标题含 `[session_label / block_label / 目录名]`），记录 `block_id ↔ root_id`。后续所有通知与手机回复都在该 Topic 内闭环。
3. **全局控制面：Bot 私聊（DM）**
   - 走 Chat SDK 的 `onDirectMessage`（[Chat SDK DM 文档](https://chat-sdk.dev/docs/direct-messages)），专门处理本机控制命令：
     - `/status`：列出当前活跃的被监控 Rex `session / block` 及 OSC 7501 状态。
     - `/dnd 2h` / `/dnd off`：开启/关闭游戏免打扰（免打扰期间仅放行 `blocked` 阻塞审批与报错，静默普通 `done` 通知）。
     - `/bind <block_id>`：查看或调整绑定关系。

### 4.2 核心数据表结构（`bun:sqlite`）

```sql
-- 1. 工作区 CWD 与专属飞书群绑定表
CREATE TABLE workspace_routes (
  workspace_root TEXT PRIMARY KEY,
  chat_id        TEXT NOT NULL,
  chat_name      TEXT,
  watch_mode     TEXT NOT NULL DEFAULT 'auto', -- 'auto' | 'hook_only' | 'muted'
  created_at     INTEGER NOT NULL
);

-- 2. 窗格与飞书线程映射表（支撑双向路由与增量截屏）
CREATE TABLE block_threads (
  block_id        TEXT PRIMARY KEY,
  session_id      TEXT NOT NULL,
  workspace_root  TEXT,
  chat_id         TEXT NOT NULL,
  root_message_id TEXT NOT NULL, -- 拼装 Chat SDK threadId: lark:{chat_id}:{root_message_id}
  last_capture    TEXT DEFAULT '',
  last_hook_at    INTEGER DEFAULT 0,
  updated_at      INTEGER NOT NULL
);

-- 3. 活跃路由反查索引（手机回复时快速定位 block_id）
CREATE INDEX idx_block_threads_thread ON block_threads(chat_id, root_message_id);
CREATE INDEX idx_block_threads_chat   ON block_threads(chat_id, updated_at DESC);
```

### 4.3 噪音过滤边界（只推送核心 Agent）
为了避免普通终端（如 `htop`、构建日志窗口、后台 worker）把飞书刷屏，桥接器采用**显式准入 + 状态过滤**：
- **准入条件（满足其一即纳入监控）**：
  1. 所在 `workspace_root` 已在 `workspace_routes` 中绑定且非 `muted`；
  2. 窗格触发了 Agent 原生 Hook（`POST /v1/hook`）；
  3. 窗格上报了 Rex OSC 7501 程序状态协议（`terminal.program_status_changed`，[Rex 状态协议说明](https://www.mindstudio.ai/blog/rex-terminal-mitchell-hashimoto)）或 `terminal.desktop_notification`（[Rex Events 文档](https://www.superlogical.com/rex/docs/reference/events)）。
- **状态防抖**：对 `terminal.program_status_changed` 增加 800ms 防抖，防止状态快速闪烁导致重复推卡。

---

## 5. 双工通信协议与 `blocked` 外部提取规范

### 5.1 出站（Rex → 飞书）：两级提取与截断策略

当 Agent 处于 `blocked` 状态等待人类确认时，Agent 进程本身已挂起，无法主动调用工具，因此出站链路分为两级：

#### 优先级 1：Agent 原生 Hook（结构化、零噪音）
针对 Claude Code、Codex、Pi 等支持 Hook（`PermissionRequest` / `Notification` / `Stop`）的 Agent，通过轻脚本将事件推送到本机桥接器：
```bash
# Hook 脚本示例（从环境变量自动读取 $REX_BLOCK、$REX_SESSION、$PWD）
rex-lark hook-ingest --event "$HOOK_EVENT" < /dev/stdin
```
- 桥接器收到结构化内容（如待审批工具名、命令内容、或最后一轮回复纯文本）后直接生成干净卡片发出，并更新 `block_threads.last_hook_at = now()`。
- **防重窗口**：若同一 `block_id` 在 5 秒内刚由 Hook 推送过，忽略紧随其后的 `rex events` `blocked` 外部抓屏触发。

#### 优先级 2：`rex capture` 外部增量提取（通用兜底）
当未配置 Hook 的窗格触发 `terminal.program_status_changed`（变为 `blocked` / `done`）或 `terminal.desktop_notification` 时，由桥接器外部执行：
```bash
rex capture -b <block_id> --trim --unwrap
```
提取与清洗流水线：
1. **增量 Diff**：与 `block_threads.last_capture` 对比，找出最长公共前缀行，仅截取**上次推送之后新增的文本**（若整屏重绘导致无公共前缀，则回退取末尾 60 行）。
2. **TUI 噪音清洗**：
   - 剔除残余 ANSI 转义序列；
   - 过滤纯框线/分隔符行（如仅含 `─━═╭╮╰╯│` 的行）；
   - 折叠连续超过 2 行的空白行；
   - 剔除常见 TUI 底部固定快捷键/状态栏尾行（可配置正则黑名单）。
3. **移动端长度分段策略**：
   - **新增内容 ≤ 40 行且 ≤ 1200 字**：完整放入飞书卡片 Markdown 正文。
   - **新增内容 > 40 行或 > 1200 字**：卡片正文仅展示**末尾 30 行**（提问、报错栈尾或 `[Allow / Deny]` 提示位于屏幕最底部），顶部标注 `已省略前 N 行`，卡片底部提供 **`[查看完整输出]`** 按钮（点击后分段发送或以 `.txt` 文件上传完整增量）。
   - *(可选扩展点)*：预留 `Summarizer` 接口，未来可按需接入超快小模型在超过 40 行时生成 3 行摘要置顶。

### 5.2 入站（飞书 → Rex）：指令回注与单手审批

#### 1. 交互卡片快捷按钮
每张 `blocked` 审批卡片底部固定附带交互按钮，回调 `value` 中携带 `{ "block_id": "...", "action": "..." }`：

| 按钮 | 桥接器执行动作（基于 [Rex CLI](https://www.superlogical.com/rex/docs/reference/cli)） |
| :--- | :--- |
| **`允许 (y)`** | `rex send -b <block_id> 'y' && rex send-key -b <block_id> enter` |
| **`拒绝 (n)`** | `rex send -b <block_id> 'n' && rex send-key -b <block_id> enter` |
| **`中止 (Ctrl+C)`** | `rex send-key -b <block_id> ctrl+c` |
| **`刷新屏幕`** | 重新执行 `rex capture -b <block_id> --trim --unwrap` 取末尾 35 行回传 |
| **`查看完整输出`** | 发送该次缓存的完整增量文本 |

#### 2. 飞书文本回复回注
你在手机飞书群或话题里直接发送文字指令时：
1. **反查目标 `block_id`**：
   - 若消息属于某个回复线程（`root_id` 命中 `block_threads`），精确锁定该 `block_id`；
   - 若在某工作区专属群里直接发新消息（无 `root_id`），路由到该 `chat_id` 下最近活跃（`updated_at DESC`）且仍存活的 `block_id`；若该群有多个活跃 Agent 且存在歧义，回复一张选择卡片让你点选目标窗格。
2. **存活校验与串行注入**：
   - 注入前先校验 `rex block inspect -b <block_id> --json` 确认窗格存活（已关闭则回复提示「目标终端已退出」）；
   - 按 `block_id` 加内存串行锁，执行 `rex send -b <block_id> '<text>' && rex send-key -b <block_id> enter`；
   - 注入成功后给你的飞书原消息贴一个 ✅ Reaction（通过 Chat SDK 表情回复能力），给出即时确认反馈。
3. **群内快捷斜杠命令**：
   - `/peek`：抓取当前绑定窗格末尾 40 行屏幕内容；
   - `/ctrl-c`：向当前绑定窗格发送 `ctrl+c`；
   - `/blocks`：列出当前群关联的所有活跃 Rex 窗格。

---

## 6. CLI 与工作区引导 Skill 设计

### 6.1 `rex-lark` CLI 子命令规范
打包为单入口 Bun CLI（全局软链为 `rex-lark`），供用户、Agent 与 Hook 统一调用：

| 命令 | 用途 |
| :--- | :--- |
| `rex-lark init` | 调用 `@larksuite/vercel-chat-adapter` 的 `registerLarkApp` 终端渲染二维码，扫码一键建本机飞书 Bot 并写入 `~/.config/rex-lark/config.json` |
| `rex-lark start` | 启动本机桥接器（支持前台调试或配合 `launchd` 后台保活） |
| `rex-lark bind [--create] [--chat-id <oc_xxx>]` | 检查当前 CWD（Git 根）是否已绑群；未传参数时调飞书 [`GET /open-apis/im/v1/chats`](https://open.feishu.cn/document/uAjLw4CM/ukTMukTMukTM/reference/im-v1/chat/list) 列出 Bot 所在群供选择，传 `--create` 时调 [`POST /open-apis/im/v1/chats`](https://open.feishu.cn/document/uAjLw4CM/ukTMukTMukTM/reference/im-v1/chat/create) 自动建群并拉你入群 |
| `rex-lark unbind` | 解除当前工作区绑定（后续消息回落默认话题群） |
| `rex-lark notify --level <info\|warn\|block> "<text>"` | 供 Agent 主动汇报阶段性总结（自动读取 `$REX_BLOCK`、`$REX_SESSION`、`$PWD`） |
| `rex-lark hook-ingest --event <name>` | 供 Claude Code / Codex / Pi Hook 管道调用，转发结构化事件给本机桥接器 |
| `rex-lark status` | 查看桥接器健康状态、飞书 WS 连接状态与当前路由表 |

### 6.2 工作区绑群引导 Skill（`SKILL.md` 规范）
在 Claude Code / Codex / Pi 中配置一个轻量 Skill（例如 `rex-lark-setup`），职责边界清晰：
- **触发时机**：当用户要求「配置飞书通知 / 绑定飞书群」，或 Agent 在新工作区首次需要通过飞书联系用户时。
- **执行步骤**：
  1. 运行 `rex-lark status --json` 检查当前 Git 根目录是否已绑定 `chat_id` 以及本机桥接器是否在线；
  2. 若已绑定，直接复用，不打扰用户；
  3. 若未绑定，运行 `rex-lark bind --list --json` 获取现有群列表，询问用户：「当前工作区尚未绑定飞书群，请选择已有群、自动新建一个 `[主机名] 项目名` 群，或先使用默认话题群？」；
  4. 按用户确认执行 `rex-lark bind --chat-id <id>` 或 `rex-lark bind --create`。

---

## 7. 精简项目目录结构

```text
rex-lark-bridge/
├── package.json              # 依赖: chat, @larksuite/vercel-chat-adapter, qrcode-terminal
├── tsconfig.json
├── DESIGN.md                 # 本设计文档
├── src/
│   ├── cli.ts                # CLI 入口 (init / start / bind / unbind / notify / hook-ingest / status)
│   ├── config.ts             # ~/.config/rex-lark/config.json 读取与校验
│   ├── db.ts                 # bun:sqlite 初始化与路由/快照 CRUD
│   ├── bridge/
│   │   ├── lark.ts           # Vercel Chat SDK + @larksuite/vercel-chat-adapter 初始化、卡片构建与回调处理
│   │   ├── rex-watcher.ts    # rex events --all --json 长驻流解析 + 防抖
│   │   ├── rex-cli.ts        # rex capture / send / send-key / block inspect 封装与串行锁
│   │   ├── capture-clean.ts  # 增量 Diff、ANSI/TUI 边框清洗与长度截断
│   │   └── local-server.ts   # Bun.serve 本地 Unix Socket (接收 Hook 与 CLI 请求)
│   └── router.ts             # 两级隔离路由解析 (CWD 专属群 -> 默认话题群 -> DM 控制面)
├── hooks/
│   └── claude-hook.sh        # Claude Code / Codex Hook 接入脚本示例
├── skill/
│   └── SKILL.md              # 引导用户绑定当前 CWD 飞书群的 Agent Skill
└── launchd/
    └── com.local.rex-lark-bridge.plist  # macOS 可选开机自启模板
```

---

## 8. 生命周期与可靠性设计

- **保活方式**：
  - **Mac mini（常开）**：推荐用 `launchd`（`KeepAlive: true`）开机自启，掉线自动拉起。
  - **MacBook Air（移动合盖）**：可用 `launchd`（唤醒后自动重连飞书 WS 与 `rex events`），也可由 `rex-lark` CLI 探测 `bridge.sock` 不存在时自动后台拉起（Lazy Spawn）。
- **断线恢复**：
  - 飞书 WS 由 `@larksuite/vercel-chat-adapter` 底层 SDK 自动心跳与重连；
  - `rex events --all --json` 子进程若因 Rex Server 重启断开，Watcher 以 1s → 2s → 5s 退避自动重连；
  - 路由表和线程映射全部落盘在 `bun:sqlite`，桥接器重启不丢上下文。

---

## 9. 分阶段实施与 MVP 验收清单

### Phase 1：最小全双工闭环（MVP）
- [ ] 完成 `rex-lark init`（扫码注册本机飞书 Bot）与 `rex-lark start`（启动 Chat SDK + `bun:sqlite`）。
- [ ] 实现 `rex-watcher.ts` 监听 `terminal.program_status_changed` 与 `terminal.desktop_notification`。
- [ ] 实现 `capture-clean.ts`（增量 Diff + 框线清洗 + 40 行截断）并发送飞书卡片。
- [ ] 实现两级路由（`workspace_routes` 专属群优先 + 默认话题群回落）。
- [ ] 实现飞书回复文字与 `[允许 y]` / `[拒绝 n]` / `[Ctrl+C]` 按钮回调注入 `rex send` / `rex send-key`。
- **MVP 验收标准**：在同机两个不同 CWD 的 Rex 窗格中分别启动 Agent，两者同时进入 `blocked` 时能分别推送到对应飞书群（或独立话题），在手机飞书分别回复后两条指令精准落入各自窗格且互不串台。

### Phase 2：Hook 精准接入与体验增强
- [ ] 实现 `local-server.ts`（Unix Socket）与 `rex-lark hook-ingest`、`rex-lark notify`。
- [ ] 接入 Claude Code / Codex Hook 与 5 秒防重窗口，消除原生支持的 Agent 的 TUI 截屏噪音。
- [ ] 支持卡片 `[查看完整输出]` 与 `[刷新屏幕]`，以及回复成功自动贴 ✅ Reaction。

### Phase 3：自动化引导与防打扰打磨
- [ ] 实现 `rex-lark bind`（列群选择 + 自动建群拉人）与配套 `skill/SKILL.md`。
- [ ] 实现私聊 DM 控制面（`/status`、`/dnd 2h`、`/blocks`）。
- [ ] 提供 macOS `launchd` 安装脚本，在 MacBook Air 与 Mac mini 上双机独立跑通。
