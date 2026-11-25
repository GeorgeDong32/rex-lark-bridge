# rex-lark-bridge 技术方案（v2）

> 定位：Bun 单进程，把 Superlogical Rex 里**你绑定的目录**下 agent 窗格的状态（blocked / error / done）推到飞书对应群，并允许在飞书线程里回文字指令到该窗格。一机一进程一 bot。

---

## 1. 目标与验收

### 目标（按优先级）
1. **状态通知**：绑定目录下的 agent 窗格进入 `blocked` / `error` / `done` 时，对应飞书群的线程里收到一张卡片：标题（状态 + 类型）、副标题（工作区 / 窗格）、`record.msg`、截屏尾部。
2. **文字回注**：在该线程里回复文字 → 注入对应 Rex 窗格（`rex send` + Enter），成功后给这条消息贴 ✅。
3. **按目录分群、绑定即准入**：`@bot bind <目录>` 把群绑到目录；只有绑定目录下的窗格（或 default 群兜底）会被通知，其余完全静默。
4. **一机一 bot、走适配器**：每台机器一个飞书应用；所有飞书交互经 Vercel Chat SDK 的 `@larksuite/vercel-chat-adapter`，不调飞书原生 API；所有 Rex 操作经 `rex` CLI。
5. **可单测、可 dry-run**：纯函数有 `bun test`；`start --dry-run` 不连飞书也能跑通出站流水线。

### MVP 验收标准
- **A1** `bun test` 与 `tsc --noEmit` 全绿。
- **A2** dry-run：绑定目录下的探针窗格报 `state=blocked:kind=question` → stdout 出一张完整卡片（标题 / 副标题 / 截屏尾部）；`working` / `idle` 不出卡；同一状态在防抖窗内重复只出一张；窗格关闭出"终端已退出"。
- **A3** 真机：两个不同目录的窗格同时 blocked → 各自群各一线程各一卡；在各自线程里 `@bot 回文字` → 各自落入对应窗格并收到 ✅；未绑定目录的窗格报状态 → 无任何消息。
- **A4** bridge 重启后：对已有线程 `@bot` 回文字仍能注入（订阅恢复）；重启期间新进入 blocked 的窗格会补推一张卡（对账）。

---

## 2. 边界

| 做（P1） | 不做 |
| --- | --- |
| 出站状态卡片（blocked / error / done）+ 截屏尾部 | 审批按钮（允许 / 拒绝 / Ctrl+C）等任何卡片交互回调 |
| 入站：线程内文字 → `rex send` | 群顶层消息注入、DM 控制面 |
| `@bot` 绑定命令：bind / default / unbind / status | 飞书原生 API（建群、拉人、列群） |
| 一机一 bot，bot 待在多个群 | 跨机中心、多机负载均衡 |
| `start --dry-run`、`rex-lark send` 调试命令 | Hook 直推、`notify`、LLM 摘要、launchd、增量 Diff（P2+） |

---

## 3. 核心概念

- **bot**：`rex-lark init` 扫码创建的飞书应用，一机一个；凭据走 `LARK_APP_ID` / `LARK_APP_SECRET` 环境变量。
- **绑定（route）**：`workspace_routes(path → chat_id)`。path 是绝对路径（绑定时展开 `~`、去掉尾部 `/`）。**绑定即准入**：只有 cwd 命中某条 route 的窗格才会被通知。
- **default 群**：可选。未命中任何 route 的窗格状态发到 default 群；没设 default 就丢弃。
- **窗格（block）**：Rex 终端块 `block:<uuid>`，事件里带 `session_id`。
- **线程**：1 个窗格 = 1 条根帖 + 其下回复。根帖在该窗格首次通知时发出；之后的卡片和用户回复都在这条线程里。

---

## 4. 架构

```
rex events --all --json ─► rex-watcher ─► bridge ─► router ─► transport ─► 飞书
                              (解包/过滤)   (防抖/编排)  (cwd→chat)   (lark | console)
                                            │
                                            ▼
                                        rex-cli (capture / inspect / block call / send)
```

| 文件（`src/`） | 职责 |
| --- | --- |
| `cli.ts` | 子命令 `init` / `start [--dry-run]` / `status` / `route` / `send` |
| `config.ts` | `~/.config/rex-lark/config.json` 读写、默认值、校验；凭据只从 env 读 |
| `db.ts` | `bun:sqlite` 打开、建表；route / kv / block_threads 的 CRUD |
| `rex-bin.ts` | 解析 rex 可执行文件：`config.rexBin` → `$REX_BIN_DIR/rex` → `~/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex` → `PATH` |
| `bridge/rex-cli.ts` | 唯一的 Rex 出口：`events()` 流、`capture()`、`inspectBlock()`、`blockProcess()`、`listSessions()`、`listBlocks()`、`send()`、`sendKey()`；按 block 串行 |
| `bridge/rex-watcher.ts` | 解析 NDJSON、拆 `session_event → block_event` 包裹、产出 `BlockStatus` / `BlockStatusRemoved` / `BlockClosed`；断线退避重连；启动与每次重连后做对账（§5.1 第 1 步） |
| `bridge/router.ts` | cwd 最长前缀匹配 → chat_id；`@bot` 命令解析与执行 |
| `bridge/capture-clean.ts` | 纯函数：去 ANSI、去框线、折叠空行、截断、Lark markdown 转义 |
| `bridge/cards.tsx` | 纯函数：构造根帖与状态卡片（Chat SDK JSX：`Card` / `CardText` / `codeBlock`） |
| `bridge/transport.ts` | 接口 `{ postRoot, postCard, postText, react, onMention, onSubscribedMessage, resubscribe }` |
| `bridge/lark.ts` | Chat SDK + adapter 实现 transport |
| `bridge/console.ts` | dry-run 实现：打印到 stdout |
| `bridge/bridge.ts` | 编排：watcher 事件 → 防抖 → 路由 → 渲染 → 发送；入站 → 注入 |

---

## 5. 关键流程

### 5.1 出站（Rex → 飞书）
1. 事件来源有两条，汇入同一条流水线：(a) `rex-watcher` 实时流里的 `program_status_changed`（只认 `payload.id === ""` 的根记录，忽略 pi-subagents 的子记录）与 `block_closed`；(b) **对账**：启动时和每次重连后，`rex ls --json` → 每个 session `rex block ls -s <id> --json` → 每个窗格 `rex block call … program_status`，把根记录合成一条 `reason: "resync"` 的 `program_status_changed`。`rex events` 只是事件流，不回放历史，没有对账就会漏掉 bridge 不在线期间发生的 blocked。
2. **事件键** = `(state, kind, msg, updated_at)`。`updated_at` 等于该窗格最近一次已通知的 `updated_at` → 跳过（对账与实时流重叠时靠它去重）。
3. 每个 block 一个 **800ms 防抖**：新的根状态到达时替换待发项——新状态 ∈ `notifyStates`（默认 `blocked, error, done`）→ 待发项 = 新状态；新状态是 `working` / `idle` → 待发项清空（blocked 在窗内已被回答，不再发过期卡）。到期发送待发项。
4. 每次状态变化都记 `last_state = record.state`、`last_status_at = record.updated_at`。
5. `program_status_removed`（`ids` 含 `""`）→ 只取消待发的 `blocked`（待发的 `done` / `error` 照发，协议规定它们在进程退出 / 新提示符后存活），并置 `last_state = null`。
6. 取 cwd：`rex block call -b <id> -s <session_id> process` → `foreground.cwd`，退而 `child.cwd`，再退而 `ancestors` 末项的 `cwd`。
7. 路由：route 按路径段做最长前缀匹配（绑定路径与 cwd 两侧 `realpath`；`/a/bc` 不算命中 `/a/b`）→ `chat_id`；否则 default 群；否则丢弃。
8. 该 block 在该 chat 下还没有线程 → 发根帖 `🧵 {工作区} · {block label} ({短 id})`，`thread.subscribe()`，写 `block_threads`。
9. `rex capture -b <id> -s <session> --trim --unwrap` → 清洗 → 截断（≤ 40 行且 ≤ 1200 字全放；否则末 30 行 + 首行"…已省略前 N 行"）→ 卡片 → `thread.post()`。
10. `block_closed`：该 block 的每个线程回一句"终端已退出"（`notifyBlockClosed`），删该 block 全部行。

卡片格式：
- 标题：`⛔ blocked · permission` / `❌ error` / `✅ done`
- 副标题：`{工作区} · {block label} · {短 id}`
- 正文：`**{app}**：{msg}`（有才显示）+ 代码块（截屏尾部）
- 尾注：`{hostLabel} · HH:mm`

### 5.2 入站（飞书 → Rex）
**回复必须 `@bot`**：adapter 底层 `@larksuite/channel` 的默认策略 `requireMention: true` 会丢弃群里不 @ 的消息（`reject` 原因 `no_mention`），与飞书权限无关；`@` 后消息进入 `onSubscribedMessage`（已订阅线程不再触发 `onNewMention`）。P2 可选用 adapter 的 `channelFactory` 注入 `policy.requireMention: false` 去掉这个要求，但那是 `@internal` 接口、要锁版本，P1 不做。

1. `onSubscribedMessage(thread, message)`：`message.author.isMe` 跳过。
2. `thread.id` 解析成 `(chat_id, root_id)`（格式 `lark:{chatId}:{rootId}`）→ 查 `block_threads(chat_id, root_message_id)` → `block_id`。查不到说明不是我们的线程，静默忽略。
3. **先判命令**：`message.isMention` 且去掉 @ 之后的第一个词 ∈ 命令集（`bind` / `default` / `unbind` / `status` / `help`）→ 走 §5.3 的命令处理，不注入。命令在线程里同样生效。
4. 文本规范化：去掉开头的 `@机器人`，换行与连续空白压成单空格，trim；空则忽略。
5. **存活与归属校验**：`inspectBlock` 不存在 → 回"终端已退出"，删行；`block call process` 的 `foreground.pid` ≠ `program_status` 根记录的 `owner.pid` → 回"agent 已退出，未注入"，不注入（防止文字 + Enter 落进 shell 被当命令执行）。
6. 按 block 串行：`rex send -b <id> -s <session> <text>` → `rex send-key -b <id> -s <session> enter`。
7. 成功 → `adapter.addReaction(threadId, messageId, "OK")`；失败 → `thread.post("注入失败：{原因}")`。

### 5.3 绑定命令（`onNewMention`）
去掉 @ 之后取第一个词为命令，其余为参数；未知命令回用法。

| 命令 | 行为 |
| --- | --- |
| `bind <名字 或 路径>` | 参数含 `/` 或以 `~` 开头 → 当路径，`resolve` + `realpath` 后必须存在；否则当名字：枚举所有活窗格的 cwd（`rex ls --json` → 每个 session `rex block ls -s <id> --json` → 每块 `block call process`），每条 cwd 取 **git 根**（无 `.git` 取 cwd），匹配 `basename === 名字` 或 `路径以 /名字 结尾`。唯一命中 → 写 route，回"✅ 已绑定 {path} → 本群"；多命中 → 列候选路径，请用户带更长后缀重发；零命中 → 提示可直接给路径 |
| `default` | `kv.default_chat_id = 本群`，回确认 |
| `unbind <名字 或 路径>` / `unbind default` | 删 route / 清 default |
| `status` | 列 route（path → 群）、default、当前线程表（block 短 id · label · last_state） |
| `help` / 无参数 | 用法 |

### 5.4 启动与恢复
1. 读 config、打开 db、校验凭据存在（dry-run 跳过）。
2. transport 初始化（`chat.initialize()`）。
3. 对 `block_threads` 每行 `chat.thread(id).subscribe()`（失败只记日志）。
4. 启动 watcher；收到退出信号 → `chat.shutdown()`、关 db。

---

## 6. 数据与配置

```sql
CREATE TABLE workspace_routes (
  path     TEXT PRIMARY KEY,
  chat_id  TEXT NOT NULL,
  label    TEXT,
  bound_at INTEGER NOT NULL
);
CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL);
-- 一个窗格可能因 cwd 换到另一条 route 而在不同群各有一条线程
CREATE TABLE block_threads (
  block_id        TEXT NOT NULL,
  session_id      TEXT NOT NULL,
  block_label     TEXT,
  chat_id         TEXT NOT NULL,
  root_message_id TEXT NOT NULL,
  last_state      TEXT,
  last_status_at  TEXT,
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY (block_id, chat_id)
);
CREATE INDEX idx_block_threads_root ON block_threads(chat_id, root_message_id);
```

`~/.config/rex-lark/config.json`（非敏感项）：
```json
{
  "hostLabel": "mac-mini",
  "domain": "feishu",
  "notifyStates": ["blocked", "error", "done"],
  "notifyBlockClosed": true,
  "rexBin": null,
  "debounceMs": 800,
  "tailLines": 30,
  "maxLines": 40,
  "maxChars": 1200
}
```
- 凭据只走环境变量 `LARK_APP_ID` / `LARK_APP_SECRET`；`init` 结束时打印 export 行，不落盘。
- 状态库：`~/.config/rex-lark/state.db`。

---

## 7. CLI

| 命令 | 作用 |
| --- | --- |
| `rex-lark init` | `registerLarkApp` 扫码建本机 bot（`qrcode-terminal` 渲染二维码）→ 打印 export 行 → 写非敏感 config |
| `rex-lark start [--dry-run]` | 启动 bridge；`--dry-run` 用 console transport，不连飞书 |
| `rex-lark route add <path> --chat <chat_id>` / `route ls` / `route rm <path>` | 不经飞书直接管理 `workspace_routes`；dry-run 时 `--chat` 可填任意占位（如 `dry-run`） |
| `rex-lark status` | 打印 route / default / 线程表 / rex 路径 / 凭据是否就位 |
| `rex-lark send --block <id> [--session <id>] "<text>"` | 走与飞书入站完全相同的 `injectText()`（含归属校验），本地调试用 |

使用顺序：`init`（每机一次）→ 飞书客户端建群并拉入 bot → `start` → 每个群里 `@bot bind <项目名>` → 完事。

---

## 8. 可靠性与安全

- watcher 断线：1s → 2s → 5s 退避重启；每次重连后跑一遍对账（§5.1 第 1 步），bridge 不在线期间发生的 blocked 不会丢。
- 每次出站事件都重新取 cwd 并路由；窗格 cwd 变到另一条 route → 在新群开新线程（`block_threads` 以 `(block_id, chat_id)` 为主键）。
- 注入只认线程内 `@bot` 回复；先判命令；存活 + 归属校验；单行化；按 block 串行；没有任何按钮。
- Chat SDK `concurrency` 设为 `"concurrent"`：默认 `"drop"` 会在上一条还在处理时把下一条回复直接丢掉。
- 卡片正文一律经 `escapeLarkMarkdown`（截屏内容来自用户终端）。
- 密钥不写文件、不打日志。

---

## 9. 测试

- `bun test`：`rex-events`（真实事件样本解包）、`capture-clean`、`router`（路径段最长前缀、bind 名字解析、命令解析）、`debounce` 状态机（替换 / 取消 / removed）、入站文本规范化。
- `tsc --noEmit`。
- 真机 dry-run（A2）：在 Rex 里起探针窗格 `printf '\033]7501;state=blocked:kind=question:app=probe:msg=<base64>\007'`。
- 注入：探针窗格跑 `cat`，`rex-lark send --block <id> "hello"` 后 `capture` 能看到 hello。
- 飞书端到端（A3 / A4）：用户扫码后按第 7 节步骤验收。

---

## 10. 分阶段

- **P1**：本文全部。
- **P2**：launchd；`channelFactory` + `policy.requireMention: false` 让回复不再需要 @（`@internal`，锁版本）；`[刷新屏幕]` 只读按钮（需后台订阅 `card.action.trigger`）；Hook 直推 / `notify`。
- **P3**：DM 控制面；`done` 按 route 开关。

---

## 11. 已核实事实（实现依据）

### Rex（0.1.0-preview.23，本机实测）
- `rex events --all --json` 输出 NDJSON；终端事件双层包裹：`{"type":"session_event","payload":{"session_id","event":{"type":"block_event","payload":{"block_id","creator_name","name","payload"}}}}`。
- `program_status_changed.payload = { id, record: { state, kind?, app?, effective_app?, msg?, updated_at, owner }, reason }`，`msg` 已 base64 解码。`program_status_removed.payload = { ids[], reason }`。
- 7501 报告格式 `OSC 7501 ; state=blocked:kind=permission:app=x:msg=<base64> ST`（key=value 对）；裸 `7501;working` 被 Rex 静默丢弃。
- `rex block call -b <id> -s <session> process` → `{ foreground: { cwd, pid, name, … } | null, child, ancestors[] }`；`rex block call … program_status` → `{ records[] }`。
- `rex block inspect <id> -s <session> --json` → `{ session_id, block: { block_id, label, … } }`，**不含 cwd**。
- `rex capture -b <id> -s <session> --trim --unwrap`；`rex send`、`rex send-key … enter`；`rex ls --json` → `{ sessions: [{ session_id, label }] }`；`rex session inspect <label> --json` 含 `label`；`rex block ls --json` **必须带 `-s`**（`--all --json` 被拒）→ `{ blocks: [{ block_id, label, flavor, … }] }`。
- 块内环境变量只有 `REX_BLOCK`、`REX_SERVER`、`REX_BIN_DIR`，没有 `REX_SESSION`。`rex` 不在 PATH。
- pi 1.6.0 的 `msg` 只含 session 名 / dialog 标题 / 错误首行；pi-subagents 报子记录 `id: "subagents/…"`。
- 飞书长连接是集群随机分发、不广播 → 一机必须独立 `APP_ID`。

### Chat SDK / adapter（chat 4.45.0、@larksuite/vercel-chat-adapter 0.3.0，读源码核实）
- `createLarkAdapter({ appId, appSecret, domain })`；`new Chat({ userName, adapters: { lark }, state: createMemoryState(), concurrency: "concurrent" })`，其中 `createMemoryState` 来自 `@chat-adapter/state-memory`（`chat` 不导出它，`state` 为必填）；`chat.initialize()` 打开 WS 并常驻。
- 卡片组件是 `Card` / `CardText` / `codeBlock(value, lang?)`（README 里的 `Text` 已改名为 `CardText`）；`chat/jsx-runtime` 提供 JSX runtime。
- threadId = `lark:{chatId}:{rootId}`；空 rootId 时 `postMessage` 发顶层消息（不带 `replyTo`）。`chat.thread(id)` 可从存储的 id 恢复 Thread；`thread.subscribe()` 之后回复才进 `onSubscribedMessage`；订阅状态在内存，重启需重订阅。
- `onNewMention` 只对未订阅线程里的 @ 触发；`onSubscribedMessage` 对已订阅线程的所有消息触发。
- 出站 reaction 只在 adapter 对象上：`adapter.addReaction(threadId, messageId, "OK")`。
- JSX：`chat/jsx-runtime`；`<Card title=…><Text/>…</Card>` 渲染为卡片 JSON 2.0。
- 底层 `@larksuite/channel` 对群消息默认 `requireMention: true`，不 @ 的消息在 adapter 内部就被拒掉（`no_mention`），与飞书权限无关；所以 P1 要求回复带 @。
- `registerApp` 固定走 `accounts.feishu.cn`（本机 lark-cli 配置的 brand 是 `feishu`，匹配）；若以后用 Lark 品牌，adapter 需要 `domain: "lark"`，因此 `domain` 进 config。
- 飞书 `POST /im/v1/chats` 只能建普通群 → 群由用户在客户端手建并拉入 bot。
