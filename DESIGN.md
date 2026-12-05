# rex-lark-bridge 技术方案（v2）

> 定位：Bun 单进程，把你**绑定的那个 Rex 终端 tab** 里 agent 的 `blocked` 状态推到对应飞书群；群里 `@机器人` 的文字进入该 tab，agent 的回答发回群里。一机一进程一 bot，一个群对应一个终端。

---

## 1. 目标与验收

### 目标（按优先级）
1. **绑定即准入、一个身份档里一群一终端**：在目标终端里 `rex-lark bind [--profile <名字>]` 拿到一次性 bind id，群里对该 profile 的机器人发 `bind <id>` 完成；之后只有这个终端的状态会发到这个群，其余终端完全静默。同一个群可以在两个身份档各绑一个终端（一群两声部）。
2. **状态通知**：被绑定终端进入 `blocked` 并持续 `blockedHoldMs`（30s）后群里收到一张卡片（标题、`record.msg`、截屏尾部）——pi 把扩展弹出的选择菜单也报成 `blocked`，用户随手开合的菜单等不到 30s 就解除，不出卡；一轮**正常结束**（`done`）发一行 `✅ Done`（只有末尾元信息，不抓屏）——飞书发起的轮次必发，本地发起的轮次仅本机 `monitor on` 时发；`error` 可配。
3. **手机 → 终端**：群里任意一条消息（不需要 @ 机器人）→ 注入被绑定终端（`rex send` + Enter），文字带 `【rex-lark 飞书投递】` 来源模板，成功后贴 OK 反应（agent 回复后撤掉）。
4. **终端 → 手机**：agent 用 `rex-lark reply "<文字>"` 把回答发回该群（经本机 Unix socket 交给 bridge）。
5. **一机一 bot 为默认，多身份可选、走适配器**：默认身份 `rex` 用 `rex-lark init` 扫码创建的飞书应用；其他 profile（如 `assistant`）各有自己的飞书应用，bridge 为每个 profile 开一条 websocket；所有飞书交互经 Vercel Chat SDK 的 `@larksuite/vercel-chat-adapter`，不调飞书原生 API；所有 Rex 操作经 `rex` CLI。
6. **可单测、可 dry-run**：纯函数与编排有 `bun test`；`start --dry-run` 不连飞书也能跑通出站流水线。

### MVP 验收标准
- **A1** `bun test` 与 `tsc --noEmit` 全绿。
- **A2** dry-run：被绑定终端的探针报 `state=blocked:kind=question` → stdout 出一张完整卡片（标题 / 副标题 / 截屏尾部）；`done` 默认不出卡；防抖窗内 blocked → working 不出卡；窗格关闭出"终端已退出"并解绑。
- **A3** 真机：`rex-lark bind` → 群里 `@bot bind <id>` → 被绑定终端 blocked → 群里出一张顶层 `⛔ blocked` 卡片；群里发一句文字（不 @）→ 落入该终端并贴 OK 反应；`rex-lark reply` → 群里出一张无标题卡（正文是 agent 的话）；未绑定终端报状态 → 无任何消息。
- **A4** bridge 重启后：群里发文字仍能注入；重启期间新进入 blocked 的终端会补推一张卡（对账）。

---

## 2. 边界

| 做（P1） | 不做 |
| --- | --- |
| 出站：`blocked` 卡片（`error` / `done` 可配）+ 截屏尾部 | 审批按钮（允许 / 拒绝 / Ctrl+C）等任何卡片交互回调 |
| 入站：群里任意文字（不需要 @）→ 被绑定终端 | 按 cwd 自动路由、兜底群、DM 控制面 |
| 出站：agent `rex-lark reply` / `notify` → 该群 | 飞书原生 API（建群、拉人、列群） |
| 绑定：`rex-lark bind` + `@bot bind <id>`、`unbind`、`status` | 跨机中心、多机负载均衡 |
| 一机一 bot，bot 待在多个群，一群一终端 | Hook 直推、LLM 摘要 |
| 入站图片 / 文件：adapter 给出 `resources`，下载后把本机路径注入（唯一出口 `lark-rest.ts`，一个 tenant token 缓存） | 其它任何飞书原生 API |
| 群消息不要求 @：用 adapter 的 `channelFactory`（`@internal`，依赖已锁版本）关掉底层 channel 的 `requireMention` | 多群广播、按人过滤 |
| `start --dry-run`、`rex-lark send` / `bindings` 调试命令 | |

---

## 3. 核心概念

- **profile（身份）**：一个飞书应用 = 一个 bot。`rex` 是默认身份，凭据走 `LARK_APP_ID` / `LARK_APP_SECRET` 环境变量（存量 shell / launchd 不动）；其他 profile 用 `rex-lark profile add <名字> --env-file <.env>` 把凭据拷进 `~/.config/rex-lark/profiles.json`（600）。**身份是绑定的属性，不是每条消息的选择**：bridge 为每个 profile 各开一条 websocket，消息到达哪个 bot 就只路由给该 profile 档下的绑定；出站按发起 block 的绑定选 profile，`rex-lark reply` / `notify` 不需要新参数。
- **渠道（channel）/ 主渠道（home）**：同一终端在同一 profile 下可绑多个会话，每个会话是一个渠道；主渠道是终端的属性（settings 表 `home:<profile>:<block>` → chat_id，`bind --home` 或聊天里的 `home` 命令设置）。出站不带 `--to`：`reply` 回到该终端最近一条入站消息所在的渠道（`REPLY_TARGET_TTL_MS` 内），`notify` 与状态卡发主渠道；只绑一个会话时就是它；`--to <chat_id | home>` 指定——渠道名只用于显示，群名会重复会改，寻址只认 id；多渠道且无主渠道时 reply / notify 拒绝并列出渠道，状态卡发最新绑定的渠道并记日志。多渠道终端的入站前缀带渠道名。渠道名实时查 `GET /im/v1/chats/:id`（每个 transport 缓存 10 分钟），私聊显示「私聊」。同一群绑了多个身份时，入站 mention 的 open_id 若属于本桥的另一个身份（启动时各 transport 用 `/bot/v3/info` 报的），这边不投递、记日志；@ 人或没 @ 则各进各的终端。
- **终端（block）**：Rex 的一个 tab，`block:<uuid>`，事件里带 `session_id`。`REX_BLOCK` 环境变量在每个 tab 里自动存在。
- **绑定（binding）与投递方式（mode）**：`bindings((profile, chat_id) PK → mode, block_id | NULL)`。`inject` 指向一个 Rex tab（入站敲进终端）；`stream` 不指向任何终端（入站进桥内队列，由跑 `rex-lark listen --chat <chat_id>` 的进程读取，守护进程 / GUI agent / 脚本都可以）。同一 profile 下一个群对应恰好一个绑定，再 bind 就是切换；**跨模式切换要先 unbind**（群已有终端绑定时 stream 码被拒，反之亦然）。一个终端只能属于一个 profile（在另一个 profile 里 bind 它会被拒绝）。**绑定即准入**：只有被绑定终端的状态会发卡，只有被绑定终端会收到注入；stream 绑定没有状态卡、blocked、Done、monitor 广播和主渠道——那些都是终端的事。CWD / workspace 从来不是绑定的键，只用于显示，所以同一 workspace 里的一个终端 agent 和一个进程 agent 各绑各的会话互不干扰。
- **bind id**：`rex-lark bind` 在目标终端里生成的一次性 6 位码（10 分钟有效），群里 `@bot bind <id>` 兑换成绑定。发起 bind 的终端就是被绑定的终端，所以不需要按目录猜。`rex-lark bind --mode stream --label <名字>` 在任何目录都能跑：码兑换成 stream 绑定，不涉及终端。
- **stream 的监听者（listener）**：一个 stream 绑定同一时刻只允许一个 `listen` 连接（后来的 409）。监听者不在线时入站在桥内缓存（`STREAM_BUFFER_MAX` 50 条 / `STREAM_BUFFER_TTL_MS` 30 分钟，超出丢最旧、计数进 `status`），上线先补发再实时。协议是 Unix socket 上的长连接 `GET /v1/inbound?chat=<id>&profile=<p>`，一行一个 JSON（`hello` / `message` / `end`）；客户端断开靠 `req.signal` 与流的 `cancel()` 感知（实测 SIGKILL 也能感知）；Bun 的 `idleTimeout`（默认 10 s）会掐断静默的流式响应，而按请求的 `server.timeout(req, 0)` 在 1.4.5 上不起作用，所以 socket 服务设 `idleTimeout: 0`（`SERVER_IDLE_TIMEOUT_SECONDS`，实测 12 s 静默后仍能收帧）。
- **卡片平铺**：状态卡片、`notify`、终端退出通知是群里的顶层消息，平铺好读；`reply`（含 `--file`）与命令确认、"注入失败"作为对你那条消息的回复贴在下面（`postCard(…, replyTo)` 嵌套）。通道层已关 `requireMention`，群里不用 @：每条消息都经 `onNewMention` / `onNewMessage` 到达同一个 handler。

---

## 4. 架构

```
rex events --all ──► rex-watcher ──► bridge ──► transport ──► 飞书
                        (解包/过滤)    (绑定过滤/防抖)  (lark | console)
rex-lark bind ◄─ pending_binds ◄─ bridge ◄─ @bot bind <id>
rex-lark reply/notify ──(unix sock)──► bridge ──► transport
群文字（不用 @）──► transport ──► bridge ──► rex-cli ──► rex send（被绑定终端）
```

| 文件（`src/`） | 职责 |
| --- | --- |
| `cli.ts` | 子命令 `init` / `bind` / `listen` / `start [--dry-run]` / `status` / `bindings` / `send` / `reply` / `notify` / `monitor` / `launchd` / `skill`；只做参数解析、组装依赖和打印；`serveBridge` 是 socket ↔ bridge 的唯一 adapter（`cmdStart` 与测试 harness 共用）；入口在 `import.meta.main` 下，测试直接调 `main(argv)` |
| `config.ts` | `~/.config/rex-lark/config.json` 读写、默认值、校验；凭据只从 env 读 |
| `db.ts` | `bun:sqlite` 打开、建表与迁移链；`Bindings.bind` 是绑定产生的唯一入口（一会话一绑定、跨模式先 unbind、一终端一身份都在这里），`list` / `byChat` / `byBlock` / `remove`；pending_binds / block_state / settings 的 CRUD |
| `rex-bin.ts` | 解析 rex 可执行文件：`config.rexBin` → `$REX_BIN_DIR/rex` → `~/Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex` → `PATH`；短 id |
| `bridge/rex-cli.ts` | 唯一的 Rex 出口：`events()` 流、`capture()`、`inspectBlock()`、`blockProcess()`、`programStatus()`、`listSessions()`、`listBlocks()`、`send()`、`sendKey()` |
| `bridge/rex-terminal.ts` | 对一个终端 tab 做事：workspace 解析、读屏幕、注入一行（剥控制字符、owner 校验、type→Enter→校验、按 tab 串行） |
| `bridge/rex-watcher.ts` | 解析 NDJSON、拆 `session_event → block_event` 包裹、产出 `status` / `removed` / `closed`；断线退避重连；`resyncBound` 对账 |
| `bridge/turn.ts` | 一个轮次谁发起的（飞书注入 / 本地）、agent 刚发过言、广播确认——「这轮结束发不发 Done」的规则只在这里 |
| `bridge/notify-queue.ts` | 防抖：同一终端的新状态替换待发的旧状态；`working` 取消待发的 blocked；blocked 要持续 `blockedHoldMs` 才发 |
| `bridge/commands.ts` | 纯函数：命令解析、入站文本规范化、bind 码生成（Lark 的 thread id 文法只在 `lark.ts` 里） |
| `profiles.ts` | profile 清单：`rex` 来自环境变量，其余来自 `profiles.json`（600）；`parseEnvFile`、`isKnownProfile` |
| `bridge/channels.ts` | 主渠道的存取（settings）与 `pickChannel`：`--to <chat_id \| home>` 的解析与缺省规则 |
| `bridge/bind.ts` | `rex-lark bind [--profile] [--mode inject\|stream]`：为 tab 或 stream 铸带 profile 的一次性码并登记 pending_bind |
| `bridge/stream.ts` | stream 绑定的入站队列：每个绑定一个监听者槽位、有界短期缓存、`hello` / `message` / `end` 帧 |
| `bridge/protocol.ts` | 本地 socket 的路由与请求/响应类型（server 与 client 共用的唯一出处）；`SendRequest` 是互斥的判别联合（tab 或 chat，不能都有），`parseSendRequest` 是唯一检查请求形状的地方 |
| `bridge/local-server.ts` | Unix socket server：`GET /v1/status`、`POST /v1/send`、`POST /v1/monitor`、`GET /v1/inbound`（流）、`POST /v1/unbind`；启动前探测 socket 防多实例 |
| `bridge/bridge-client.ts` | CLI 侧的 socket client：`status()` / `send()` / `monitor()` |
| `bridge/capture-clean.ts` | 纯函数：去 ANSI、去框线、折叠空行、截断、Lark markdown 转义、活码打码 |
| `bridge/cards.ts` | 纯函数：状态卡片 / agent 消息卡片 / 通知卡片的 `CardSpec` |
| `bridge/cards.tsx` | `CardSpec` → Chat SDK JSX（`Card` / `CardText`） |
| `bridge/transport.ts` | 接口 `{ postCard(chatId, spec, replyTo?), postText(chatId, text, replyTo?), react(chatId, messageId), onMessage, fetchResources?, postFile?, botName? }` |
| `bridge/lark.ts` | Chat SDK + adapter 实现 transport |
| `bridge/console.ts` | dry-run 实现：每个 profile 一个实例，打印到 stdout |
| `bridge/lark-rest.ts` | 唯一直接调飞书 REST 的 adapter：tenant token（一个缓存）、get / postForm / postJson、botName；`appSecret` 只被它和 SDK 看到 |
| `bridge/lark-resources.ts` | 下载消息里的图片 / 文件到 `~/.config/rex-lark/inbox/`（经 lark-rest；每条 ≤10 个、单个 ≤20 MiB 流式到上限即停） |
| `bridge/inbox.ts` | inbox 策略：文件名净化 `inboxFileName`、7 天 + `inboxMaxBytes` 保留 `pruneInbox`、每日 03:00 `scheduleDaily` |
| `bridge/lark-upload.ts` | `rex-lark reply --file`：分类、上传、发消息（经 lark-rest） |
| `bridge/status.ts` | `chatStatus(db, chatId)`（码不在输入里，聊天输出拿不到）/ `localStatus(db, extra)`（含活码，只给本机）/ `liveBindings` 返回三态事实（live / gone / failed，按绑定顺序），排版函数分开 |
| `bridge/bridge.ts` | 编排：watcher 事件 → 绑定过滤 → 防抖 → Turn 判决 → 渲染 → 发送；入站 → 命令或经 RexTerminal 注入；agent 消息；monitor 开关与广播 |
| `skill/SKILL.md` | 给 agent 的约定：【rex-lark 飞书投递】前缀的含义、`reply` / `notify` / `bind` 怎么用 |

---

## 5. 关键流程

### 5.1 出站：状态卡片（Rex → 飞书）
1. 只看**被绑定终端**：事件里的 `block_id` 查不到 `bindings` 行就直接忽略。
2. 事件来源两条，汇入同一条流水线：(a) `rex-watcher` 实时流里的 `program_status_changed`（只认 `payload.id === ""` 的根记录，忽略 pi-subagents 的子记录）与 `block_closed`；(b) **对账**：启动时和每次重连后，对每个绑定 `rex block call … program_status`，把根记录合成一条 `reason: "resync"` 事件。`rex events` 不回放历史，没有对账就会漏掉 bridge 不在线期间发生的 blocked。
3. `notifyStates`（默认 `blocked` + `done`）之外的状态不通知，并取消待发的 blocked——问题已被回答或 agent 已继续，不该再发过期卡。`resync` 来的 `done` 永不通知。
4. 去重：`updated_at` 不晚于该终端最近一次已通知的 `updated_at` → 跳过（对账与实时流重叠时靠它）。
5. 每个终端一个 **800ms 防抖**：新的可通知状态替换待发项；`program_status_removed`（`ids` 含 `""`）只取消待发的 `blocked`（`done` / `error` 按协议在进程退出后存活，照发），并置 `last_state = null`。
6. `done` 按**轮次来源**决定发不发：进入 `working` 时若紧跟在一次飞书注入之后（`remoteTurnWindowMs`，60s）记为 remote，否则 local。remote 轮一定发（人在手机上）；local 轮只有本机 `monitor on`（全局开关，`rex-lark monitor on` 或聊天里 `monitor on`）才发——在机器前面干活时不刷 Done；离开时一键全开、回来一键全关。开着 `monitorBroadcast`（默认）时，`monitor on` 还会向本机每个绑定终端注入一行系统提示（`monitorAwayText`："用户已离开…之后每轮结束用 rex-lark reply 发摘要；用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要"）；`monitor off` 只切开关、不打扰任何 agent（用户回来后会直接和 agent 说话，agent 自己能感知）；注入前若该终端不在 `working`，则它为这条提示跑的确认轮**不发 Done**（`turns.acknowledged`），正在干活的终端则是排队消费、Done 照常。终端已关闭或 agent 不在则跳过。`rex-lark monitor` 经 bridge 的 socket `POST /v1/monitor` 执行，广播与抑制都在 bridge 进程内；bridge 未运行时只切开关。`blocked` 不受此门控。要发的 `done` 不抓屏：`✅ Done` + 末尾元信息引用块；若该终端 `doneSuppressAfterReplyMs`（60s）内刚发过 `reply` / `notify`，则跳过，避免卡片叠在一起。其余状态 `rex capture -b <id> -s <session> --trim --unwrap` → 清洗 → 截断（≤ 40 行且 ≤ 1200 字全放；否则末 30 行，仍超则从顶部整行裁掉）→ 卡片 → `thread.post()`。
7. `block_closed`：群里顶层发"👋 终端已退出，绑定已解除"（`notifyBlockClosed`），删状态行和绑定。

卡片：标题 `⛔ blocked · permission` / `❌ error` / `✅ done`；正文 `**{app}**：{msg}` + 代码块（截屏尾部）；末尾一行 `> {工作区} · {终端 label}-{短 id} on {hostLabel} · HH:mm` 引用块放元信息。`rex-lark reply` 的卡片没有标题、正文就是 agent 的话（`notify` 带 `📢 通知` 标题），元信息同样放末尾引用块。

### 5.2 绑定流程（bind id）
1. 用户在目标终端里（通常是对 agent 说"绑一下"）运行 `rex-lark bind`：读 `$REX_BLOCK`，`block call process` 取 cwd → `workspaceRoot`（git 根，无 `.git` 取 cwd）作 `path`、目录名作 `label`，生成 6 位码（去掉 0/O/1/I）写 `pending_binds`，10 分钟过期。bridge 启动时经 `/bot/v3/info` 取一次 bot 名；CLI 向 bridge 要 bot 名后打印：`bind id: K7Q2XF` 和"在飞书里对 {bot 名} 发（群或私聊，不用 @）：bind K7Q2XF"——一行可直接复制，不带 @（纯文本粘贴的 @ 不会被当成提及，名字含空格还会扰乱命令解析）。
2. 群里 `@bot bind K7Q2XF`：归一化（大小写、连字符）→ 查 `pending_binds` → 本群已有另一模式的绑定则拒绝（先 unbind）→（inject 码）发起终端还活着（否则作废并提示重来）→ `bindings` 以 `(profile, chat_id)` 为主键写入（同一群再 bind 即切换）→ 删 pending → 回"✅ 已绑定 {label}（终端 {短 id}）→ 本群"；（stream 码）不需要终端，回 listen / reply 的 `--chat` 用法。
3. `@bot unbind`：删绑定。`@bot status`：绑定、待确认的 bind id。

### 5.3 入站（飞书 → Rex）
**不需要 @**：群与终端一一对应，群里每句话都该进终端。adapter 底层 `@larksuite/channel` 默认 `requireMention: true`，而 adapter 的公开配置关不掉它，于是用它标 `@internal` 的 `channelFactory` 注入 `policy: { requireMention: false, dmMode: "open" }`（依赖版本全部锁死；单聊同样可以 bind，bot 的私聊就是一个普通 `oc_` 会话）。@ 消息进 `onNewMention`，其余进 `onNewMessage`（无过滤 pattern），汇到同一个 handler；bridge 从不订阅线程。**前提**：飞书应用要有「接收群聊中所有消息」权限（`im:message.group_msg`），否则飞书根本不会把不 @ 的消息推给 bot——init 后实测，缺了要去开发者后台加权限并发版。bridge 自己发的消息（`authorIsMe`）跳过，避免自问自答。

1. 第一个词 ∈ 命令集（`bind` / `unbind` / `status` / `monitor` / `home` / `help`；未绑定的会话只响应 `bind` / `help`）→ 走 §5.2 命令，不注入（消息里带 @ 时先剥掉 @）。@ 了本桥另一个身份 bot 的消息（按 mention 的 open_id 判断）不投递、只记日志。
2. `chat_id` 查 `bindings`；是 `stream` 绑定则不敲终端：附件下载后打包成一帧 `message`（文本保留换行，只剥 @ 与控制字符；`resources[]` 带本地 `path` 或 `error`）推给监听者并贴 OK 反应，没有监听者只缓存。
3. （inject）被绑定终端不存在则静默忽略。文本规范化：去 @、换行与连续空白压成单空格；空则忽略。
4. **附件**：消息带 `resources[{type, fileKey, name}]`（adapter 从原始事件解析，图片在文本里只剩 `![image](key)` 占位）→ bridge 调 transport 的 `fetchResources` 下载到 `inbox/`，占位从文本里剥掉，路径拼进文本末尾（`附件 N 个：/path… ，用 read 查看`）；纯图消息文本为"发了 N 个附件"。
5. **注入模板**：注入的是单行 `inboundTemplate`（默认 `【rex-lark 飞书投递】（默认用 rex-lark reply 回复）{text}`——提示放在用户文字**前面**且写成"默认"，用户在文字里明确要求"在终端回复"时不会被盖掉，知道发送者时前缀为 `【rex-lark 飞书投递·名字】`），没装 skill 的 agent 也知道该用 `rex-lark reply` 回；详细约定在 `skill/SKILL.md`。bridge 记住每个群最近一条消息。
6. **存活与归属校验**：`inspectBlock` 不存在 → 回"注入失败：终端已退出"并解绑；`block call process` 的 `foreground.pid` ≠ `program_status` 根记录的 `owner.pid` → 回"注入失败：agent 已退出，未注入"（防止文字 + Enter 落进 shell 被当命令执行）。
7. 按终端串行，配方同 rex-flow 的 flow-send：`rex send <text>`（只是把字打进输入框）→ 等 `submitDelayMs`（1.2s）→ `send-key enter` → 等 `submitVerifyMs` 内出现提交证据（7501 根状态变化，或截屏末 6 行不再有草稿）→ 没有就再补一次 enter，仍没有则回"按了两次回车，文字仍停在输入框"。
8. 成功 → `transport.react(chatId, messageId, "OK")`，只表示"已送进终端"；agent `rex-lark reply` 引用回复该消息后撤掉（`removeReaction`）。

### 5.4 agent → 飞书（`rex-lark reply` / `notify`）
CLI 在终端里读 `$REX_BLOCK`，`POST` 到 bridge 的 Unix socket（`~/.config/rex-lark/bridge.sock`，`/v1/send {blockId, text, kind}`）；stream 绑定的进程用 `--chat <chat_id> [--profile <名字>]` 代替（`{chatId, profile, text, kind}`，与 `blockId` 二选一，没有 `to`，也不看 shell 里的 `REX_BLOCK`），卡片 footer 为 `{label} · stream-{短 chat id} on {host}`。bridge 查绑定 → 无标题卡片**引用回复**该群最近 30 分钟内最后一条消息（`replyTo`），没有则顶层；`📢 通知` 始终顶层。文本按 Lark markdown 原样透传（agent 自己写的）。bridge 没在跑或终端没绑定，CLI 非零退出并说明原因。

### 5.5 启动与恢复
1. 读 config、打开 db、校验凭据存在（dry-run 跳过）。
2. transport 初始化（`chat.initialize()`），启动 Unix socket 服务。
3. 对绑定终端做对账。
4. 启动 watcher；收到退出信号 → 停 socket、`chat.shutdown()`、关 db。

---

## 6. 数据与配置

```sql
-- 一个 profile 里一个群恰好一个绑定；mode 决定入站去哪：inject = 一个 Rex tab，stream = 桥内队列
CREATE TABLE bindings (
  profile    TEXT NOT NULL DEFAULT 'rex',
  chat_id    TEXT NOT NULL,
  mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
  block_id   TEXT,                      -- inject 必填，stream 为 NULL
  session_id TEXT,
  path       TEXT NOT NULL DEFAULT '',  -- 工作区（git 根），只用于显示
  label      TEXT,
  bound_at   INTEGER NOT NULL,
  PRIMARY KEY (profile, chat_id)
);
-- 本机全局设置：monitor = on|off（本地轮次结束是否也发 Done）；home:<profile>:<block> → chat_id（主渠道）
CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE INDEX idx_bindings_block ON bindings(block_id) WHERE block_id IS NOT NULL;
-- rex-lark bind 生成、同一 profile 的机器人收到 bind <code> 时兑换的一次性码
CREATE TABLE pending_binds (
  code       TEXT PRIMARY KEY,
  profile    TEXT NOT NULL DEFAULT 'rex',
  mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
  block_id   TEXT,                      -- stream 码为 NULL
  session_id TEXT,
  path       TEXT NOT NULL DEFAULT '',
  label      TEXT,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE block_state (
  block_id         TEXT PRIMARY KEY,
  session_id       TEXT NOT NULL,
  last_state       TEXT,
  last_status_at   TEXT,
  last_notified_at TEXT,
  updated_at       INTEGER NOT NULL
);
```

schema 版本记在 `PRAGMA user_version`（现为 3），每步迁移一个事务，链式执行（v1 → v2 → v3）：v1 → v2 重建 `bindings` / `pending_binds` 并给每行写 `profile = 'rex'`；v2 → v3 再重建一次，加 `mode`（存量行全是 `inject`），`block_id` / `session_id` 改为可空；其他表不动。比本版本新的库直接拒绝打开。迁移前先备份 `state.db`。

`~/.config/rex-lark/config.json`（非敏感项）：
```json
{
  "hostLabel": "mac-mini",
  "domain": "feishu",
  "notifyStates": ["blocked", "done"],
  "doneSuppressAfterReplyMs": 60000,
  "remoteTurnWindowMs": 60000,
  "inboxMaxBytes": 209715200,
  "monitorBroadcast": true,
  "monitorAwayText": "【rex-lark 系统提示】用户已离开（monitor on），无需回复这条。之后每轮结束用 rex-lark reply 把结果摘要发到本群；需要用户决定的事也发飞书。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要。",
  "notifyBlockClosed": true,
  "inboundPrefix": "【rex-lark 飞书投递】",
  "inboundTemplate": "{prefix}（默认用 rex-lark reply 回复）{text}",
  "rexBin": null,
  "debounceMs": 800,
  "blockedHoldMs": 30000,
  "tailLines": 30,
  "maxLines": 40,
  "maxChars": 1200
}
```
- 默认 profile `rex` 的凭据只走环境变量 `LARK_APP_ID` / `LARK_APP_SECRET`；`init` 结束时打印 export 行，不落盘。其他 profile 的凭据在 `~/.config/rex-lark/profiles.json`（600，`{ "profiles": { <名字>: { appId, appSecret } } }`），由 `rex-lark profile add` 写入，不进 plist、不进仓库、不打印；tenant token 按 profile 分桶缓存（`lark-rest.ts` 每个 profile 一个实例）。
- 状态库 `~/.config/rex-lark/state.db`；Unix socket `~/.config/rex-lark/bridge.sock`。

---

## 7. CLI

| 命令 | 作用 |
| --- | --- |
| `rex-lark init` | `registerLarkApp` 扫码建本机 bot（二维码 + 链接）→ 打印 export 行 → 写非敏感 config |
| `rex-lark bind [--block <id>] [--ttl <分钟>]` | 在目标终端里运行，打印一次性 bind id |
| `rex-lark start [--dry-run]` | 启动 bridge（含 Unix socket）；`--dry-run` 用 console transport |
| `rex-lark monitor [on\|off]` | 本机全局：本地发起的轮次结束是否也发 ✅ Done；不带参数显示状态 |
| `rex-lark status` | bridge 存活、绑定（含 monitor 状态）、待确认 bind id、rex 路径、凭据是否就位，以及每个绑定终端的**现状**（7501 的 app 或前台进程名 · 状态，或"终端已关闭"） |
| `rex-lark bindings ls \| rm <chat_id> \| add --block <id> --chat <chat_id>` | 不经飞书直接管理绑定（dry-run / 测试）；`ls` 每行带终端现状（agent · 状态） |
| `rex-lark send --block <id> [--session <id>] "<text>"` | 与入站相同的 RexTerminal 注入配方（含归属校验），不经 bridge、不计轮次归属，本地调试 |
| `rex-lark reply "<text>"` / `notify "<text>"` | agent 用：发回本终端绑定的群 |
| `rex-lark launchd install \| uninstall \| restart \| status` | 装成 launchd 用户代理（`~/Library/LaunchAgents/rex-lark-bridge.plist`，登录即起、崩溃拉起）；密钥写 `~/.config/rex-lark/env.sh`（600）由 wrapper source；日志 `~/.config/rex-lark/launchd.log`（放在 700 目录里：launchd 在进程 umask 生效前就创建日志文件，放 `~/Library/Logs` 会是 644）；`status` 经 socket `GET /v1/status` 看 bridge 活没活 |

使用顺序：`init`（每机一次）→ 飞书客户端建群并拉入 bot → `start`（或 `launchd install`）→ 目标终端里 `rex-lark bind` → 群里 `bind <id>`。`rex-lark status` 第一行是 bridge 存活状态（socket 健康检查），之后才是绑定、bind id、rex 路径、凭据。

---

## 8. 可靠性与安全

- watcher 断线：1s → 2s → 5s 退避重启；每次重连后对绑定终端对账（§5.1 第 2 步），bridge 不在线期间发生的 blocked 不会丢。
- 只有被绑定终端会出卡、只会注入被绑定终端；绑定以群为主键，一群永远只有一个目标。
- 注入不需要 `@bot`（群与终端 1:1，通道层已关 requireMention）；先判命令；存活 + 归属校验；单行化；`【rex-lark 飞书投递】` 前缀；按终端串行；没有任何按钮。
- Chat SDK `concurrency` 设为 `"concurrent"`：默认 `"drop"` 会在上一条还在处理时把下一条回复直接丢掉。
- 卡片里桥接器自己拼的文本经 `escapeLarkMarkdown`（HTML 实体 `&#95;` 形式——飞书卡片 Markdown 认实体、不认反斜杠转义）；agent `reply` 的文本原样透传；代码块内不转义。
- 密钥不写文件、不打日志；进程 `umask 077`，配置目录 700、`state.db`（含未过期 bind 码）600、socket 700（来自 umask）。
- 飞书侧输入不可信：命令先于绑定检查解析，但未绑定的会话只响应 `bind`/`help`，`status`/`unbind`/`monitor` 只响应该群已绑定的会话；聊天里的 `status` **只显示本群绑定与待确认 bind 的个数**（码、其它群的拓扑只有本机 `rex-lark status` 显示）；blocked 卡发出前把屏幕 tail 与 msg 里残留的活 bind 码打码（`redactCodes`）；无效 bind 的回显经 markdown 转义；`unbind` 同时丢弃该终端在途的通知队列；注入文字剥掉 C0/C1 控制字符，换行与 TAB 折成空格；附件扩展名只留字母数字；每条消息最多 10 个附件、单个 ≤ 20 MiB；socket 请求体 ≤ 64 KiB（`/v1/send` 与 `/v1/monitor` 同一上限）；`rex events` 按行计长、超过 1 MiB 的整行丢弃（含换行晚到/同 chunk 到达的情况，见 `createLineSplitter`），其 stderr 不 pipe（没人读，满管会静默卡死事件流）；附件按流读取、到上限即停；inbox 保留 7 天、总量 ≤ `inboxMaxBytes`（默认 200 MiB，超了从最旧的删），新附件到达时（下载前后）和每天本地 03:00（`scheduleDaily`）各清一次；`startLocalServer` 自己探测 socket：有响应或探测超时都拒绝启动且不动 socket 文件（`--dry-run` 也不例外），只有无文件/残留 socket 才替换（防多实例）。
- 2026-11-29 架构与安全复核：补上上列的码打码、未绑定会话命令门控、socket 探测守卫、`/v1/monitor` 上限、launchd 日志路径、stderr 不 pipe；两轮 Devin 审计的不变量其余逐条仍在。
- 2026-11 Devin 安全审计（`~/security-audit-skill/rex-lark-bridge/run-1/`）：0 确认漏洞、10 条待验证线索，以上为其中已修的部分；未修并接受的：注入前 owner 检查的 TOCTOU、同用户本机进程可经 socket 代发卡片（单用户机上无边界）、解绑瞬间已排队的消息仍会注入。

---

## 9. 测试

- `bun test`：`rex-events`（真实事件样本解包）、`capture-clean`、`commands`（命令解析、bind 码、入站规范化）、`turn`（Done 门控，假时钟）、`rex-terminal`（注入）、`status`、`inbox`、`lark-resources`、`lark-upload`、`notify-queue`（替换 / 取消 / removed / drop）、`bridge`（绑定过滤、防抖、对账去重、关闭解绑、入站模板与归属校验、bind id 兑换与过期、`sendFromAgent`）、`local-server`。
- `tsc --noEmit`。
- 真机 dry-run（A2）：`rex-lark bindings add --block <探针> --chat dry-run` 后 `start --dry-run`，探针 `printf '\033]7501;state=blocked:kind=question:app=probe:msg=<base64>\007'`。
- 注入：探针窗格跑 `cat`，`rex-lark send --block <id> "hello"` 后 `capture` 能看到 hello。
- 飞书端到端（A3 / A4）：按第 7 节步骤验收。

---

## 10. 分阶段

- **P1**：本文全部（bind id、平铺、reply/notify、不 @、图片/文件、launchd）。
- **P2**：Hook 直推；`[刷新屏幕]` 只读按钮（需后台订阅 `card.action.trigger`）；密钥改放 Keychain。
- **P3**：DM 控制面。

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
- `onNewMention` 只对未订阅线程里的 @ 触发；bridge 从不 `subscribe()`，所以每条 `@` 都走 `onNewMention`（这也是不用线程的原因之一：订阅状态只在内存，重启要重订阅）。
- 出站 reaction 走 `transport.react(chatId, messageId, "OK")`；adapter 只按 message id 记反应，chat id 不参与。
- JSX：`chat/jsx-runtime`；`<Card title=…><Text/>…</Card>` 渲染为卡片 JSON 2.0。
- 底层 `@larksuite/channel` 对群消息默认 `requireMention: true`，不 @ 的消息在 adapter 内部就被拒掉（`no_mention`）；adapter 公开配置没有开关，只能走 `channelFactory`（`@internal`）注入 `policy.requireMention: false`。Chat SDK 的 `onNewMessage(handler)` 不带 pattern 时接住未订阅线程里所有非 @ 消息。
- `registerApp` 固定走 `accounts.feishu.cn`（本机 lark-cli 配置的 brand 是 `feishu`，匹配）；若以后用 Lark 品牌，adapter 需要 `domain: "lark"`，因此 `domain` 进 config。
- 飞书 `POST /im/v1/chats` 只能建普通群 → 群由用户在客户端手建并拉入 bot。
