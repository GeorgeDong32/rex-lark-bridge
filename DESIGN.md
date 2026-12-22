# rex-lark-bridge 技术方案（v3）

> 定位：一个 Go 二进制、一个进程，把你**绑定的那个 Rex 终端 tab** 里 agent 的 `blocked` 状态推到对应飞书群；群里的文字进入该 tab，agent 的回答发回群里。一机一进程，一个身份档里一个群对应一个终端。
>
> 这份文档只写代码里看不出来的东西：为什么这样设计、手动验收怎么做、哪些外部事实是实现的依据。schema、默认配置、命令行以 `internal/db`、`internal/config`、`rex-lark --help` 为准，测试以各包的 `_test.go` 为准。

## 1. 目标与边界

### 目标（按优先级）

1. **绑定即准入、一个身份档里一群一终端**：在目标终端里 `rex-lark bind` 拿到一次性 bind id，群里对该身份的机器人发 `bind <id>` 完成；之后只有这个终端的状态会发到这个群，其余终端完全静默。同一个群可以在两个身份档各绑一个终端。
2. **状态通知**：被绑定终端进入 `blocked` 并持续一阵后群里收到一张卡片（标题、`record.msg`、截屏尾部）；一轮正常结束（`done`）发一行 `✅ Done`——飞书发起的轮次必发，本地发起的轮次仅本机 `monitor on` 时发；`error` 可配。
3. **手机 → 终端**：群里任意一条消息（不需要 @）注入被绑定终端，文字带 `【rex-lark 飞书投递】` 来源模板，成功后贴 OK 反应（agent 回复后撤掉）。
4. **终端 → 手机**：agent 用 `rex-lark reply` 把回答发回该群（经本机 Unix socket 交给 bridge）。
5. **一机一 bot 为默认，多身份可选**：默认身份 `rex` 用 `rex-lark init` 扫码创建的飞书应用；其他 profile 各有自己的飞书应用，bridge 为每个 profile 开一条 websocket。飞书入站走官方长连接（`oapi-sdk-go` 的 `ws`），出站走自带的 REST adapter；`internal/lark` 的测试用一个假飞书和一份 golden（1.x Bun 实现的行为，`test/fixtures/lark-golden.json`）守住这条边界；所有 Rex 操作经 `rex` CLI。
6. **可单测、可 dry-run**：纯函数与编排有 `go test`；`start --dry-run` 不连飞书也能跑通出站流水线。

### 手动验收（代码测不到的部分）

- **dry-run**：`rex-lark bindings add --block <探针> --chat dry-run` 后 `start --dry-run`，探针报 `printf '\033]7501;state=blocked:kind=question:app=probe:msg=<base64>\007'` → stdout 出一张完整卡片（标题 / 副标题 / 截屏尾部）；`done` 默认不出卡；窗格关闭出"终端已退出"并解绑。
- **注入**：探针窗格跑 `cat`，`rex-lark send --block <id> "hello"` 后 `capture` 能看到 hello。
- **真机**：`rex-lark bind` → 群里 `bind <id>` → 被绑定终端 blocked → 群里出一张顶层 `⛔ blocked` 卡片；群里发一句文字 → 落入该终端并贴 OK 反应；`rex-lark reply` → 群里出一张无标题卡；未绑定终端报状态 → 无任何消息。
- **重启**：bridge 重启后群里发文字仍能注入；重启期间新进入 blocked 的终端会补推一张卡（对账）。

### 边界

| 做                                                               | 不做                               |
| ---------------------------------------------------------------- | ---------------------------------- |
| 出站：`blocked` 卡片（`error` / `done` 可配）+ 截屏尾部          | 审批按钮等任何卡片交互回调         |
| 入站：群里任意文字（不需要 @）→ 被绑定终端                       | 按 cwd 自动路由、兜底群、DM 控制面 |
| 出站：agent `rex-lark reply` / `notify` → 该群                   | 飞书原生 API（建群、拉人、列群）   |
| 绑定：`rex-lark bind` + `bind <id>`、`unbind`、`status`、`home`  | 跨机中心、多机负载均衡             |
| 一机一 bot，bot 待在多个群，一群一终端                           | Hook 直推、LLM 摘要                |
| 入站图片 / 文件下载到本机后把路径注入                            | 多群广播、按人过滤                 |
| `stream` 投递方式：不在终端里跑的进程经 `rex-lark listen` 收消息 | 多个监听者                         |

## 2. 核心概念

- **profile（身份）**：一个飞书应用 = 一个 bot。`rex` 是默认身份，凭据走 `LARK_APP_ID` / `LARK_APP_SECRET` 环境变量；其他 profile 的凭据由 `rex-lark profile add` 拷进 `~/.config/rex-lark/profiles.json`。**身份是绑定的属性，不是每条消息的选择**：消息到达哪个 bot 就只路由给该 profile 档下的绑定；出站按发起终端的绑定选 profile，`rex-lark reply` 不需要新参数。
- **渠道（channel）/ 主渠道（home）**：同一终端在同一 profile 下可绑多个会话，每个会话是一个渠道；主渠道是终端的属性。出站不带 `--to` 时 `reply` 回到该终端最近一条入站消息所在的渠道，`notify` 与状态卡发主渠道；渠道名只用于显示——群名会重复会改，寻址只认 id；多渠道且无主渠道时 reply / notify 拒绝并列出渠道，状态卡发最新绑定的渠道并记日志。
- **终端（block）**：Rex 的一个 tab，事件里带 `session_id`；`REX_BLOCK` 环境变量在每个 tab 里自动存在。
- **绑定（binding）与投递方式（mode）**：`inject` 指向一个 Rex tab（入站敲进终端）；`stream` 不指向任何终端（入站进桥内队列，由跑 `rex-lark listen` 的进程读取）。不变量由 `db.Store.Bind` 独家执行并有测试：同一 profile 下一个群恰好一个绑定，再 bind 就是切换；跨模式切换要先 `unbind`；一个终端只能属于一个 profile。**绑定即准入**：只有被绑定终端的状态会发卡、只有被绑定终端会收到注入；stream 绑定没有状态卡、blocked、Done 和 monitor。
- **bind id**：`rex-lark bind` 在目标终端里生成的一次性码，群里 `bind <id>` 兑换成绑定——发起 bind 的终端就是被绑定的终端，所以不需要按目录猜；`--mode stream` 的码在任何目录都能跑，兑换成 stream 绑定，不涉及终端。
- **监听者（listener）**：一个 stream 绑定同一时刻只允许一个 `listen` 连接。监听者不在线时入站在桥内缓存，上线先补发再实时；客户端断开靠 HTTP 请求的 context 被取消来感知。协议是 Unix socket 上的长连接，一行一个 JSON（`hello` / `message` / `end`）；`listen` 只在 `end` 的原因是 `unbind` 时退出。撑过 10 秒的流断了立刻重连，10 秒内就断的按 1 s→30 s 退避再连，等待可被 Ctrl-C 打断。
- **卡片平铺**：状态卡片、`notify`、终端退出通知是群里的顶层消息；`reply` 与命令确认、"注入失败"作为对你那条消息的回复贴在下面。

## 3. 架构

```
rex events --all ──► internal/rex ──► bridge ──► transport ──► 飞书
                      (拉起/解包)     (绑定过滤/防抖)  (lark | console)
rex-lark bind ◄─ pending_binds ◄─ bridge ◄─ bind <id>
rex-lark reply/notify ──(unix sock)──► LocalServer ──► bridge ──► transport
群文字（不用 @）──► transport ──► bridge ──► rex.Terminal ──► rex send（被绑定终端）
rex-lark listen ◄──(unix sock, ndjson)── LocalServer ◄── bridge ◄── stream 绑定的入站
```

| 文件                                                                                                                   | 职责                                                                                                                                                                                                                                                                                                                                    |
| ---------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `cmd/rex-lark/main.go`、`internal/cli/cli.go`                                                                          | 入口与子命令的参数解析、组装依赖和打印；`start` 自己不做事，交给 `bridge.StartBridge`                                                                                                                                                                                                                                                   |
| `internal/cli/launchd.go`、`internal/cli/listen.go`                                                                    | `env.sh` / `launchd.sh` / plist 的生成与 `launchctl` 调用；stream 绑定接收端的 CLI 一侧：重连与退避，`listen` 的退出码 0 / 2 / 3                                                                                                                                                                                                        |
| `internal/config/config.go`、`internal/profiles/profiles.go`                                                           | `~/.config/rex-lark/config.json` 读写、默认值、校验；凭据只从 env 读。`rex` 之外的身份：名字与各自的凭据（`profiles.json`，600）                                                                                                                                                                                                        |
| `internal/db/db.go`                                                                                                    | 状态库 `state.db`（纯 Go 的 SQLite）：建表与迁移链；`Store.Bind` 是绑定产生的唯一入口；pending_binds / block_state / settings / outbox 的读写                                                                                                                                                                                           |
| `internal/bridge/protocol.go`、`server.go`、`client.go`                                                                | 本地 socket 的路由与请求/响应类型（`SendRequest` 是互斥的判别联合，`ParseSendRequest` 是唯一检查请求形状的地方）；Unix socket server（`GET /v1/status`、`POST /v1/send`、`POST /v1/monitor`、`GET /v1/inbound`（流）、`POST /v1/unbind`），启动前探测 socket 防多实例；CLI 一侧的 client                                                |
| `internal/bridge/serve.go`                                                                                             | `StartBridge`（`rex-lark start`，前台与 launchd 共用）与 `Serve`：装配身份与 transport，起 bridge 和 socket server；`Served` 等信号或看门狗的退出码直到停                                                                                                                                                                               |
| `internal/bridge/bridge.go`、`turn.go`、`notifyqueue.go`、`stream.go`                                                  | 编排：事件 → 绑定过滤 → 队列 → 轮次判决 → 渲染 → 发送；入站 → 命令或经 `rex.Terminal` 注入；agent 消息；monitor 开关与广播；stream 监听者。轮次规则只在 `turn.go`；防抖（同一终端的新状态替换待发的旧状态，`working` 取消待发的 blocked，blocked 要持续一阵才发）与 stream 绑定的注册表（监听者槽位、离线缓存、帧编码）各在自己的文件里 |
| `internal/bridge/bind.go`、`channels.go`、`inbox.go`、`status.go`、`cards.go`、`text.go`、`console.go`、`transport.go` | bind 码、渠道寻址与群名、附件目录、status 输出、卡片渲染与 `EscapeLarkMarkdown`；`Console` 是 dry-run 的 transport；`Transport` 是飞书与 dry-run 两种 transport 共同满足的接口                                                                                                                                                          |
| `internal/rex/rex.go`、`terminal.go`、`capture.go`                                                                     | `rex` CLI 的唯一执行点：调用、`rex events --all --json` 的拉起、重连与解包、对账；注入配方、存活与归属校验、工作区判定；截屏尾部的 ANSI 清洗                                                                                                                                                                                            |
| `internal/lark/transport.go`、`events.go`、`rest.go`、`upload.go`、`resources.go`、`jsonx.go`、`emoji_gen.go`          | 飞书 transport：长连接与 REST 的装配、入站去重，事件到消息的转换，REST（唯一出口，按 profile 缓存 tenant token、重试、超时），上传，附件下载，JSON 与 JS 数字格式，表情枚举                                                                                                                                                             |
| `internal/jstext/jstext.go`                                                                                            | JavaScript 的 `\s` 与 `trim` 的字符集：文字处理得和 1.x 一样                                                                                                                                                                                                                                                                            |
| `assets.go`、`skill/SKILL.md`                                                                                          | 编进二进制的 agent skill（仓库里只有这一份）：前缀的含义、状态卡自动、绑定/离开/汇报怎么做；flag 以 `--help` 为准                                                                                                                                                                                                                       |

## 4. 为什么这样设计

**出站**

- 只看被绑定终端：事件里的 `block_id` 查不到绑定就直接忽略。
- 对账：`rex events` 不回放历史，所以启动时和每次重连后对每个绑定终端查一次 `program_status`，合成 `reason: "resync"` 事件；对账来的 `done` 永不通知（重启不该刷 Done），`blocked` 照常。`updated_at` 不晚于该终端最近一次已通知的记录就跳过，对账与实时流重叠时靠它。
- blocked 要持续 `blockedHoldMs` 才发：pi 把扩展弹出的选择菜单（`ctx.ui.select` 等）也报成 `blocked`，用户随手开合的菜单不该出卡。`working` 取消待发的 blocked——问题已被回答；`program_status_removed` 只取消 blocked，`done` / `error` 按协议在进程退出后存活，照发。
- Done 按轮次来源门控（`turn.go`）：进入 `working` 时若紧跟在一次飞书注入之后记为 remote，一定发——人在手机上；否则 local，只有本机 `monitor on` 才发——在机器前面干活时不刷 Done，离开时一键全开、回来一键全关。agent 刚 `reply` / `notify` 过的轮次不再叠 Done。`monitor on` 还向本机每个绑定终端注入一行系统提示：空闲的 agent 会跑一轮短确认（它的 Done 被静默），正在干活的终端把那行排队、保留自己的 Done。
- `block_closed`：群里顶层发"👋 终端已退出，绑定已解除"，删状态行和绑定。

**绑定**

- 本群已有另一模式的绑定则拒绝（先 unbind）；发起 bind 的终端已经退出则作废码并提示重来，群里原有的绑定不动；终端已绑在别的 profile 则拒绝（一个终端一个身份）。
- `rex-lark bindings add` 与聊天里的 `bind` 走同一个 `Store.Bind`。核对 bind 码、建绑定、作废码都在同一个写事务里完成，并发兑换只会成功一次。

**入站**

- 启动时等 socket 就绪并拿到各身份的 bot ID 后才处理入站消息。这之前到的消息先短暂挂起，挂不住就直接报错让飞书重投，不进去重表。
- 不需要 @：群与终端一一对应，群里每句话都该进终端；单聊同样可以 bind。前提是应用有 `im:message.group_msg`（「获取群组中所有消息」）：扫码建的应用不自带它，没开通时只有 @ 消息会推过来。
- 第一个词是命令（`bind` / `unbind` / `status` / `monitor` / `home` / `help`）就不注入；未绑定的会话只响应 `bind` / `help`。@ 了本桥另一个身份 bot 的消息（按 mention 的 open_id 判断，从不按名字）不投递、只记日志。
- 注入模板把提示放在用户文字**前面**且写成"默认"：用户在文字里明确要求"在终端回复"时不会被盖掉，没装 skill 的 agent 也知道该用 `rex-lark reply` 回。
- 存活与归属校验：`inspectBlock` 不存在 → 回"注入失败：终端已退出"并解绑；`block call process` 的前台 pid ≠ 7501 根记录的 `owner.pid` → 回"注入失败：agent 已退出，未注入"——否则文字 + Enter 会落进 shell 被当命令执行。
- 注入按终端串行，并验证提交：优先用 `rex send --submit` 一次原子写入粘贴文字与回车（老版本 `rex` 不认 `--submit` 时自动记住并回退到 `rex send` + 等 `submitDelayMs` + `send-key enter`）；提交之后要在事件流或截屏上看到提交证据，没有就等 `submitDelayMs` 补一次 `send-key enter`，仍没有则照实回复。提交证据先听事件流：提交后该终端的根状态一变就算提交，不再调 `rex`；事件流沉默才兜底轮询（先 `programStatus`，状态没动再 `capture`）。OK 反应只表示"已送进终端"，agent `rex-lark reply` 引用回复该消息后撤掉——留着就是"收到了还没答"。
- stream 绑定不敲终端：附件下载后打包成一帧 `message`（文本保留换行，只剥 @ 与控制字符）推给监听者，没有监听者只缓存。

**agent → 飞书**

- `reply` / `notify` 经 Unix socket 交给正在跑的 bridge，从不自己开数据库；寻址二选一：终端（`REX_BLOCK`，可带 `--to` 渠道）或 stream 绑定的会话（`--chat`，身份按绑定，没有 `--to`）。桥的拒绝是结构化的应答，CLI 原样打印原因，不报成"bridge 未运行"。

**可靠性与安全**（不变量由测试钉住，这里只记策略）

- watcher 断线按退避重连（1 s → 2 s → 5 s），每次重连后对账，bridge 不在线期间发生的 blocked 不会丢。
- blocked / error 卡发不出去（REST 自己的重试之后仍失败）时进 `outbox` 表（schema v4），每 15 秒一轮补发，半小时后放弃并记日志。Done 卡不补。解绑或换绑时顺手清掉该会话的待发卡片，补发前再核对一次绑定，防止旧截屏发给新群或已解绑的群。终端名记 10 分钟（`TabLabelTTLMS`），终端关闭即忘。
- 看门狗每 60 秒看一次：时钟跳过 2 分钟按休眠唤醒对账；默认 profile 的飞书连接连续 3 次未就绪，或所有上报状态的连接都未就绪，bridge 以退出码 1 退出，由 launchd 拉起。次要 profile 单独断连不算，与启动时「次要 profile 连不上照常服务」一致；第 3 次之后每 15 次检查才记一行日志。
- 飞书侧输入不可信：命令先于绑定检查解析；聊天里的 `status` 只显示本群绑定与待确认 bind 的个数；blocked 卡发出前把屏幕尾部与 msg 里残留的活 bind 码打码；注入文字剥掉控制字符；附件名与扩展名不由飞书决定，有条数与大小上限（没报 Content-Length 的响应经 `io.LimitReader(resp.Body, MaxResourceBytes+1)` 边落盘边截断，到上限即停）；socket 请求体有上限；`monitor` 广播有上限。密钥不写文件、不打日志；进程 `umask 077`，配置目录、`state.db`（含未过期 bind 码）、socket、附件仅本用户可读写。
- 桥自己拼的卡片文本经 `EscapeLarkMarkdown`（飞书卡片 Markdown 认 HTML 实体、不认反斜杠转义）；agent `reply` 的文本原样透传。
- 接受的风险：注入前 owner 检查的 TOCTOU；同用户本机进程可经 socket 代发卡片（单用户机上无边界）；解绑瞬间已排队的消息仍会注入。（2026-11 两轮源码审计，0 确认漏洞。）

**数据与凭据**

- schema 版本记在 `PRAGMA user_version`，每步迁移一个事务、链式执行；比本版本新的库直接拒绝打开。**迁移前先备份 `state.db`**：桥是生产设施，任何 agent 的 `rex-lark status` 都会触发迁移。
- 默认 profile 的凭据只走环境变量，`init` 结束时打印 export 行、不落盘；其他 profile 的凭据在 `profiles.json`（600），不进 plist、不进仓库、不打印。

## 5. 已核实事实（实现依据）

### Rex（1.0.2-preview.2，本机实测；0.1.0-preview.23 兼容）

- `rex events --all --json` 输出 NDJSON；终端事件双层包裹：`{"type":"session_event","payload":{"session_id","event":{"type":"block_event","payload":{"block_id","creator_name","name","payload"}}}}`。
- `program_status_changed.payload = { id, record: { state, kind?, app?, effective_app?, msg?, updated_at, owner }, reason }`，`msg` 已 base64 解码；只认 `payload.id === ""` 的根记录。`program_status_removed.payload = { ids[], reason }`。
- 7501 报告格式 `OSC 7501 ; state=blocked:kind=permission:app=x:msg=<base64> ST`（key=value 对）；裸 `7501;working` 被 Rex 静默丢弃。Rex 自己不推断状态：没有 7501 报告就没有状态记录。
- `rex block call -b <id> -s <session> process` → `{ foreground: { cwd, pid, name, … } | null, child, ancestors[] }`；`… program_status` → `{ records[] }`。短 id 可直接作 `-b`，`block:<短 id>` 不行。
- `rex block inspect <id> -s <session> --json` → `{ session_id, block: { block_id, label, … } }`，**不含 cwd**。
- `rex capture -b <id> -s <session> --trim --unwrap`；`rex send --submit -- <text>`（底层 `com.superlogical.terminal.input`）单次原子写入粘贴 + 回车，老版本 `rex` 无 `--submit`（stderr 报 `unknown flag: --submit`）时 `rex send` 只打字、回车单独 `send-key enter`；`rex ls --json` → `{ sessions: [{ session_id, label }] }`；`rex block ls --json` **必须带 `-s`**。
- 块内环境变量只有 `REX_BLOCK`、`REX_SERVER`、`REX_BIN_DIR`，没有 `REX_SESSION`；`rex` 不在 PATH。
- `rex -S <host> <command>` 在另一台机器的 Rex 上执行；`rex hosts` 列出可用主机。
- pi 1.8.0 的 `msg` 只含 session 名 / dialog 标题 / 错误首行；扩展经 `ctx.ui.select / confirm / input` 弹出的任何对话框都报 `blocked`（kind 默认 `question`，confirm 为 `permission`），内置的 `/model` 选择器不报；pi-subagents 报子记录 `id: "subagents/…"`。devin 遇到连接错误停在 "send a message to continue retrying" 时报 `error`。
- 飞书长连接是集群随机分发、不广播 → 一机必须独立 `APP_ID`。

### Go 1.26 / net/http（实测）

- `io.Pipe` 是同步的：写端写多少、读端才读多少。流式上传的 body 由一个 goroutine 写进 pipe，Feishu 读多快文件就读多快；body 每次重试都重建（否则换 token 重发时文件已在末尾），multipart writer 必须显式 `Close` 才有结束边界。请求头不等 body 的第一个字节：到写 body 时才发现文件打不开，上传请求已经出去了，所以文件要在发请求之前打开。
- `http.Server.Close` 立刻断开所有连接，正在写的流式应答会被截断（监听者的 `end` 帧就是这样丢的）；`Shutdown` 等活跃请求返回，要带超时，之后再 `Close`。
- handler 返回时它的请求 context 就被取消：在 handler 里起的后台工作要用自己的 context（`context.WithoutCancel`）。
- 响应体读到 EOF，连接在那一刻就回连接池，不调 `Close` 也能复用；没读完就 `Close` 才需要真正的 Close 把连接放掉——包装响应体的 Reader 必须把 Close 传给被包装的那个。
- 请求体超限（413）要先读完（至多 `BodyDrainBytes`）再拒绝，否则客户端看到的是 broken pipe 而不是 413。
- `http.Transport` 自带一层重试：复用中的连接被对端断开且请求可重放时，它会自己换连接重发；测自己的重试逻辑要关掉 keep-alive。
- JavaScript 的 `\s` 含 U+3000、U+00A0、U+FEFF 等，RE2 的 `\s` 只有 ASCII 空白：要和 1.x 一致就得用显式字符类（`internal/jstext`）。

### 飞书长连接（oapi-sdk-go v3.14.0，读源码核实）

- 握手：`POST {domain}/callback/ws/endpoint`，体 `{AppID, AppSecret}`，答 `{URL, ClientConfig{PingInterval, ReconnectCount, …}}`；URL 是明文 `ws://` / `wss://`。帧是 protobuf `pbbp2.Frame`（SeqID、LogID、service、method、headers、payload）：客户端每 PingInterval 秒发 ping（method 0，header `type: ping`），服务端回 pong；事件是 method 1、header `type: event`，按 `sum` / `seq` 分片合并后交给 dispatcher。
- 事件 payload 在 `OnP2MessageReceiveV1` 回调的 `event.EventReq.Body`（schema 2.0 的 `{ header, event }`）；1.x 的 SDK 把它拍平过（header 的字段与 event 的内容同级），`toInboundMessage` 两种形状都认。
- 同一 message_id 只投递一次（5000 条的有界集合）；sender open_id 等于 bot open_id 的消息丢弃。mention 的替换规则（bot 的占位符连同两侧各一个空白换成空格、`@_all` 不进 mentions 列表）、富文本到 markdown 的每种元素、各类消息的占位符，都在 `internal/lark/events.go`；正文带 `@_all` 的消息照常投递。
- 出站 wire：顶层 `POST /im/v1/messages?receive_id_type=chat_id`，回复 `POST /im/v1/messages/{id}/reply`；文字是 `post`（一个 `md` 元素），卡片是 `interactive` + 卡片 JSON 2.0（无正文时退化成一行 `*标题*` 的文字）；移除 reaction 先 `GET …/reactions?reaction_type=…` 找 `operator_type: "app"` 的那条再 DELETE。`emoji_type` 必须在飞书的枚举里（`emoji_gen.go`），否则本地拒绝。
- `ClientConfig` 里的时间都是**秒**（`PingInterval`、`ReconnectInterval`、`ReconnectNonce`；假飞书照此填，填成毫秒会让重连等上几十秒，`PingInterval` 为 0 则 SDK 空转）。断开后 SDK 自己重连：`WithOnReconnecting` → `WithOnReconnected`，`ReconnectNonce` ≤ 0 时重连不再等待。`WithOnError` 既报每一次重连失败也报放弃，分不开；而首连失败时 `Start` 会一直重试下去，所以 bridge 把就绪之前的错误当作启动失败并取消。`Client.Close` 在 run 的 context 取消之后是空操作：停掉一条连接靠的是取消它的 context。bridge 的看门狗每 60 秒看一次：时钟跳过 2 分钟按休眠唤醒处理，对账绑定终端；默认 profile 的连接（或全部连接）连续 3 次未就绪就以退出码 1 退出，交给 launchd 拉起，次要 profile 单独断连不算。`rex-lark status` 的「连接：」一行是它看到的：每条飞书连接、Rex 事件流、内存。

- `rex-lark init` 的扫码流程是 `oapi-sdk-go` 的 `registration.RegisterApp`，固定走 `accounts.feishu.cn`（扫码的租户是 Lark 品牌时它自己换到 `accounts.larksuite.com`）；若以后用 Lark 品牌，长连接和 REST 都要 `domain: "lark"`，因此 `domain` 进 config。
- 飞书 `POST /im/v1/chats` 只能建普通群 → 群由用户在客户端手建并拉入 bot。

## 6. 分阶段

- **P1**：本文全部（bind id、平铺、reply/notify、不 @、图片/文件、launchd、多身份、渠道、stream）。
- **P2**：Hook 直推；`[刷新屏幕]` 只读按钮（需后台订阅 `card.action.trigger`）；密钥改放 Keychain。
- **P3**：DM 控制面。
