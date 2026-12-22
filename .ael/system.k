import ael
import ael.impl
import ael.ref

# ---------- 外部依赖 ----------

ael.Component("feishu_sdk") {
    external = True
    title = "飞书官方 SDK oapi-sdk-go"
    statement = "oapi-sdk-go 提供飞书长连接、事件分发和应用注册（扫码建应用）流程。"
    description = "仓库直接依赖的子包有 ws、event/dispatcher、core、service/im/v1 和 scene/registration。"
}

ael.Component("sqlite_driver") {
    external = True
    title = "SQLite 驱动 modernc.org/sqlite"
    statement = "modernc.org/sqlite 是纯 Go 实现，bridge 因此不需要 C 工具链即可构建。"
    description = "只有 internal/db 打开数据库，其他包不直接依赖该驱动。"
}

ael.Component("qrterminal") {
    external = True
    title = "终端二维码库 qrterminal"
    statement = "qrterminal 在终端里渲染 rex-lark init 的扫码链接。"
}

# ---------- 内部包，按依赖从上到下 ----------

ael.Component("entry") {
    runtime = "同一二进制内的 main 包"
    title = "入口包 cmd/rex-lark"
    statement = "cmd/rex-lark 设置进程级 umask，再把 cli.Main 的返回值作为进程退出码。"
    description = "只有两步：先 syscall.Umask(0077)，再 os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))。"
    uses = [ref.component("cli")]
    forbids = [ref.component("bridge"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("cli") {
    runtime = "同一二进制内的包；每个子命令是一次短命进程"
    title = "CLI 包 internal/cli"
    statement = "internal/cli 解析参数并打印结果；reply 和 notify 经本机 socket 交给运行中的 bridge。"
    description = "子命令：init、skill install、bind、listen、start、status、monitor、bindings、profile、send、reply、notify、launchd。bind 和 bindings 直接读写 state.db；reply 和 notify 只走 socket。"
    uses = [
        ref.component("bridge"), ref.component("config"), ref.component("profiles"), ref.component("rex"), ref.component("db"),
        ref.component("jstext"), ref.component("lark"), ref.component("assets"), ref.component("feishu_sdk"), ref.component("qrterminal"),
    ]
    forbids = [ref.component("sqlite_driver")]
    consumes = [ref.interface("local_socket_v1")]
    implements = [ref.interface("local_socket_v1")]
}

ael.Component("bridge") {
    runtime = "常驻进程；每个 profile 一条飞书长连接"
    satisfies = [ref.requirement("one_machine_many_identities"), ref.requirement("compatible_with_1x")]
    title = "bridge 核心包 internal/bridge"
    statement = "internal/bridge 负责入站路由、出站通知和绑定规则，并运行本机 socket server。"
    description = "bridge.go 是编排；serve.go 负责装配与退出码；server.go 和 client.go 是本机 socket 的服务端与客户端；stream.go 是 stream 绑定的注册表。"
    uses = [ref.component("rex"), ref.component("lark"), ref.component("db"), ref.component("config"), ref.component("jstext"), ref.component("profiles")]
    forbids = [
        ref.component("cli"),
        ael.Forbid(ref.component("feishu_sdk")) { per = [ref.decision("feishu_sdk_enters_by_two_doors")] },
        ref.component("sqlite_driver"),
    ]
    implements = [ref.interface("local_socket_v1")]
}

ael.Component("lark") {
    runtime = "同一二进制内的包；由 bridge 装配"
    title = "飞书适配层 internal/lark"
    statement = "internal/lark 封装飞书长连接、事件到消息的转换、REST 调用、上传与附件下载。"
    description = "rest.go 是 REST 的唯一出口，重试、tenant token 刷新和超时都在这里；transport.go 装配 oapi-sdk-go 的 ws；upload.go 和 resources.go 以流方式处理文件，不把文件读入内存。"
    uses = [ref.component("feishu_sdk"), ref.component("jstext")]
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("rex"), ref.component("db"), ref.component("sqlite_driver")]
}

ael.Component("rex") {
    runtime = "同一二进制内的包；以子进程调用 rex CLI"
    title = "Rex CLI 适配层 internal/rex"
    statement = "internal/rex 是唯一执行 rex 命令行的包，负责事件流、注入配方和截屏。"
    description = "rex.go 启动 rex events 并在断线后重连；terminal.go 是注入配方；capture.go 清理截屏尾部。"
    uses = [ref.component("jstext")]
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
    consumes = [ref.interface("rex_cli")]
}

ael.Component("db") {
    runtime = "同一二进制内的包；单进程写入"
    uses = [ref.component("sqlite_driver")]
    title = "状态存储 Store internal/db"
    statement = "internal/db 用一个 SQLite 文件保存绑定、待兑换的 bind 码、设置和待补发的卡片。"
    description = "Store.Bind 是创建绑定的唯一入口。写操作在进程内串行，跨进程由 busy_timeout(5000) 排队。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("feishu_sdk")]
    implements = [ref.interface("state_db_v4")]
}

ael.Component("profiles") {
    runtime = "同一二进制内的包"
    satisfies = [ref.requirement("one_machine_many_identities"), ref.requirement("compatible_with_1x")]
    title = "profile 身份存储 internal/profiles"
    statement = "internal/profiles 保存默认身份 rex 之外各 bot 的名称与凭据。"
    description = "凭据文件是 ~/.config/rex-lark/profiles.json，权限 0600。"
    uses = [ref.component("config")]
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("config") {
    runtime = "同一二进制内的包"
    title = "配置读写 internal/config"
    statement = "internal/config 读写非敏感的 config.json，每个键都有默认值。"
    description = "app secret 只从环境变量读取，不写入该文件。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("profiles"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("jstext") {
    runtime = "同一二进制内的包"
    title = "JS 空白与 trim 规则 internal/jstext"
    statement = "internal/jstext 保存 1.x 从 JavaScript 继承的空白字符集与 trim 语义。"
    description = "JavaScript 的 \\s 覆盖的空白字符多于 Go 的 RE2，要与 1.x 保持一致必须使用这里的字符集。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("profiles"), ref.component("config"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("assets") {
    runtime = "同一二进制内的根包"
    title = "embed 资源包 assets"
    statement = "根目录的 assets 包通过 go:embed 在构建时把 skill/SKILL.md 嵌入二进制。"
    description = "仓库里只有这一份 skill。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

# ---------- 归属与外部包名 ----------

impl.Bind(ref.component("entry")) {
    owns = [impl.glob("cmd/**")]
}

impl.Bind(ref.component("cli")) {
    owns = [impl.glob("internal/cli/**")]
}

impl.Bind(ref.component("bridge")) {
    owns = [impl.glob("internal/bridge/**")]
}

impl.Bind(ref.component("lark")) {
    owns = [impl.glob("internal/lark/**")]
}

impl.Bind(ref.component("rex")) {
    owns = [impl.glob("internal/rex/**")]
}

impl.Bind(ref.component("db")) {
    owns = [impl.glob("internal/db/**")]
}

impl.Bind(ref.component("profiles")) {
    owns = [impl.glob("internal/profiles/**")]
}

impl.Bind(ref.component("config")) {
    owns = [impl.glob("internal/config/**")]
}

impl.Bind(ref.component("jstext")) {
    owns = [impl.glob("internal/jstext/**")]
}

impl.Bind(ref.component("assets")) {
    owns = [impl.glob("assets.go")]
}

impl.Bind(ref.component("feishu_sdk")) {
    packages = ["github.com/larksuite/oapi-sdk-go/v3"]
}

impl.Bind(ref.component("sqlite_driver")) {
    packages = ["modernc.org/sqlite"]
}

impl.Bind(ref.component("qrterminal")) {
    packages = ["github.com/mdp/qrterminal/v3"]
}

# ---------- 接口 ----------

ael.Interface("local_socket_v1") {
    mechanism = "api"
    compatibility = "路由与 JSON 形状与 1.x 保持一致"
    delivery = "本机 Unix socket；请求体上限 64 KiB"
    title = "本机 socket API v1"
    statement = "CLI 经本机 Unix socket 把 reply、notify 和 monitor 开关交给运行中的 bridge。"
    description = "GET /v1/status、POST /v1/send、POST /v1/monitor、GET /v1/inbound（一行一帧的流）、POST /v1/unbind。socket 文件权限 0600。"
}

ael.Interface("state_db_v4") {
    mechanism = "format"
    compatibility = "schema v4；与 1.x 的 Bun 实现互相可读"
    delivery = "~/.config/rex-lark/state.db；WAL 模式"
    title = "state.db schema v4"
    statement = "state.db 用一个 SQLite 文件保存绑定、待兑换的 bind 码、设置和待补发的卡片。"
    description = "表：bindings、pending_binds、settings、block_state、outbox。schema 版本记录在 PRAGMA user_version。"
}

ael.Interface("rex_cli") {
    mechanism = "api"
    compatibility = "字段随 Rex 版本变化，以实测为准"
    delivery = "子进程调用 rex CLI"
    title = "rex CLI"
    statement = "bridge 通过 rex CLI 读取终端状态、打字、回车和截屏。"
    description = "rex events --all --json 输出 NDJSON 事件流。rex send 只打字；提交优先用 rex send --submit，旧版 rex 回退为等待后 send-key enter。rex capture 取截屏尾部。"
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
}

ael.Requirement("one_machine_many_identities") {
    title = "单机多 profile"
    statement = "一台机器默认一个 bot；需要第二个身份时添加 profile，绑定按 profile 区分。"
}

ael.Requirement("compatible_with_1x") {
    title = "与 1.x 兼容"
    statement = "1.x 的 Bun 实现写下的 state.db、配置、socket 路由和命令行参数继续可用。"
    description = "listen 的退出码是 0、2、3。发到飞书的内容由 golden 测试约束。"
}

# ---------- 操作：各个包的边界入口 ----------

ael.Operation(ref.component("entry"), "main") {
    title = "进程入口 main"
    statement = "设置 umask 后调用 cli.Main，并把返回值作为进程退出码。"
    description = "先 syscall.Umask(0077)，再 os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))。"
}

ael.Operation(ref.component("cli"), "bind") {
    title = "生成 bind 码"
    statement = "rex-lark bind 在目标终端内生成一次性 bind 码，群内用它完成绑定。"
    description = "先清理过期 bind 码，再生成 6 位 bind 码，默认 10 分钟内有效，--ttl 可调。--home 表示兑换后把该会话设为主渠道；--mode stream --label 生成不指向终端的 bind 码。"
    calls = [ref.component("db").operation("pending_bind_add")]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
}

ael.Operation(ref.component("cli"), "reply") {
    interface = ref.interface("local_socket_v1")
    title = "reply 与 notify"
    statement = "rex-lark reply 和 notify 把文字与文件经 socket 交给 bridge，CLI 自身不写 state.db。"
    description = "在终端内运行时按 REX_BLOCK 定位绑定；stream 绑定用 --chat 指定。--to 指定渠道；缺省时 reply 回到最近一条入站消息所在的渠道。bridge 的拒绝原因原样输出，退出码 1。"
    calls = [ref.component("bridge").operation("send_from_agent")]
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("cli"), "listen") {
    interface = ref.interface("local_socket_v1")
    title = "listen 接收端"
    statement = "rex-lark listen 把一个会话的消息按行输出到 stdout，每行一个 JSON。"
    description = "bridge 重启时按退避重连：存活超过 10 秒的流断开后立即重连；10 秒内断开的从 1 秒起指数退避，上限 30 秒。"
    calls = [ref.component("bridge").operation("stream_inbound")]
    errors = {
        "0": "绑定解除，收到 {\"type\":\"end\"} 帧",
        "2": "会话不是 stream 绑定，或缺少 --chat",
        "3": "该 stream 绑定已有其他监听者",
    }
    satisfies = [ref.requirement("processes_without_terminal"), ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("bridge"), "inbound") {
    title = "入站路由与注入"
    statement = "bridge 把绑定会话的消息注入对应终端；命令与未绑定会话在此分流。"
    description = "bot 自身发送的消息丢弃；消息 @ 的是本桥另一个 profile 的 bot 时忽略。第一个词是命令则按命令处理，未绑定的会话只应答 bind 和 help。附件先下载到 inbox，再与文字拼接为一行注入。成功后添加 OK reaction；失败时回复「注入失败」及原因；终端已退出则解除其绑定。"
    calls = [ref.component("lark").operation("fetch_resources"), ref.component("rex").operation("inject")]
    preserves = [ref.invariant("chat_text_is_untrusted")]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
}

ael.Operation(ref.component("bridge"), "stream_inbound") {
    title = "stream 绑定入站分发"
    statement = "bridge 把 stream 绑定的消息封装成帧推送给监听者；无监听者时先缓存。"
    description = "文本保留换行，只去除 @ 与控制字符；附件下载到 inbox 后附上路径。缓存最近 50 条、保留 30 分钟，监听者上线后先补发。解除绑定时发送 end 帧。同一时刻只允许一个监听者。"
    satisfies = [ref.requirement("processes_without_terminal")]
}

ael.Operation(ref.component("bridge"), "status_event") {
    title = "状态事件与卡片通知"
    statement = "bridge 只对被绑定终端的状态发送卡片，发送前做防抖与保持。"
    description = "只处理绑定终端。进入 working 时记为轮次开始。对账（resync）得到的 done 不通知；已通知过的状态不重发。普通状态防抖 800 ms；blocked 需持续 30 秒才发送，期间恢复则取消。Done 只对飞书发起的轮次发送，monitor on 时也对本地轮次发送。卡片发送失败则进入 outbox。"
    calls = [ref.component("db").operation("outbox_add")]
    satisfies = [ref.requirement("tab_state_reaches_chat")]
}

ael.Operation(ref.component("bridge"), "flush_outbox") {
    title = "outbox 补发"
    statement = "bridge 每 15 秒补发一轮发送失败的卡片，超过 30 分钟的放弃。"
    description = "补发前重新核对绑定：会话已换绑或解绑的卡片直接删除，旧截屏不会发到新绑定。"
    calls = [ref.component("db").operation("outbox_remove"), ref.component("db").operation("outbox_drop_expired")]
}

ael.Operation(ref.component("bridge"), "send_from_agent") {
    interface = ref.interface("local_socket_v1")
    title = "处理 send 请求"
    statement = "bridge 在 socket 上接收 reply 和 notify，按发起终端的绑定选择 profile 与渠道。"
    description = "ParseSendRequest 是唯一校验请求结构的地方。--chat 只对 stream 绑定有效。reply 未带 --to 时发到 30 分钟内最近一条入站消息所在的渠道，否则发到主渠道；绑定了多个渠道且未设主渠道时直接拒绝。发送后 60 秒内不再发送 Done，并移除被回复消息上的 OK reaction。"
    calls = [ref.component("lark").operation("upload")]
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("bridge"), "redeem_bind") {
    title = "bind 命令处理"
    statement = "聊天中的 bind 命令把一次性 bind 码转换为绑定，失败时回复具体原因。"
    description = "bind 码无效、过期或 profile 不匹配时直接回复。终端 bind 码对应的终端已退出时作废该 bind 码，会话原有绑定保持不变。"
    calls = [ref.component("db").operation("bind"), ref.component("db").operation("pending_bind_void")]
    preserves = [ref.invariant("bind_code_redeems_once")]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
}

ael.Operation(ref.component("lark"), "on_event") {
    title = "长连接事件入口"
    statement = "internal/lark 接收飞书推送的事件，每条消息只交给 bridge 一次。"
    description = "bridge 的 handler 尚未注册时先挂起事件，最多 50 个，超出则返回错误让飞书重投。按 message_id 去重，保留最近 5000 个。bot 自身发送的消息丢弃。@ 替换与富文本转 Markdown 均在此完成。"
}

ael.Operation(ref.component("lark"), "run_connection") {
    title = "长连接生命周期"
    statement = "internal/lark 为每个 profile 维持一条飞书长连接，并把健康状态提供给 bridge 的 watchdog。"
    description = "就绪之前的错误视为启动失败。就绪之后由 SDK 自行重连，次数不限。watchdog 每 60 秒检查一次：默认 profile 连续 3 次未就绪时，bridge 以退出码 1 退出，由 launchd 重启。"
}

ael.Operation(ref.component("lark"), "fetch_resources") {
    title = "附件下载"
    statement = "internal/lark 把消息中的图片和文件下载到 inbox，边写入边检查大小。"
    description = "声明的 Content-Length 超过 20 MiB 时直接拒绝；未声明的经 io.LimitReader 在 20 MiB + 1 字节处截断并删除临时文件。文件权限 0600。inbox 保留 7 天、总量不超过 inboxMaxBytes，每天 03:00 清理一次，下载后也会触发清理。"
    effects = ["io", "blocking"]
    preserves = [ref.invariant("small_resident_heap")]
}

ael.Operation(ref.component("lark"), "upload") {
    title = "流式上传"
    statement = "internal/lark 以流方式把本地文件上传到飞书，再发送为图片或文件消息。"
    description = "multipart 正文经 io.Pipe 边读边发送，文件在每次重试时重新打开。图片不超过 10 MiB，文件不超过 30 MiB，一次最多 4 个。"
    effects = ["io", "blocking"]
    preserves = [ref.invariant("small_resident_heap")]
}

ael.Operation(ref.component("rex"), "inject") {
    interface = ref.interface("rex_cli")
    title = "终端注入"
    statement = "internal/rex 向终端输入一行可打印文本并确认已提交。"
    description = "先去除控制字符、把制表符替换为空格、折叠为一行。同一终端的注入串行执行。输入前并发查询三项：终端是否存在、7501 根记录、前台进程；上报根记录的 agent 已不是前台进程时不注入，避免文字落入 shell。优先使用 rex send --submit，旧版 rex 回退为 rex send、等待 1200 ms、send-key enter。提交证据优先取自事件流，事件流无响应时才轮询，草稿仍在输入框时再补一次回车。"
    effects = ["blocking", "io"]
    preserves = [ref.invariant("chat_text_is_untrusted")]
}

ael.Operation(ref.component("db"), "pending_bind_add") {
    title = "写入 bind 码"
    statement = "internal/db 保存 bind 码及其 profile、投递模式、终端和过期时间。"
    description = "过期时间默认为生成后 10 分钟。"
    writes = [ref.component("db").state("bind_code")]
}

ael.Operation(ref.component("db"), "pending_bind_void") {
    title = "删除 bind 码"
    statement = "internal/db 删除单个 bind 码，或清理全部过期 bind 码。"
    description = "生成 bind 码、群内发送 bind 命令、查询 status 时都会清理过期 bind 码。"
    writes = [ref.component("db").state("bind_code")]
}

ael.Operation(ref.component("db"), "bind") {
    title = "创建绑定"
    statement = "internal/db 在一个写事务内校验 bind 码、创建绑定并作废该 bind 码。"
    description = "校验内容包括 bind 码存在、profile 一致、未过期、生成时间与终端未变。绑定规则：同一 profile 下一个会话恰好一个绑定；更换投递模式须先 unbind；一个终端只属于一个 profile。换绑时清理该会话待补发的卡片。rex-lark bindings add 不带 bind 码，只执行绑定规则。"
    writes = [ref.component("db").state("binding"), ref.component("db").state("bind_code"), ref.component("db").state("outbox_card")]
    preserves = [ref.invariant("bind_code_redeems_once"), ref.invariant("schema_v4_stays_readable")]
    satisfies = [ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("db"), "outbox_add") {
    title = "outbox 入队"
    statement = "internal/db 只在绑定未变时把发送失败的卡片写入 outbox。"
    description = "入队时校验会话仍绑定在卡片对应的那次绑定上。Done 卡片不补发，不入队。"
    writes = [ref.component("db").state("outbox_card")]
}

ael.Operation(ref.component("db"), "outbox_remove") {
    title = "outbox 出队"
    statement = "internal/db 删除已发出或不再需要发送的卡片。"
    writes = [ref.component("db").state("outbox_card")]
}

ael.Operation(ref.component("db"), "outbox_drop_expired") {
    title = "清理过期 outbox"
    statement = "internal/db 删除入队超过 30 分钟的卡片。"
    writes = [ref.component("db").state("outbox_card")]
}

# ---------- 状态 ----------

ael.State(ref.component("db"), "binding") {
    form = "store"
    persistence = "disk"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "写入在一个事务内完成；跨进程由 busy_timeout 排队"
    title = "绑定关系"
    statement = "bindings 表保存会话与终端或 stream 进程的对应关系，按 profile 区分。"
    description = "inject 绑定指向一个 Rex 终端；stream 绑定不指向终端，由运行 rex-lark listen 的进程服务。只通过 internal/db 的 Store 方法读写，Store.Bind 是创建绑定的唯一入口。"
    preserves = [ref.invariant("schema_v4_stays_readable")]
}

ael.State(ref.component("db"), "bind_code") {
    form = "store"
    persistence = "disk"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "校验、创建绑定、作废 bind 码在同一个写事务内完成"
    phases = ["pending", "redeemed", "voided"]
    transitions = [
        ael.Transition {
            from = "pending"
            to = "redeemed"
            via = [ref.component("db").operation("bind")]
            condition = "bind 码存在、profile 一致、未过期，且绑定规则允许"
        }
        ael.Transition {
            from = "pending"
            to = "voided"
            via = [ref.component("db").operation("pending_bind_void")]
            condition = "发起 bind 的终端已退出，或 bind 码超过 10 分钟"
        }
    ]
    title = "bind 码（pending_binds）"
    statement = "pending_binds 表保存已生成、尚未兑换的一次性 bind 码。"
    description = "6 位，默认 10 分钟内有效。兑换或作废后该行即删除，表中只有待兑换的 bind 码。"
    preserves = [ref.invariant("bind_code_redeems_once")]
}

ael.State(ref.component("db"), "outbox_card") {
    form = "store"
    persistence = "disk"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "补发前核对绑定；绑定已变的卡片不再发送"
    phases = ["queued", "sent", "dropped"]
    transitions = [
        ael.Transition {
            from = "queued"
            to = "sent"
            via = [ref.component("db").operation("outbox_remove")]
            condition = "补发成功，或会话的绑定已变更"
        }
        ael.Transition {
            from = "queued"
            to = "dropped"
            via = [ref.component("db").operation("outbox_drop_expired")]
            condition = "入队超过 30 分钟"
        }
    ]
    title = "outbox 待发卡片"
    statement = "outbox 表保存发送失败的 blocked 与 error 卡片，等待补发。"
    description = "每 15 秒重试一次。Done 卡片不入队。"
}

ael.State(ref.component("lark"), "connection") {
    form = "model"
    persistence = "memory"
    access = "owner_only"
    concurrency = "single_owner"
    phases = ["connecting", "ready", "reconnecting", "start_failed"]
    transitions = [
        ael.Transition {
            from = "connecting"
            to = "ready"
            via = [ref.component("lark").operation("run_connection")]
            condition = "SDK 回调 WithOnReady"
        }
        ael.Transition {
            from = "ready"
            to = "reconnecting"
            via = [ref.component("lark").operation("run_connection")]
            condition = "连接断开，SDK 回调 WithOnReconnecting"
        }
        ael.Transition {
            from = "reconnecting"
            to = "ready"
            via = [ref.component("lark").operation("run_connection")]
            condition = "SDK 回调 WithOnReconnected，重连计数加一"
        }
        ael.Transition {
            from = "connecting"
            to = "start_failed"
            via = [ref.component("lark").operation("run_connection")]
            condition = "就绪前出错，Start 返回错误"
        }
    ]
    title = "长连接健康状态（TransportHealth）"
    statement = "internal/lark 在内存中记录每条长连接的连接状态、重连次数和最近一次错误。"
    description = "rex-lark status 的「连接」一行与 bridge 的 watchdog 读取的都是它。"
}

# ---------- 核心链路 ----------

ael.Flow("inbound_to_terminal") {
    mode = "pipeline"
    trigger = ref.component("lark").operation("on_event")
    title = "入站消息到终端注入"
    statement = "飞书消息经过去重、路由和附件下载，最终作为一行文本注入绑定终端。"
    steps = [
        ael.Step(ref.component("lark").operation("on_event")) {
            action = "按 message_id 去重；bridge 的 handler 未注册时先挂起事件，最多 50 个。"
        }
        "bot 自身发送的消息丢弃；消息 @ 的是本桥另一个 profile 的 bot 时忽略。"
        ael.Step(ref.component("bridge").operation("inbound")) {
            action = "第一个词是命令则按命令处理；未绑定的会话只应答 bind 和 help；stream 绑定转给监听者。"
        }
        ael.Step(ref.component("lark").operation("fetch_resources")) {
            action = "图片和文件下载到 inbox，单个不超过 20 MiB，路径拼入文本。"
        }
        ael.Step(ref.component("rex").operation("inject")) {
            action = "去除控制字符并折叠为一行，加上来源前缀后输入终端，并确认已提交。"
        }
        "注入成功后为该消息添加 OK reaction；失败时回复「注入失败」及原因；终端已退出则解除其绑定。"
    ]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
    preserves = [ref.invariant("chat_text_is_untrusted")]
}

ael.Flow("agent_reply_to_chat") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("reply")
    title = "agent reply 到会话"
    statement = "agent 在终端内运行 rex-lark reply，文字和文件经本机 socket 由 bridge 发到绑定的会话。"
    steps = [
        ael.Step(ref.component("cli").operation("reply")) {
            action = "把文字、渠道和文件路径封装为请求，POST /v1/send；CLI 不访问 state.db。"
        }
        ael.Step(ref.component("bridge").operation("send_from_agent")) {
            action = "ParseSendRequest 校验请求结构，按终端定位绑定，再确定目标渠道。"
        }
        ael.Step(ref.component("lark").operation("upload")) {
            action = "图片不超过 10 MiB、文件不超过 30 MiB、一次最多 4 个，边读边上传。"
        }
        "不带文件时，文字作为引用回复发送，引用对象是 30 分钟内最近一条入站消息；带文件或 notify 时作为顶层卡片发送。"
        "发送后移除被回复消息上的 OK reaction，并抑制 60 秒内的 Done。"
    ]
    satisfies = [ref.requirement("agent_replies_from_tab")]
    preserves = [ref.invariant("small_resident_heap")]
}

ael.Flow("bind_redeem") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("bind")
    title = "bind 码兑换"
    statement = "目标终端内生成的 bind 码在群内兑换为绑定，同一个 bind 码只能兑换一次。"
    steps = [
        ael.Step(ref.component("cli").operation("bind")) {
            action = "在目标终端内运行：清理过期 bind 码，生成 6 位 bind 码，默认 10 分钟内有效。"
        }
        "用户在群内对该 profile 的 bot 发送 bind <id>，无需 @。"
        ael.Step(ref.component("bridge").operation("redeem_bind")) {
            action = "查找该 bind 码：无效、过期或 profile 不符时直接回复原因；终端 bind 码对应的终端已退出时作废该 bind 码。"
        }
        ael.Step(ref.component("db").operation("bind")) {
            action = "在同一个写事务内再次校验 bind 码，创建绑定，作废 bind 码，必要时设为主渠道。"
        }
        "回复「已绑定」；该终端的 blocked 卡片与 Done 从此发到此会话。"
    ]
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("compatible_with_1x")]
    preserves = [ref.invariant("bind_code_redeems_once")]
}

ael.Flow("listen_stream") {
    mode = "recovery"
    trigger = ref.component("cli").operation("listen")
    recovers = [ref.component("cli").operation("listen")]
    title = "listen 接收与重连"
    statement = "监听进程通过本机 socket 读取 stream 绑定的消息；bridge 重启时自动重连，绑定结束时以退出码 0 退出。"
    steps = [
        ael.Step(ref.component("cli").operation("listen")) {
            action = "连接 GET /v1/inbound，先接收 hello 帧，再接收缓存的和实时的 message 帧，逐行写入 stdout。"
        }
        ael.Step(ref.component("bridge").operation("stream_inbound")) {
            action = "有监听者时推帧；没有时缓存最近 50 条、保留 30 分钟；解除绑定时发送 end 帧。"
        }
        "bridge 不可达时按退避重连：存活超过 10 秒的流断开后立即重连；10 秒内断开的从 1 秒起指数退避，上限 30 秒。"
        "收到 end 帧退出 0；会话不是 stream 绑定退出 2；该绑定已有其他监听者退出 3。"
    ]
    satisfies = [ref.requirement("processes_without_terminal"), ref.requirement("compatible_with_1x")]
}

# ---------- 不变量 ----------

ael.Invariant("small_resident_heap") {
    category = "budget"
    title = "常驻进程保持小堆"
    statement = "bridge 常驻时长期持有的堆只有几 MiB，上传和下载不占用这部分内存。"
    description = "启动路径之外不长期持有大对象，也不为每个事件保留无界缓存。internal/lark/stream_rss_test.go 检查 TotalAlloc 的增量。"
    scope = [ref.component("lark"), ref.component("bridge")]
}

ael.Invariant("schema_v4_stays_readable") {
    category = "consistency"
    title = "state.db schema v4 兼容"
    statement = "1.x 的 Bun 实现写下的 state.db v4 可以原样打开，表结构不变。"
    description = "schema 版本记录在 PRAGMA user_version；高于 v4 的库拒绝打开。"
    scope = [ref.component("db")]
}

ael.Invariant("bind_code_redeems_once") {
    category = "consistency"
    title = "bind 码单次兑换"
    statement = "同一个 bind 码被并发兑换时最多产生一个绑定。"
    scope = [ref.component("bridge"), ref.component("db")]
}

ael.Invariant("chat_text_is_untrusted") {
    category = "security"
    title = "注入文本过滤控制字符"
    statement = "飞书发来的文字在进入终端前被处理成一行可打印字符。"
    description = "终端把文字当作按键处理，一个 Ctrl-C、ESC 或换行都相当于一次按键。"
    scope = [ref.component("lark"), ref.component("bridge"), ref.component("rex")]
}

impl.Bind(ref.invariant("chat_text_is_untrusted")) {
    unverified = [impl.Gap { reason = "由 internal/rex/terminal_test.go 的注入测试覆盖；零 pin 原型不绑定 verifier。" }]
}

impl.Bind(ref.invariant("small_resident_heap")) {
    unverified = [impl.Gap { reason = "由 internal/lark/stream_rss_test.go 按 TotalAlloc 增量覆盖；零 pin 原型不绑定 verifier。" }]
}

impl.Bind(ref.invariant("schema_v4_stays_readable")) {
    unverified = [impl.Gap { reason = "由 internal/db/db_test.go 打开 Bun 版写下的 v4 库来覆盖；零 pin 原型不绑定 verifier。" }]
}

impl.Bind(ref.invariant("bind_code_redeems_once")) {
    unverified = [impl.Gap { reason = "由 internal/bridge/bridge_test.go 的并发兑换用例覆盖；零 pin 原型不绑定 verifier。" }]
}

# ---------- 决策 ----------

ael.Decision("files_stream_not_buffer") {
    title = "文件流式传输，不整块缓冲"
    statement = "上传和下载都边读边传，不把整个文件读入内存。"
    rationale = "常驻进程的堆只有几 MiB；20 到 30 MiB 的附件一旦进入内存，常驻内存的目标就无法保持。"
    rejected_alternatives = {
        "read_file_into_memory": "一个 30 MiB 的文件就意味着 30 MiB 的堆分配，internal/lark/stream_rss_test.go 按 TotalAlloc 增量的断言会失败。",
    }
    motivated_by = [ref.invariant("small_resident_heap")]
    governs = [ref.component("lark").operation("upload"), ref.component("lark").operation("fetch_resources")]
}

ael.Decision("inject_one_printable_line") {
    title = "注入文本规范化为单行可打印字符"
    statement = "输入终端的文字先去除控制字符并折叠为一行。"
    rationale = "终端把文字当作按键处理。一个 Ctrl-C、ESC 或换行会打断 agent，或被当作命令执行。"
    rejected_alternatives = {
        "trust_chat_text": "飞书发来的文字不可信，控制字符会原样变成按键。",
        "escape_in_bridge": "在 bridge 层再做一遍会产生两套规则，只有 internal/rex 这一个出口才约束得住。",
    }
    motivated_by = [ref.invariant("chat_text_is_untrusted")]
    governs = [ref.component("rex").operation("inject"), ref.component("bridge").operation("inbound")]
}

ael.Decision("redeem_bind_atomically") {
    title = "bind 码原子兑换"
    statement = "bind 码的校验、创建绑定和作废在同一个写事务内完成。"
    rationale = "两个会话同时兑换同一个 bind 码时，先查询后删除的两步写法会让两边都通过校验。"
    rejected_alternatives = {
        "check_then_delete": "并发兑换会产生两个绑定，internal/bridge 的并发兑换测试复现过这条路径。",
    }
    motivated_by = [ref.invariant("bind_code_redeems_once")]
    governs = [ref.component("db").operation("bind"), ref.component("db").state("bind_code"), ref.component("bridge").operation("redeem_bind")]
}

ael.Decision("feishu_sdk_enters_by_two_doors") {
    title = "飞书 SDK 的两个引入点"
    statement = "运行期的飞书调用只在 internal/lark；应用注册流程例外，放在 internal/cli。"
    rationale = "rex-lark init 负责创建应用并把凭据交给用户，此时还没有 app secret；把它放进 internal/lark，会让负责运行期的包同时承担交互流程。"
    description = "internal/cli/cli.go 直接 import oapi-sdk-go/v3/scene/registration。长连接、事件分发和 REST 都在 internal/lark。其他包不得 import 该 SDK。"
    rejected_alternatives = {
        "wrap_registration_in_lark": "internal/lark 要为一个用不到 app secret 的流程再开一个出口，包的职责反而变得模糊。",
        "cli_calls_raw_http": "注册流程的轮询、按租户切换域名和状态回调都需要重新实现。",
    }
    governs = [ref.component("cli"), ref.component("lark"), ref.component("bridge")]
}

ael.Decision("os_exec_not_a_package_rule") {
    title = "不以包级规则限制 os/exec"
    statement = "不把 os/exec 限制在 internal/rex；其他包里以子进程调用外部命令的合法用途保持不变。"
    rationale = "os/exec 在三个包的五个文件中都有用途：internal/rex 运行事件流和注入，internal/bridge 用 ps 读取内存并用 exec.LookPath 查找 rex，internal/cli 调用 launchctl。按包禁止会把它们一并禁掉。"
    rejected_alternatives = {
        "forbid_os_exec_outside_rex": "现有代码立即出现 5 处违禁，该规则只能依赖豁免维持。",
    }
    governs = [ref.component("rex"), ref.component("bridge"), ref.component("cli")]
}

ael.Decision("rest_has_one_exit") {
    title = "REST 单一出口"
    statement = "bridge 自身发起的飞书 REST 调用全部经 internal/lark/rest.go 发出。"
    rationale = "重试、tenant token 刷新、超时和 multipart 流式正文集中在一处，调用阻塞时才能给出一致的结果。"
    rejected_alternatives = {
        "call_sdk_http_directly": "重试、tenant token 刷新和超时会出现多套实现，阻塞的调用没有一致的处理。",
    }
    governs = [ref.component("lark"), ref.component("lark").operation("upload")]
}

# ---------- 假设 ----------

ael.Assumption("feishu_redelivers_failed_events") {
    title = "处理失败的事件会被飞书重投"
    statement = "handler 返回错误的事件，飞书会重新投递。"
    description = "SDK 在 handler 返回 error 时回应 500；之后是否重投由飞书决定，本仓库未验证。"
    if_broken = "启动期被挂起且溢出的事件会丢失，对应的消息不会进入终端。"
}

ael.Assumption("root_state_moves_after_submit") {
    title = "提交后 7501 根状态变化"
    statement = "回车提交后终端的 7501 根状态会变化，事件流先于轮询给出提交证据。"
    if_broken = "每次注入退化为每 600 ms 轮询 program_status 和 capture，一次注入多出几次 rex 调用。"
}

ael.Assumption("events_go_to_one_connection") {
    title = "事件只投递到单条长连接"
    statement = "飞书把一个应用的事件只投递给一条长连接；同一台机器只允许一个 bridge。"
    description = "启动时先探测 socket，已有 bridge 应答则拒绝启动。"
    if_broken = "同机多实例或两机共用同一个 app 时事件被分摊，注入会重复或遗漏。"
}
