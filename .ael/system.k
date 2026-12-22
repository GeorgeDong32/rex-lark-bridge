import ael
import ael.impl
import ael.ref

# ---------- 外部依赖 ----------

ael.Component("feishu_sdk") {
    external = True
    implements = [ref.interface("feishu_open_platform")]
    title = "飞书官方 SDK oapi-sdk-go"
    statement = "oapi-sdk-go 提供飞书长连接、事件分发和应用注册流程。"
    description = "仓库直接依赖的子包有 ws、event/dispatcher、core、service/im/v1 和 scene/registration。"
}

impl.Bind(ref.component("feishu_sdk")) {
    packages = ["github.com/larksuite/oapi-sdk-go/v3"]
}

ael.Component("sqlite_driver") {
    external = True
    title = "SQLite 驱动 modernc.org/sqlite"
    statement = "modernc.org/sqlite 是纯 Go 实现，bridge 因此不需要 C 工具链即可构建。"
    description = "只有 internal/db 打开数据库，其他包不直接依赖该驱动。"
}

impl.Bind(ref.component("sqlite_driver")) {
    packages = ["modernc.org/sqlite"]
}

ael.Component("qrterminal") {
    external = True
    title = "终端二维码库 qrterminal"
    statement = "qrterminal 在终端里渲染 rex-lark init 的扫码链接。"
    description = "GenerateHalfBlock 直接写 stdout，不产生图片文件。"
}

impl.Bind(ref.component("qrterminal")) {
    packages = ["github.com/mdp/qrterminal/v3"]
}

# ---------- 顶层父组件 ----------

ael.Component("bridge") {
    runtime = "常驻进程；每个 profile 一条飞书长连接"
    preserves = [ref.invariant("one_bridge_per_socket")]
    satisfies = [ref.requirement("one_machine_many_identities"), ref.requirement("compatible_with_1x")]
    forbids = [
        ael.Forbid(ref.component("cli")) { reason = "CLI 经 socket 和少数导出函数使用 bridge，bridge 不 import 它。" }
        ael.Forbid(ref.component("feishu_sdk")) { per = [ref.decision("feishu_sdk_enters_by_two_doors")] reason = "运行期的飞书调用只在 internal/lark。" }
        ael.Forbid(ref.component("sqlite_driver")) { reason = "驱动只在 internal/db，bridge 经 internal/db 的 Store 访问 state.db。" }
    ]
    title = "bridge 进程 internal/bridge"
    statement = "internal/bridge 是常驻的 bridge 进程：决定哪些话进哪个终端、哪些状态发到哪个会话，并运行本机 socket。"
    description = "18 个文件按真实的文件级依赖分四层：bridge_kernel 是所有文件共用的端口、文本规则和计时；bridge_outbound 把终端状态变成卡片；bridge_core 是 Bridge 对象本身，管事件泵、入站路由、绑定、stream 和 send；bridge_server 负责装配、退出码和本机 socket 的两端。上层文件引用下层文件，没有反向引用。"
}

ael.Component("lark") {
    runtime = "同一个二进制里的包；由 bridge 装配"
    preserves = [ref.invariant("small_resident_heap")]
    satisfies = [ref.requirement("compatible_with_1x")]
    forbids = [
        ael.Forbid(ref.component("cli")) { reason = "CLI 只调用 internal/lark 的少数导出函数，lark 不 import 它。" }
        ael.Forbid(ref.component("bridge")) { reason = "bridge 装配 lark；lark 不知道 bridge 的类型，只实现它的端口。" }
        ael.Forbid(ref.component("rex")) { reason = "跟 Rex 打交道是 bridge 的事。" }
        ael.Forbid(ref.component("db")) { reason = "lark 不读写 state.db。" }
        ael.Forbid(ref.component("sqlite_driver")) { reason = "驱动只在 internal/db。" }
    ]
    title = "飞书适配层 internal/lark"
    statement = "internal/lark 封装飞书长连接、事件到消息的转换、REST 调用、上传与附件下载。"
    description = "7 个文件分三层：lark_events 把飞书事件转成 InboundMessage 并定义卡片消息的形状；lark_rest 是唯一的 REST 出口，上传和下载都走流；lark_transport 的 Direct 维持一条长连接，实现 bridge 的 Transport 端口。rest.go 引用 events.go 的类型，transport.go 引用其余全部文件，所以只能这样分层。"
}

# ---------- 顶层叶子 ----------

ael.Component("entry") {
    runtime = "同一个二进制里的 main 包"
    uses = [ael.Use(ref.component("cli")) { purpose = "main 只调用 cli.Main" }]
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "入口只认命令行，不 import 任何一个工作包。" } for c in ["bridge", "lark", "rex", "db", "profiles", "config", "jstext", "assets", "feishu_sdk", "sqlite_driver", "qrterminal"]
    ]
    title = "入口包 cmd/rex-lark"
    statement = "cmd/rex-lark 设置进程级 umask，再把 cli.Main 的返回值作为进程退出码。"
    description = "只有两步：先 syscall.Umask(0077)，再 os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))。"
}

impl.Bind(ref.component("entry")) {
    owns = [impl.glob("cmd/**")]
}

ael.Component("cli") {
    runtime = "同一个二进制里的包；每个子命令是一次短命进程"
    consumes = [ref.interface("local_socket_v1"), ref.interface("state_db_v4"), ref.interface("rex_api"), ref.interface("feishu_open_platform")]
    preserves = [ref.invariant("files_owner_only"), ref.invariant("bind_code_redeems_once")]
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("processes_without_terminal"), ref.requirement("operations_are_observable"), ref.requirement("compatible_with_1x")]
    uses = [
        ael.Use(ref.component("bridge_server")) { purpose = "socket 的 Client、StatusResponse 的字段和 StartBridge" via = [ref.interface("local_socket_v1")] }
        ael.Use(ref.component("bridge_core")) { purpose = "rex-lark bind 调 RequestBind 与 RequestStreamBind；reply 读 SendResponse，listen 读 InboundFrame" }
        ael.Use(ref.component("bridge_outbound")) { purpose = "bridge 没在运行时 status 自己算：LocalStatus、LiveBindings、TracedCLI" }
        ael.Use(ref.component("db")) { purpose = "bind 和 bindings 直接读写 state.db" via = [ref.interface("state_db_v4")] }
        ael.Use(ref.component("rex")) { purpose = "定位 block 与 session、NewTerminal、ResolveRexBin" via = [ref.interface("rex_api")] }
        ael.Use(ref.component("lark_rest")) { purpose = "bridge 没在运行时 bindings 用 NewRest 查会话名" }
        ael.Use(ref.component("lark_transport")) { purpose = "status 打印 TransportHealth；ChatLabelFrom 解析会话名" }
        ael.Use(ref.component("config")) { purpose = "config.json、凭据与各路径" }
        ael.Use(ref.component("profiles")) { purpose = "profile ls、add、rm" }
        ael.Use(ref.component("jstext")) { purpose = "与 1.x 一致的 trim" }
        ael.Use(ref.component("assets")) { purpose = "skill install 写出内嵌的 SKILL.md" }
        ael.Use(ref.component("feishu_sdk")) { purpose = "init 的应用注册：扫码建应用" via = [ref.interface("feishu_open_platform")] }
        ael.Use(ref.component("qrterminal")) { purpose = "init 在终端里画二维码" }
    ]
    forbids = [
        ael.Forbid(ref.component("sqlite_driver")) { reason = "CLI 只经 internal/db 碰 state.db。" }
    ]
    title = "CLI 包 internal/cli"
    statement = "internal/cli 解析参数并打印结果；reply、notify 和 monitor 经本机 socket 交给运行中的 bridge。"
    description = "cli.go、launchd.go 和 listen.go 互相引用：子命令函数在各自文件里，output、flag 和 usage 在 cli.go，文件级是一个强连通分量，所以不拆。子命令有 init、skill install、bind、listen、start、status、monitor、bindings、profile、send、reply、notify、launchd。bind、bindings 和 bridge 没在运行时的 monitor 直接读写 state.db，其余只走 socket。"
}

impl.Bind(ref.component("cli")) {
    owns = [impl.glob("internal/cli/**")]
}

ael.Component("rex") {
    runtime = "同一个二进制里的包；以子进程调用 rex CLI"
    implements = [ref.interface("rex_api")]
    preserves = [ref.invariant("chat_text_is_untrusted"), ref.invariant("injection_serial_per_terminal"), ref.invariant("injection_skips_foreign_foreground")]
    satisfies = [ref.requirement("injection_is_safe")]
    uses = [ael.Use(ref.component("jstext")) { purpose = "空白字符集与 trim 与 1.x 一致" }]
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "rex 是叶子：唯一执行 rex 命令行的包，不 import 任何上层。" } for c in ["bridge", "cli", "lark", "db", "profiles", "config", "assets", "feishu_sdk", "sqlite_driver", "qrterminal"]
    ]
    title = "Rex CLI 适配层 internal/rex"
    statement = "internal/rex 是唯一执行 rex 命令行的包，负责事件流、注入配方和截屏。"
    description = "rex.go 启动 rex events 并在断线后重连；terminal.go 是注入配方；capture.go 清理截屏尾部。rex.go 和 terminal.go 互相引用：Watch 的事件类型与 Terminal 的提交确认，文件级是一个强连通分量，所以不拆。"
}

impl.Bind(ref.component("rex")) {
    owns = [impl.glob("internal/rex/**")]
}

ael.Component("db") {
    runtime = "同一个二进制里的包；bridge 与 CLI 两个进程都会打开它"
    implements = [ref.interface("state_db_v4")]
    preserves = [ref.invariant("schema_v4_stays_readable"), ref.invariant("bind_code_redeems_once"), ref.invariant("files_owner_only")]
    satisfies = [ref.requirement("compatible_with_1x")]
    uses = [ael.Use(ref.component("sqlite_driver")) { purpose = "database/sql 的驱动" }]
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "db 是叶子：绑定和设置只在它之上被使用。" } for c in ["bridge", "cli", "lark", "rex", "profiles", "config", "feishu_sdk"]
    ]
    title = "状态存储 Store internal/db"
    statement = "internal/db 用一个 SQLite 文件保存绑定、待兑换的 bind 码、设置、终端状态和待补发的卡片。"
    description = "Store.Bind 是创建绑定的唯一入口。写操作在进程内串行，跨进程由 busy_timeout(5000) 排队；文件与目录仅本用户可读写。"
}

impl.Bind(ref.component("db")) {
    owns = [impl.glob("internal/db/**")]
}

ael.Component("profiles") {
    runtime = "同一个二进制里的包"
    preserves = [ref.invariant("files_owner_only")]
    satisfies = [ref.requirement("one_machine_many_identities")]
    uses = [ael.Use(ref.component("config")) { purpose = "默认凭据和配置目录来自 config" }]
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "profiles 是叶子。" } for c in ["bridge", "cli", "lark", "rex", "db", "feishu_sdk", "sqlite_driver", "qrterminal"]
    ]
    title = "profile 身份存储 internal/profiles"
    statement = "internal/profiles 保存默认身份 rex 之外各 bot 的名称与凭据。"
    description = "凭据文件是 ~/.config/rex-lark/profiles.json，权限 0600。"
}

impl.Bind(ref.component("profiles")) {
    owns = [impl.glob("internal/profiles/**")]
}

ael.Component("config") {
    runtime = "同一个二进制里的包"
    preserves = [ref.invariant("files_owner_only")]
    satisfies = [ref.requirement("compatible_with_1x")]
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "config 被上面每一层 import，自己不 import 其中任何一个。" } for c in ["bridge", "cli", "lark", "rex", "db", "profiles", "jstext", "assets", "feishu_sdk", "sqlite_driver", "qrterminal"]
    ]
    title = "配置读写 internal/config"
    statement = "internal/config 读写非敏感的 config.json，每个键都有默认值。"
    description = "app secret 只从环境变量读取，不写入该文件。"
}

impl.Bind(ref.component("config")) {
    owns = [impl.glob("internal/config/**")]
}

ael.Component("jstext") {
    runtime = "同一个二进制里的包"
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "jstext 只有三个常量和两个函数，被 bridge、lark、rex 和 cli import。" } for c in ["bridge", "cli", "lark", "rex", "db", "profiles", "config", "assets", "feishu_sdk", "sqlite_driver", "qrterminal"]
    ]
    title = "JS 空白与 trim 规则 internal/jstext"
    statement = "internal/jstext 保存 1.x 从 JavaScript 继承的空白字符集与 trim 语义。"
    description = "JavaScript 的 \\s 覆盖的空白字符多于 Go 的 RE2，要与 1.x 保持一致必须使用这里的字符集。"
}

impl.Bind(ref.component("jstext")) {
    owns = [impl.glob("internal/jstext/**")]
}

ael.Component("assets") {
    runtime = "同一个二进制里的根包"
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "assets 只有一个 go:embed 变量。" } for c in ["bridge", "cli", "lark", "rex", "db", "profiles", "config", "jstext", "feishu_sdk", "sqlite_driver", "qrterminal"]
    ]
    title = "embed 资源包 assets"
    statement = "根目录的 assets 包通过 go:embed 在构建时把 skill/SKILL.md 嵌入二进制。"
    description = "仓库里只有这一份 skill。"
}

impl.Bind(ref.component("assets")) {
    owns = [impl.glob("assets.go")]
}

# ---------- 跨包接口 ----------

ael.Interface("local_socket_v1") {
    mechanism = "api"
    compatibility = "路由与 JSON 形状与 1.x 相同；listen 的退出码 0、2、3 不变"
    delivery = "本机 Unix socket；请求体上限 64 KiB（MaxBodyBytes）；socket 文件权限 0600"
    preserves = [ref.invariant("one_bridge_per_socket"), ref.invariant("files_owner_only")]
    title = "本机 socket API v1"
    statement = "CLI 经本机 Unix socket 把 reply、notify 和 monitor 开关交给运行中的 bridge。"
    description = "GET /v1/status、POST /v1/send、POST /v1/monitor、GET /v1/inbound（一行一帧的流）、POST /v1/unbind。ParseSendRequest 是检查请求形状的唯一地方。"
}

ael.Interface("state_db_v4") {
    mechanism = "format"
    compatibility = "schema v4；与 1.x 的 Bun 实现互相可读，更高的 user_version 拒绝打开"
    delivery = "~/.config/rex-lark/state.db；WAL 模式"
    preserves = [ref.invariant("schema_v4_stays_readable"), ref.invariant("bind_code_redeems_once")]
    title = "state.db schema v4"
    statement = "state.db 用一个 SQLite 文件保存绑定、待兑换的 bind 码、设置、终端状态和待补发的卡片。"
    description = "表：bindings、pending_binds、settings、block_state、outbox。schema 版本记录在 PRAGMA user_version。"
}

ael.Interface("rex_api") {
    mechanism = "api"
    compatibility = "字段随 Rex 版本变化，以实测为准；旧版 rex 没有 send --submit 时自动回退"
    delivery = "子进程调用 rex CLI；REXConcurrency 把并发限制在 5"
    preserves = [ref.invariant("chat_text_is_untrusted")]
    title = "Rex CLI 适配 API"
    statement = "internal/rex 向 bridge 提供一组 Go 接口：事件流、状态查询、注入和截屏，背后都是 rex CLI。"
    description = "terminal.go 的 RexAPI 与 Submitter 是 bridge 依赖的两个接口，rex.go 的 Cli 与 terminal.go 的 Terminal 是默认实现。rex events --all --json 是 NDJSON；rex send 只打字；rex capture 取截屏尾部。"
}

ael.Interface("chat_transport") {
    mechanism = "api"
    compatibility = "internal/bridge/transport.go 的端口；加方法要同时改 Direct 与 Console"
    delivery = "进程内函数调用"
    preserves = [ref.invariant("small_resident_heap")]
    title = "会话传输端口"
    statement = "bridge 只通过 Transport、ResourceFetcher、FilePoster、HealthReporter 和 Namer 这几个端口跟一个飞书身份对话。"
    description = "lark_transport 的 Direct 是正式实现，bridge_server 的 Console 是 --dry-run 下打印到 stdout 的实现。上传与下载的参数带路径与 io.Reader，实现不得把文件读进内存。"
}

ael.Interface("chat_message_shapes") {
    mechanism = "api"
    compatibility = "InboundMessage 与 CardSpec 的字段是 bridge 与 lark 之间的契约，改字段两边一起改"
    title = "InboundMessage 与 CardSpec"
    statement = "lark_events 定义的 InboundMessage 和 CardSpec 是入站消息与出站卡片在两个包之间的形状。"
    description = "ToInboundMessage 把飞书的 post、卡片、合并转发、视频和系统事件都转成 InboundMessage；CardMessage 把 CardSpec 变成飞书卡片消息。"
}

ael.Interface("feishu_open_platform") {
    mechanism = "wire"
    compatibility = "飞书开放平台：REST 与 WebSocket 长连接；oapi-sdk-go v3.14.0"
    delivery = "handler 返回 error 时 SDK 回 500，是否重投由飞书决定"
    title = "飞书开放平台"
    statement = "飞书开放平台提供 REST API 与 WebSocket 长连接两条通道，飞书 SDK 把它们封装成 Go 调用。"
    description = "一个应用的事件只投给一条长连接；REST 的 tenant_access_token 由 SDK 或 lark_rest 刷新。"
}

# ---------- 需求 ----------

ael.Requirement("chat_text_reaches_tab") {
    title = "绑定会话的消息投递到终端"
    statement = "绑定会话里的每条消息无需 @ 即注入对应终端，其他终端不受影响。"
    description = "群聊和私聊都可以绑定。图片和文件先下载到 inbox，路径随文字一起注入。"
}

ael.Requirement("tab_state_reaches_chat") {
    title = "终端状态通知到会话"
    statement = "被绑定终端的 agent 进入 blocked 时，会话收到一张带截屏尾部的卡片。"
    description = "飞书发起的轮次结束必定发送一行 Done；本地发起的轮次仅在 monitor on 时发送。"
}

ael.Requirement("agent_replies_from_tab") {
    title = "agent 从终端回复会话"
    statement = "agent 用 rex-lark reply 把回答以引用回复的形式发回本终端绑定的会话。"
    description = "rex-lark notify 发顶层卡片；两者都支持 --file 发送图片和文件。"
}

ael.Requirement("processes_without_terminal") {
    title = "非终端进程的收发"
    statement = "守护进程和脚本可以通过 stream 绑定接收消息，并用 rex-lark reply --chat 回复。"
    description = "stream 绑定不指向终端，由运行 rex-lark listen 的进程服务。"
}

ael.Requirement("one_machine_many_identities") {
    title = "单机多 profile"
    statement = "一台机器默认一个 bot；需要第二个身份时添加 profile，绑定按 profile 区分。"
    description = "每个 profile 一条飞书长连接；默认身份起不来是致命错误，第二身份起不来只是不服务它。"
}

ael.Requirement("compatible_with_1x") {
    title = "与 1.x 兼容"
    statement = "1.x 的 Bun 实现写下的 state.db、配置、socket 路由和命令行参数继续可用。"
    description = "listen 的退出码是 0、2、3。发到飞书的内容由 golden 测试约束。"
}

ael.Requirement("injection_is_safe") {
    title = "注入不打断 agent"
    statement = "注入的文字不会在终端里变成按键或命令：进终端前是一行可打印字符，前台不是上报的 agent 时不注入。"
    description = "打字、回车和提交都走 rex；草稿还留在输入框时补一次回车，仍没有提交证据就照实回复。"
}

ael.Requirement("operations_are_observable") {
    title = "运行状态可查看、可自愈"
    statement = "rex-lark status 看得到每条连接、每个绑定和 outbox；长连接断了由 watchdog 发现并以退出码 1 让 launchd 重启。"
    description = "launchd 子命令生成并安装 plist；REX_LARK_TIMING=1 打印每条等待路径的耗时。"
}

ael.Requirement("one_bridge_per_machine") {
    title = "同机只有一个 bridge"
    statement = "启动时先探测本机 socket，已经有 bridge 在应答就拒绝启动。"
    description = "两个实例会分摊飞书事件并重复注入。"
}

# ---------- 不变量 ----------

ael.Invariant("small_resident_heap") {
    category = "budget"
    scope = [ref.component("lark_rest"), ref.component("lark_transport"), ref.component("bridge_core")]
    title = "常驻进程保持小堆"
    statement = "bridge 常驻时长期持有的堆只有几 MiB，上传和下载不占用这部分内存。"
    description = "启动路径之外不长期持有大对象，也不为每个事件保留无界缓存。internal/lark/stream_rss_test.go 检查 TotalAlloc 的增量。"
}

impl.Bind(ref.invariant("small_resident_heap")) {
    unverified = [impl.Gap { reason = "由 internal/lark/stream_rss_test.go 的 TestStreamingMemory 按 TotalAlloc 增量覆盖；bridge 侧的缓存上限（50 条、5000 个）没有内存断言。" }]
}

ael.Invariant("schema_v4_stays_readable") {
    category = "consistency"
    scope = [ref.component("db")]
    title = "state.db schema v4 兼容"
    statement = "1.x 的 Bun 实现写下的 state.db v4 可以原样打开，表结构不变。"
    description = "schema 版本记录在 PRAGMA user_version；高于 v4 的库拒绝打开。"
}

impl.Bind(ref.invariant("schema_v4_stays_readable")) {
    unverified = [impl.Gap { reason = "由 internal/db/db_test.go 的 TestSchema 打开 Bun 版写下的 v4 库来覆盖；零 pin 原型不绑定 verifier。" }]
}

ael.Invariant("bind_code_redeems_once") {
    category = "consistency"
    scope = [ref.component("db"), ref.component("bridge_core")]
    title = "bind 码单次兑换"
    statement = "同一个 bind 码被并发兑换时最多产生一个绑定。"
    description = "核对、创建绑定和作废在 Store.Bind 的同一个写事务里完成。"
}

impl.Bind(ref.invariant("bind_code_redeems_once")) {
    unverified = [impl.Gap { reason = "由 internal/bridge/bridge_test.go 的 TestBridgeBindFlow 和 internal/db/db_test.go 的 TestBindRules 覆盖；两个进程同时兑换同一个码没有用例。" }]
}

ael.Invariant("chat_text_is_untrusted") {
    category = "security"
    scope = [ref.component("lark_events"), ref.component("bridge_kernel"), ref.component("bridge_core"), ref.component("rex")]
    title = "注入文本过滤控制字符"
    statement = "飞书发来的文字在进入终端前被处理成一行可打印字符。"
    description = "终端把文字当作按键处理，一个 Ctrl-C、ESC 或换行都相当于一次按键。StripControlChars 只在 internal/rex 的 Inject 里调用。"
}

impl.Bind(ref.invariant("chat_text_is_untrusted")) {
    unverified = [impl.Gap { reason = "由 internal/rex/terminal_test.go 的 TestTerminalInject 覆盖注入主路径；零 pin 原型不绑定 verifier。" }]
}

ael.Invariant("one_bridge_per_socket") {
    category = "safety"
    scope = [ref.component("bridge_server")]
    title = "一个 socket 只有一个 bridge"
    statement = "已有 bridge 在本机 socket 上应答时，第二个 bridge 拒绝启动，不会分摊飞书事件。"
    description = "StartBridge 先 BridgeIsRunning 探测，StartLocalServer 再用 RefuseIfOwned 拒绝被占用的 socket；探测等待 ProbeMS（3 秒）。"
}

impl.Bind(ref.invariant("one_bridge_per_socket")) {
    unverified = [impl.Gap { reason = "由 internal/bridge/serve_test.go 的 TestServeSocketTaken 覆盖 socket 被占用的路径；「已有实例在应答」的探测分支没有用例。" }]
}

ael.Invariant("injection_serial_per_terminal") {
    category = "consistency"
    scope = [ref.component("rex"), ref.component("bridge_core")]
    title = "同一终端的注入串行"
    statement = "同一个终端的注入按先后顺序一次执行一条，前一条确认提交后才开始下一条。"
    description = "Terminal 为每个 block 维持一条串行链，Bridge 在发起注入前把它记为一轮的开始。"
}

impl.Bind(ref.invariant("injection_serial_per_terminal")) {
    unverified = [impl.Gap { reason = "internal/rex/terminal_test.go 用 Terminal.Queued 断言排队行为；两个 goroutine 同时注入同一终端的竞态没有专门用例。" }]
}

ael.Invariant("injection_skips_foreign_foreground") {
    category = "safety"
    scope = [ref.component("rex"), ref.component("bridge_core")]
    title = "前台不是 agent 时不注入"
    statement = "注入前并发查询终端、7501 根记录和前台进程；上报根记录的 agent 已不是前台进程时不注入。"
    description = "否则文字会落入 shell 或别的程序。终端不存在时注入失败并照实回复。"
}

impl.Bind(ref.invariant("injection_skips_foreign_foreground")) {
    unverified = [impl.Gap { reason = "没有专门用例：internal/rex/terminal_test.go 的 TestTerminalInject 用固定的前台进程桩，不覆盖前台换成别的进程。" }]
}

ael.Invariant("files_owner_only") {
    category = "security"
    scope = [ref.component("db"), ref.component("config"), ref.component("profiles"), ref.component("bridge_server"), ref.component("lark_rest")]
    title = "状态文件仅本用户可读写"
    statement = "state.db、config.json、profiles.json、socket 和 inbox 里的文件都只有本用户能读写。"
    description = "入口先设 umask 0077；写文件的地方再把权限显式收紧到 0600。"
}

impl.Bind(ref.invariant("files_owner_only")) {
    unverified = [impl.Gap { reason = "internal/db、config、profiles 和 internal/lark 的测试各自断言 0600；socket 文件的权限没有专门用例。" }]
}

ael.Invariant("bind_codes_stay_masked") {
    category = "security"
    scope = [ref.component("bridge_outbound"), ref.component("bridge_core")]
    title = "卡片里的 bind 码打码"
    statement = "发到飞书的卡片、状态文本和注入文字里，bind 码一律被打码，看到的人不能拿它去兑换绑定。"
    description = "RedactCodes 在组卡片和渲染注入文字时调用，命令行里的 bind 命令本身除外。"
}

impl.Bind(ref.invariant("bind_codes_stay_masked")) {
    unverified = [impl.Gap { reason = "由 internal/bridge/text_test.go 的 TestRedactCodes 和 TestCards 覆盖；注入文字这一侧没有用例。" }]
}

ael.Invariant("done_once_per_turn") {
    category = "consistency"
    scope = [ref.component("bridge_outbound"), ref.component("bridge_core")]
    title = "每个飞书发起的轮次一行 Done"
    statement = "一个由飞书消息发起的轮次结束时，会话恰好收到一行 Done，agent 已回复过的轮次不再发。"
    description = "Turns 记注入与 working 的时间关系，DoneSuppressAfterReplyMS 内 agent 发过回复就抑制 Done；对账得到的 done 不通知。"
}

impl.Bind(ref.invariant("done_once_per_turn")) {
    unverified = [impl.Gap { reason = "internal/bridge/parts_test.go 的 Turns 用例和 bridge_test.go 的 Done 抑制用例覆盖各分支；「恰好一行」没有端到端断言。" }]
}
