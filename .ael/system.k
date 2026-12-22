import ael
import ael.impl
import ael.ref

# ---------- 外部依赖 ----------

ael.Component("feishu_sdk") {
    external = True
    title = "飞书官方 Go SDK"
    statement = "oapi-sdk-go 提供飞书长连接、事件分发和扫码建应用的流程。"
    description = "仓库只直接依赖它的 ws、event/dispatcher、core、service/im/v1 和 scene/registration 子包。"
}

ael.Component("sqlite_driver") {
    external = True
    title = "纯 Go 的 SQLite 驱动"
    statement = "modernc.org/sqlite 让 bridge 不带 C 工具链也能构建。"
    description = "只有 internal/db 打开数据库；其他包一律不直接依赖驱动。"
}

ael.Component("qrterminal") {
    external = True
    title = "终端二维码"
    statement = "qrterminal 在终端里画出 rex-lark init 的扫码链接。"
}

# ---------- 内部包，按依赖从上到下 ----------

ael.Component("entry") {
    runtime = "同一个二进制里的 main 包"
    title = "程序入口"
    statement = "cmd/rex-lark 先把新建文件的权限收紧，再把退出码交给命令行。"
    description = "入口只做两件事：syscall.Umask(0077)，然后 os.Exit(cli.Main(...))。"
    uses = [ref.component("cli")]
    forbids = [ref.component("bridge"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("cli") {
    runtime = "同一个二进制里的包，每个子命令一次进程"
    title = "命令行"
    statement = "internal/cli 解析参数、打印结果，并把要发的东西经 socket 交给正在运行的 bridge。"
    description = "子命令有 init、skill install、bind、listen、start、status、monitor、bindings、profile、send、reply、notify、launchd。bind 和 bindings 直接读写状态库；reply 和 notify 只走 socket，不直接写库。"
    uses = [
        ref.component("bridge"), ref.component("config"), ref.component("profiles"), ref.component("rex"), ref.component("db"),
        ref.component("jstext"), ref.component("lark"), ref.component("assets"), ref.component("feishu_sdk"), ref.component("qrterminal"),
    ]
    forbids = [ref.component("sqlite_driver")]
    consumes = [ref.interface("local_socket_v1")]
    implements = [ref.interface("local_socket_v1")]
}

ael.Component("bridge") {
    runtime = "常驻进程，每个身份一条飞书长连接"
    satisfies = [ref.requirement("one_machine_many_identities"), ref.requirement("compatible_with_1x")]
    title = "bridge 本体"
    statement = "internal/bridge 决定哪些话进哪个终端、哪些状态发到哪个会话，并在上面跑着本机 socket。"
    description = "bridge.go 是编排，serve.go 负责装配和退出码，server.go 和 client.go 是本机 socket 的两端，stream.go 是 stream 绑定的注册表。"
    uses = [ref.component("rex"), ref.component("lark"), ref.component("db"), ref.component("config"), ref.component("jstext"), ref.component("profiles")]
    forbids = [
        ref.component("cli"),
        ael.Forbid(ref.component("feishu_sdk")) { per = [ref.decision("feishu_sdk_enters_by_two_doors")] },
        ref.component("sqlite_driver"),
    ]
    implements = [ref.interface("local_socket_v1")]
}

ael.Component("lark") {
    runtime = "同一个二进制里的包，由 bridge 装配"
    title = "飞书这一侧"
    statement = "internal/lark 负责长连接、事件到消息的转换、REST 调用、上传和附件下载。"
    description = "rest.go 是 REST 的唯一出口，重试、换 token 和超时都在这里；transport.go 装配 oapi-sdk-go 的 ws；upload.go 和 resources.go 走流，不把文件读进内存。"
    uses = [ref.component("feishu_sdk"), ref.component("jstext")]
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("rex"), ref.component("db"), ref.component("sqlite_driver")]
}

ael.Component("rex") {
    runtime = "同一个二进制里的包，调用外部 rex 命令行"
    title = "Rex 适配"
    statement = "internal/rex 是唯一执行 rex 命令行的包，负责事件流、注入配方和截屏。"
    description = "rex.go 拉起 rex events 并在断线后重连；terminal.go 是注入配方；capture.go 清洗截屏尾部。"
    uses = [ref.component("jstext")]
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
    consumes = [ref.interface("rex_cli")]
}

ael.Component("db") {
    runtime = "同一个二进制里的包，只有一个进程会写"
    uses = [ref.component("sqlite_driver")]
    title = "状态库"
    statement = "internal/db 用一个 SQLite 文件保存绑定、待兑换的码、设置和待补发的卡片。"
    description = "Store.Bind 是产生绑定的唯一入口。写操作在进程内排队，跨进程靠 busy_timeout(5000)。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("feishu_sdk")]
    implements = [ref.interface("state_db_v4")]
}

ael.Component("profiles") {
    runtime = "同一个二进制里的包"
    satisfies = [ref.requirement("one_machine_many_identities"), ref.requirement("compatible_with_1x")]
    title = "第二身份"
    statement = "internal/profiles 保存默认身份之外每个 bot 的名字和凭据。"
    description = "凭据在 ~/.config/rex-lark/profiles.json，权限 0600。"
    uses = [ref.component("config")]
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("config") {
    runtime = "同一个二进制里的包"
    title = "配置"
    statement = "internal/config 读写非敏感的 config.json，每个键都有默认值。"
    description = "密钥只从环境变量读，不进这个文件。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("profiles"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("jstext") {
    runtime = "同一个二进制里的包"
    title = "JavaScript 的文本语义"
    statement = "internal/jstext 保存 1.x 从 JavaScript 继承的空白与 trim 规则。"
    description = "JavaScript 的空白字符比 Go 的多，文字处理要和 1.x 一致就得用这里的字符集。"
    forbids = [ref.component("bridge"), ref.component("cli"), ref.component("lark"), ref.component("rex"), ref.component("db"), ref.component("profiles"), ref.component("config"), ref.component("feishu_sdk"), ref.component("sqlite_driver")]
}

ael.Component("assets") {
    runtime = "同一个二进制里的根包"
    title = "内嵌资源"
    statement = "根目录的 assets 包在构建时把 skill/SKILL.md 编进二进制。"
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
    compatibility = "路由和 JSON 形状与 1.x 相同"
    delivery = "本机 Unix socket，请求体不超过 64 KiB"
    title = "本机 socket 接口 v1"
    statement = "命令行经本机 Unix socket 把回复、通知和 monitor 开关交给正在运行的 bridge。"
    description = "GET /v1/status、POST /v1/send、POST /v1/monitor、GET /v1/inbound（一行一帧的流）、POST /v1/unbind。socket 文件权限 0600。"
}

ael.Interface("state_db_v4") {
    mechanism = "format"
    compatibility = "schema v4，与 1.x 的 Bun 实现互相可读"
    delivery = "~/.config/rex-lark/state.db，WAL 模式"
    title = "状态库 v4"
    statement = "状态库用一张 SQLite 文件保存绑定、待兑换的码、设置和待补发的卡片。"
    description = "表有 bindings、pending_binds、settings、block_state、outbox。版本记在 PRAGMA user_version。"
}

ael.Interface("rex_cli") {
    mechanism = "api"
    compatibility = "随 Rex 版本变化，字段以实测为准"
    delivery = "子进程调用 rex 命令行"
    title = "Rex 命令行"
    statement = "bridge 通过 rex 命令行读终端状态、打字、回车和截屏。"
    description = "rex events --all --json 是 NDJSON 事件流。rex send 只打字，提交优先用 rex send --submit，旧版 rex 回退到等待后 send-key enter。rex capture 取截屏尾部。"
}

# ---------- 需求 ----------

ael.Requirement("chat_text_reaches_tab") {
    title = "群里的话进入绑定的终端"
    statement = "绑定会话里的每句话不用 @ 就进入对应的终端，其他终端完全静默。"
    description = "群或私聊都可以绑定。图片和文件先下载到 inbox，路径随文字一起注入。"
}

ael.Requirement("tab_state_reaches_chat") {
    title = "终端状态到达会话"
    statement = "被绑定终端的 agent 卡住时，会话里收到一张带截屏尾部的卡片。"
    description = "从飞书发起的轮次结束必发一行 Done；本地发起的轮次只有 monitor on 时才发。"
}

ael.Requirement("agent_replies_from_tab") {
    title = "agent 在终端里回群"
    statement = "agent 用 rex-lark reply 把回答作为引用回复发回本终端绑定的会话。"
    description = "rex-lark notify 发顶层卡片，两者都支持 --file 发图片和文件。"
}

ael.Requirement("processes_without_terminal") {
    title = "不在终端里的进程也能收发"
    statement = "守护进程和脚本可以用 stream 绑定收消息，并用 rex-lark reply --chat 回复。"
}

ael.Requirement("one_machine_many_identities") {
    title = "一机一 bot，可加身份"
    statement = "一台机器默认一个 bot，需要第二个身份时加 profile，绑定按身份分开。"
}

ael.Requirement("compatible_with_1x") {
    title = "1.x 留下的东西原样可用"
    statement = "1.x 的 Bun 实现写下的状态库、配置、socket 路由和命令行参数都继续可用。"
    description = "listen 的退出码是 0、2、3。发到飞书的内容由 golden 守着。"
}

# ---------- 操作：各个包的边界入口 ----------

ael.Operation(ref.component("entry"), "main") {
    title = "进程入口"
    statement = "入口把新建文件的权限收紧，并把命令行的返回值作为进程退出码。"
    description = "先 syscall.Umask(0077)，再 os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))。"
}

ael.Operation(ref.component("cli"), "bind") {
    title = "铸造 bind 码"
    statement = "rex-lark bind 在目标终端里铸一个一次性码，群里用它完成绑定。"
    description = "先清掉过期的码，再铸 6 位码，默认 10 分钟内有效，--ttl 可改。--home 表示兑换后把该会话设为主渠道；--mode stream --label 铸的是不指向终端的码。"
    calls = [ref.component("db").operation("pending_bind_add")]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
}

ael.Operation(ref.component("cli"), "reply") {
    interface = ref.interface("local_socket_v1")
    title = "agent 回群"
    statement = "rex-lark reply 和 notify 把文字与文件经 socket 交给 bridge，自己不写库。"
    description = "在本终端里运行时按 REX_BLOCK 找绑定；stream 绑定用 --chat。--to 指定渠道，不填时回复回到最近一条入站消息所在的渠道。bridge 的拒绝原样打印，退出码 1。"
    calls = [ref.component("bridge").operation("send_from_agent")]
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("cli"), "listen") {
    interface = ref.interface("local_socket_v1")
    title = "stream 绑定的接收端"
    statement = "rex-lark listen 把一个会话的消息一行一条 JSON 写到 stdout。"
    description = "桥重启时按退避重连：撑过 10 秒的流断了立刻重连，10 秒内就断的从 1 秒起翻倍等待，最长 30 秒。"
    calls = [ref.component("bridge").operation("stream_inbound")]
    errors = {
        "0": "绑定解除，收到 {\"type\":\"end\"} 帧",
        "2": "会话不是 stream 绑定，或没带 --chat",
        "3": "这个 stream 绑定已有另一个监听者",
    }
    satisfies = [ref.requirement("processes_without_terminal"), ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("bridge"), "inbound") {
    title = "入站路由与注入"
    statement = "bridge 把绑定会话的消息注入对应终端，命令和未绑定的会话在这里分流。"
    description = "bot 自己发的消息丢弃；@ 的是本桥另一个身份则忽略。第一个词是命令就走命令，未绑定的会话只应答 bind 和 help。附件先下载到 inbox，再和文字拼成一行注入。成功后贴 OK 反应；失败回复「注入失败」和原因；终端已退出就解除它的绑定。"
    calls = [ref.component("lark").operation("fetch_resources"), ref.component("rex").operation("inject")]
    preserves = [ref.invariant("chat_text_is_untrusted")]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
}

ael.Operation(ref.component("bridge"), "stream_inbound") {
    title = "stream 绑定的入站"
    statement = "bridge 把 stream 绑定的消息打包成帧推给监听者，没有监听者时先缓存。"
    description = "文本保留换行，只剥掉 @ 和控制字符；附件下载到 inbox 后给出路径。缓存最近 50 条、保留 30 分钟，监听者上线先补发。解除绑定时发 end 帧。同一时刻只允许一个监听者。"
    satisfies = [ref.requirement("processes_without_terminal")]
}

ael.Operation(ref.component("bridge"), "status_event") {
    title = "状态事件到卡片"
    statement = "bridge 只对被绑定终端的状态发卡片，并在发送前合并和延后。"
    description = "只看绑定终端。进入 working 记一轮的开始。对账来的 done 永不通知，已通知过的状态不重发。一般状态防抖 800 ms；blocked 要持续 30 秒才发，期间恢复就不发。Done 只发给飞书发起的轮次，或 monitor on 时的本地轮次。卡片发不出去就进 outbox。"
    calls = [ref.component("db").operation("outbox_add")]
    satisfies = [ref.requirement("tab_state_reaches_chat")]
}

ael.Operation(ref.component("bridge"), "flush_outbox") {
    title = "补发卡片"
    statement = "bridge 每 15 秒补发一轮发不出去的卡片，超过 30 分钟的放弃。"
    description = "补发前再核对一次绑定：会话已换绑或解绑的卡片直接删掉，不让旧截屏发到新绑定。"
    calls = [ref.component("db").operation("outbox_remove"), ref.component("db").operation("outbox_drop_expired")]
}

ael.Operation(ref.component("bridge"), "send_from_agent") {
    interface = ref.interface("local_socket_v1")
    title = "接收 agent 的发送请求"
    statement = "bridge 在 socket 上接收回复和通知，按发起终端的绑定选身份和渠道。"
    description = "ParseSendRequest 是唯一检查请求形状的地方。--chat 只对 stream 绑定有效。reply 不带 --to 时回到 30 分钟内最近一条入站消息所在的渠道，否则主渠道；绑了多个渠道又没设主渠道就拒绝，不猜。发出后 60 秒内不再叠 Done，并撤掉被回复消息上的 OK 反应。"
    calls = [ref.component("lark").operation("upload")]
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("bridge"), "redeem_bind") {
    title = "兑换 bind 码"
    statement = "聊天里的 bind 命令把一次性码换成绑定，换不成时说清原因。"
    description = "码无效或过期、身份不匹配都直接回复。终端码的终端已经退出时作废这个码，群原有的绑定不动。"
    calls = [ref.component("db").operation("bind"), ref.component("db").operation("pending_bind_void")]
    preserves = [ref.invariant("bind_code_redeems_once")]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
}

ael.Operation(ref.component("lark"), "on_event") {
    title = "长连接事件入口"
    statement = "internal/lark 收下飞书推来的事件，每条消息只交给 bridge 一次。"
    description = "bridge 的处理器还没装好时先把事件挂起，最多 50 个，再多就返回错误让飞书重投。按 message_id 去重，记住最近 5000 个。bot 自己发的消息丢弃。@ 替换、富文本转 Markdown 都在这里做完。"
}

ael.Operation(ref.component("lark"), "run_connection") {
    title = "维持长连接"
    statement = "internal/lark 为每个身份维持一条飞书长连接，并把健康状况交给 bridge 的看门狗。"
    description = "就绪之前出错算启动失败。就绪之后由 SDK 自己重连，次数不限。看门狗每 60 秒看一次：默认身份连续 3 次未就绪，bridge 以退出码 1 退出，由 launchd 拉起。"
}

ael.Operation(ref.component("lark"), "fetch_resources") {
    title = "下载附件"
    statement = "internal/lark 把消息里的图片和文件下载到 inbox，边落盘边看大小。"
    description = "声明的 Content-Length 超过 20 MiB 直接拒绝；没声明的经 io.LimitReader 在 20 MiB + 1 字节处截断并删掉临时文件。文件权限 0600。inbox 保留 7 天、总量不超过 inboxMaxBytes，每天 03:00 清一次，下载后也会清一次。"
    effects = ["io", "blocking"]
    preserves = [ref.invariant("small_resident_heap")]
}

ael.Operation(ref.component("lark"), "upload") {
    title = "流式上传"
    statement = "internal/lark 把本地文件以流的方式上传到飞书，再发成图片或文件消息。"
    description = "multipart 正文经 io.Pipe 边读边发，文件在每次尝试时重新打开。图片不超过 10 MiB，文件不超过 30 MiB，一次最多 4 个。"
    effects = ["io", "blocking"]
    preserves = [ref.invariant("small_resident_heap")]
}

ael.Operation(ref.component("rex"), "inject") {
    interface = ref.interface("rex_cli")
    title = "往终端里注入一行"
    statement = "internal/rex 把一行可打印文字打进终端并确认已经提交。"
    description = "先剥掉控制字符、把制表符换成空格、压成一行。同一终端的注入串行进行。打字前并发查三样：终端还在不在、7501 根记录、前台进程；发起绑定的 agent 已不是前台进程就不注入，免得文字落进 shell。优先用 rex send --submit，旧版 rex 回退到打字、等 1200 ms、send-key enter。提交证据先听事件流，沉默才轮询，草稿还在就再按一次回车。"
    effects = ["blocking", "io"]
    preserves = [ref.invariant("chat_text_is_untrusted")]
}

ael.Operation(ref.component("db"), "pending_bind_add") {
    title = "记下一个 bind 码"
    statement = "internal/db 保存码、身份、模式、终端和过期时间。"
    description = "过期时间默认是铸码后的 10 分钟。"
    writes = [ref.component("db").state("bind_code")]
}

ael.Operation(ref.component("db"), "pending_bind_void") {
    title = "作废 bind 码"
    statement = "internal/db 删掉一个码，或清掉所有过期的码。"
    description = "铸码时、群里发 bind 时、查状态时都会顺手清一遍过期的码。"
    writes = [ref.component("db").state("bind_code")]
}

ael.Operation(ref.component("db"), "bind") {
    title = "建立绑定"
    statement = "internal/db 在一个写事务里核对 bind 码、建立绑定并作废这个码。"
    description = "核对的是码还在、身份一致、没过期、铸码时间和终端都没变。绑定规则：一个身份下一个会话恰好一个绑定，换模式要先 unbind，一个终端只属于一个身份。换绑时顺手清掉该会话待补发的卡片。rex-lark bindings add 不带码，只走绑定规则。"
    writes = [ref.component("db").state("binding"), ref.component("db").state("bind_code"), ref.component("db").state("outbox_card")]
    preserves = [ref.invariant("bind_code_redeems_once"), ref.invariant("schema_v4_stays_readable")]
    satisfies = [ref.requirement("compatible_with_1x")]
}

ael.Operation(ref.component("db"), "outbox_add") {
    title = "卡片入队"
    statement = "internal/db 只在绑定没变时把发不出去的卡片记进 outbox。"
    description = "入队时核对会话仍绑在卡片对应的那次绑定上。Done 卡不补发，不入队。"
    writes = [ref.component("db").state("outbox_card")]
}

ael.Operation(ref.component("db"), "outbox_remove") {
    title = "卡片出队"
    statement = "internal/db 删掉一张已经发出或不再该发的卡片。"
    writes = [ref.component("db").state("outbox_card")]
}

ael.Operation(ref.component("db"), "outbox_drop_expired") {
    title = "放弃过期的卡片"
    statement = "internal/db 删掉入队超过 30 分钟的卡片。"
    writes = [ref.component("db").state("outbox_card")]
}

# ---------- 状态 ----------

ael.State(ref.component("db"), "binding") {
    form = "store"
    persistence = "disk"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "写在一个事务里，跨进程靠 busy_timeout 排队"
    title = "绑定关系"
    statement = "bindings 表保存会话与终端或 stream 进程的对应关系，按身份分开。"
    description = "inject 绑定指向一个 Rex 终端；stream 绑定不指向终端，由 rex-lark listen 的进程服务。只经 internal/db 的 Store 方法读写，Store.Bind 是产生绑定的唯一入口。"
    preserves = [ref.invariant("schema_v4_stays_readable")]
}

ael.State(ref.component("db"), "bind_code") {
    form = "store"
    persistence = "disk"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "核对、建绑定、作废码在同一个写事务里"
    phases = ["待兑换", "已兑换", "已作废"]
    transitions = [
        ael.Transition {
            from = "待兑换"
            to = "已兑换"
            via = [ref.component("db").operation("bind")]
            condition = "码还在、身份一致、没过期，并且绑定规则允许"
        }
        ael.Transition {
            from = "待兑换"
            to = "已作废"
            via = [ref.component("db").operation("pending_bind_void")]
            condition = "发起 bind 的终端已退出，或码超过了 10 分钟"
        }
    ]
    title = "待兑换的 bind 码"
    statement = "pending_binds 表保存铸出来还没兑换的一次性码。"
    description = "6 位，默认 10 分钟内有效。兑换或作废后这一行就删掉，表里只有待兑换的码。"
    preserves = [ref.invariant("bind_code_redeems_once")]
}

ael.State(ref.component("db"), "outbox_card") {
    form = "store"
    persistence = "disk"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "补发前核对绑定，绑定已变的卡片不再发"
    phases = ["待发", "已发出", "已放弃"]
    transitions = [
        ael.Transition {
            from = "待发"
            to = "已发出"
            via = [ref.component("db").operation("outbox_remove")]
            condition = "补发成功，或者会话的绑定已经变了"
        }
        ael.Transition {
            from = "待发"
            to = "已放弃"
            via = [ref.component("db").operation("outbox_drop_expired")]
            condition = "入队超过 30 分钟"
        }
    ]
    title = "待补发的卡片"
    statement = "outbox 表保存发不出去的 blocked 和 error 卡片，等网络恢复后补发。"
    description = "每 15 秒试一次。Done 卡不入队。"
}

ael.State(ref.component("lark"), "connection") {
    form = "model"
    persistence = "memory"
    access = "owner_only"
    concurrency = "single_owner"
    phases = ["未就绪", "已连接", "重连中", "启动失败"]
    transitions = [
        ael.Transition {
            from = "未就绪"
            to = "已连接"
            via = [ref.component("lark").operation("run_connection")]
            condition = "SDK 回调 WithOnReady"
        }
        ael.Transition {
            from = "已连接"
            to = "重连中"
            via = [ref.component("lark").operation("run_connection")]
            condition = "连接断开，SDK 回调 WithOnReconnecting"
        }
        ael.Transition {
            from = "重连中"
            to = "已连接"
            via = [ref.component("lark").operation("run_connection")]
            condition = "SDK 回调 WithOnReconnected，重连次数加一"
        }
        ael.Transition {
            from = "未就绪"
            to = "启动失败"
            via = [ref.component("lark").operation("run_connection")]
            condition = "就绪之前出错，Start 返回错误"
        }
    ]
    title = "飞书长连接的健康状况"
    statement = "internal/lark 在内存里记着每条长连接是否连着、重连过几次和最后一次的错误。"
    description = "rex-lark status 的「连接」一行和 bridge 的看门狗看的都是它。"
}

# ---------- 核心链路 ----------

ael.Flow("inbound_to_terminal") {
    mode = "pipeline"
    trigger = ref.component("lark").operation("on_event")
    title = "飞书消息进入终端"
    statement = "一条飞书消息经过去重、路由和附件下载，最后作为一行文字进入绑定的终端。"
    steps = [
        ael.Step(ref.component("lark").operation("on_event")) {
            action = "按 message_id 去重；bridge 还没装好处理器时先把事件挂起，最多 50 个。"
        }
        "bot 自己发的消息丢弃；@ 的是本桥另一个身份的 bot 也忽略。"
        ael.Step(ref.component("bridge").operation("inbound")) {
            action = "第一个词是命令就走命令；未绑定的会话只应答 bind 和 help；stream 绑定转给监听者。"
        }
        ael.Step(ref.component("lark").operation("fetch_resources")) {
            action = "把图片和文件下载到 inbox，单个不超过 20 MiB，再把路径拼进文字。"
        }
        ael.Step(ref.component("rex").operation("inject")) {
            action = "剥掉控制字符压成一行，带上来源前缀打进终端，并确认已经提交。"
        }
        "注入成功就给那条消息贴 OK 反应；失败回复「注入失败」和原因；终端已退出则解除它的绑定。"
    ]
    satisfies = [ref.requirement("chat_text_reaches_tab")]
    preserves = [ref.invariant("chat_text_is_untrusted")]
}

ael.Flow("agent_reply_to_chat") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("reply")
    title = "agent 的回答回到群"
    statement = "agent 在终端里运行 rex-lark reply，文字和文件经本机 socket 由 bridge 发到绑定的会话。"
    steps = [
        ael.Step(ref.component("cli").operation("reply")) {
            action = "把文字、渠道和文件路径打包成请求，POST /v1/send；自己不碰状态库。"
        }
        ael.Step(ref.component("bridge").operation("send_from_agent")) {
            action = "ParseSendRequest 检查形状，按终端找绑定，再定发到哪个渠道。"
        }
        ael.Step(ref.component("lark").operation("upload")) {
            action = "图片不超过 10 MiB、文件不超过 30 MiB、一次最多 4 个，边读边传。"
        }
        "不带文件时，文字发成引用回复，引用的是 30 分钟内最近一条入站消息；带文件或 notify 时发成顶层卡片。"
        "发出后撤掉被回复消息上的 OK 反应，并让 60 秒内的 Done 不再叠加。"
    ]
    satisfies = [ref.requirement("agent_replies_from_tab")]
    preserves = [ref.invariant("small_resident_heap")]
}

ael.Flow("bind_redeem") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("bind")
    title = "bind 码的单次兑换"
    statement = "目标终端里铸出的 bind 码在群里兑换成绑定，同一个码只能兑换一次。"
    steps = [
        ael.Step(ref.component("cli").operation("bind")) {
            action = "在目标终端里运行，清掉过期的码，铸一个 6 位码，默认 10 分钟内有效。"
        }
        "用户在群里对这个身份的 bot 发 bind <id>，不用 @。"
        ael.Step(ref.component("bridge").operation("redeem_bind")) {
            action = "查这个码：无效、过期或身份不符直接回复原因；终端码的终端已退出就作废它。"
        }
        ael.Step(ref.component("db").operation("bind")) {
            action = "同一个写事务里再核对一次码，建立绑定，作废码，必要时设为主渠道。"
        }
        "回复「已绑定」；这个终端的 blocked 和 Done 从此发到这个会话。"
    ]
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("compatible_with_1x")]
    preserves = [ref.invariant("bind_code_redeems_once")]
}

ael.Flow("listen_stream") {
    mode = "recovery"
    trigger = ref.component("cli").operation("listen")
    recovers = [ref.component("cli").operation("listen")]
    title = "stream 绑定的接收端"
    statement = "监听进程从本机 socket 读 stream 绑定的消息，桥重启时自动重连，绑定结束时以退出码 0 退出。"
    steps = [
        ael.Step(ref.component("cli").operation("listen")) {
            action = "连上 GET /v1/inbound，先收 hello 帧，再收缓存的和实时的 message 帧，一行一条写到 stdout。"
        }
        ael.Step(ref.component("bridge").operation("stream_inbound")) {
            action = "有监听者就推帧；没有就缓存最近 50 条、保留 30 分钟；解除绑定时发 end 帧。"
        }
        "桥不可达时按退避重连：撑过 10 秒的流立刻重连，10 秒内就断的从 1 秒起翻倍，最长 30 秒。"
        "收到 end 帧退出 0；会话不是 stream 绑定退出 2；这个绑定已有另一个监听者退出 3。"
    ]
    satisfies = [ref.requirement("processes_without_terminal"), ref.requirement("compatible_with_1x")]
}

# ---------- 不变量 ----------

ael.Invariant("small_resident_heap") {
    category = "budget"
    title = "常驻进程的堆只有几 MiB"
    statement = "bridge 常驻时只长期持有几 MiB 的堆，上传和下载不占这块内存。"
    description = "启动路径之外不长期持有大对象，也不给每个事件留无界的缓存。internal/lark/stream_rss_test.go 看 TotalAlloc 的增量。"
    scope = [ref.component("lark"), ref.component("bridge")]
}

ael.Invariant("schema_v4_stays_readable") {
    category = "consistency"
    title = "状态库 v4 原样可读"
    statement = "1.x 的 Bun 实现写下的 state.db v4 被原样打开，表结构不变。"
    description = "版本记在 PRAGMA user_version，比 v4 新的库拒绝打开。"
    scope = [ref.component("db")]
}

ael.Invariant("bind_code_redeems_once") {
    category = "consistency"
    title = "bind 码只兑换一次"
    statement = "同一个 bind 码被并发兑换时最多产生一个绑定。"
    scope = [ref.component("bridge"), ref.component("db")]
}

ael.Invariant("chat_text_is_untrusted") {
    category = "security"
    title = "飞书文字进终端前先洗净"
    statement = "飞书发来的文字在进入终端前被剥成一行可打印字符。"
    description = "终端把文字当按键收，一个 Ctrl-C、ESC 或换行就是一次按键。"
    scope = [ref.component("lark"), ref.component("bridge"), ref.component("rex")]
}

impl.Bind(ref.invariant("chat_text_is_untrusted")) {
    unverified = [impl.Gap { reason = "由 internal/rex/terminal_test.go 的注入测试守着；零 pin 原型不绑定 verifier。" }]
}

impl.Bind(ref.invariant("small_resident_heap")) {
    unverified = [impl.Gap { reason = "由 internal/lark/stream_rss_test.go 按 TotalAlloc 增量守着；零 pin 原型不绑定 verifier。" }]
}

impl.Bind(ref.invariant("schema_v4_stays_readable")) {
    unverified = [impl.Gap { reason = "由 internal/db/db_test.go 打开 Bun 版写下的 v4 库来守；零 pin 原型不绑定 verifier。" }]
}

impl.Bind(ref.invariant("bind_code_redeems_once")) {
    unverified = [impl.Gap { reason = "由 internal/bridge/bridge_test.go 的并发兑换用例守着；零 pin 原型不绑定 verifier。" }]
}

# ---------- 决策 ----------

ael.Decision("files_stream_not_buffer") {
    title = "文件走流，不整块缓冲"
    statement = "上传和下载都边读边传，不把文件整个读进内存。"
    rationale = "常驻进程的堆只有几 MiB，20 到 30 MiB 的附件一旦进内存，常驻内存的目标就守不住。"
    rejected_alternatives = {
        "read_file_into_memory": "一个 30 MiB 的文件就是 30 MiB 的堆，internal/lark/stream_rss_test.go 按 TotalAlloc 增量的断言会失败。",
    }
    motivated_by = [ref.invariant("small_resident_heap")]
    governs = [ref.component("lark").operation("upload"), ref.component("lark").operation("fetch_resources")]
}

ael.Decision("inject_one_printable_line") {
    title = "注入前剥成一行"
    statement = "进终端的文字先被剥掉控制字符并压成一行。"
    rationale = "终端把文字当按键收。一个 Ctrl-C、ESC 或换行就会打断 agent，或者被当成一条命令执行。"
    rejected_alternatives = {
        "trust_chat_text": "飞书发来的文字不可信，控制字符会原样变成按键。",
        "escape_in_bridge": "在 bridge 层再剥一遍就有两份规则，只有 internal/rex 这一个出口才守得住。",
    }
    motivated_by = [ref.invariant("chat_text_is_untrusted")]
    governs = [ref.component("rex").operation("inject"), ref.component("bridge").operation("inbound")]
}

ael.Decision("redeem_bind_atomically") {
    title = "bind 码原子兑换"
    statement = "bind 码的核对、建绑定和作废在同一个写事务里完成。"
    rationale = "两个会话同时兑换同一个码时，先查后删的两步写法会让两边都通过检查。"
    rejected_alternatives = {
        "check_then_delete": "并发兑换能产生两个绑定，internal/bridge 的并发兑换测试复现过这条路径。",
    }
    motivated_by = [ref.invariant("bind_code_redeems_once")]
    governs = [ref.component("db").operation("bind"), ref.component("db").state("bind_code"), ref.component("bridge").operation("redeem_bind")]
}

ael.Decision("feishu_sdk_enters_by_two_doors") {
    title = "飞书 SDK 从两个包进入"
    statement = "运行期的飞书调用只在 internal/lark，扫码建应用的流程例外放在 internal/cli。"
    rationale = "rex-lark init 负责建应用并把凭据交给用户，那时还没有 app secret；把它放进 internal/lark，会让负责运行期的包背上交互流程。"
    description = "internal/cli/cli.go 直接 import oapi-sdk-go/v3/scene/registration。长连接、事件分发和 REST 都在 internal/lark。其余包都不得 import 这个 SDK。"
    rejected_alternatives = {
        "wrap_registration_in_lark": "internal/lark 要为一个用不到 app secret 的流程再开一个出口，包的职责反而模糊。",
        "cli_calls_raw_http": "扫码流程的轮询、按租户换域名和状态回调都得自己重写一遍。",
    }
    governs = [ref.component("cli"), ref.component("lark"), ref.component("bridge")]
}

ael.Decision("os_exec_not_a_package_rule") {
    title = "os/exec 不按包禁"
    statement = "不把 os/exec 限制在 internal/rex，其他包里起子进程的合法用途照旧。"
    rationale = "os/exec 在三个包的五个文件里都有用途：internal/rex 跑事件流和注入，internal/bridge 用 ps 读内存并用 exec.LookPath 找 rex，internal/cli 调 launchctl。按包禁会把这些一起禁掉。"
    rejected_alternatives = {
        "forbid_os_exec_outside_rex": "现有代码立刻有 5 处违禁，这条规则只能靠豁免活着。",
    }
    governs = [ref.component("rex"), ref.component("bridge"), ref.component("cli")]
}

ael.Decision("rest_has_one_exit") {
    title = "REST 只有一个出口"
    statement = "bridge 自己发起的飞书 REST 调用都从 internal/lark/rest.go 出去。"
    rationale = "重试、换 token、超时和 multipart 的流式正文集中在一处，卡住的一次调用才有一致的答案。"
    rejected_alternatives = {
        "call_sdk_http_directly": "重试、换 token 和超时会出现多份实现，卡住的一次调用没有一致的答案。",
    }
    governs = [ref.component("lark"), ref.component("lark").operation("upload")]
}

# ---------- 假设 ----------

ael.Assumption("feishu_redelivers_failed_events") {
    title = "处理失败的事件会被重投"
    statement = "处理器返回错误的事件，飞书会重新投递。"
    description = "SDK 在 handler 返回 error 时回 500；之后是否重投由飞书决定，本仓库没有验证过。"
    if_broken = "启动期被挂起又溢出的事件会丢，对应的那几句群消息不会进终端。"
}

ael.Assumption("root_state_moves_after_submit") {
    title = "提交后根状态会变"
    statement = "回车提交之后终端的 7501 根状态会变，事件流比轮询先给出提交证据。"
    if_broken = "每次注入退回每 600 ms 轮询 program_status 和 capture，一次注入多出几次 rex 调用。"
}

ael.Assumption("events_go_to_one_connection") {
    title = "事件只投给一条连接"
    statement = "飞书把一个应用的事件只投给一条长连接，同机只允许一个 bridge。"
    description = "启动时先探测 socket，已经有 bridge 在应答就拒绝启动。"
    if_broken = "同机多开或两机共用一个 app 时事件被分摊，注入会重复或漏掉。"
}
