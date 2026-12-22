import ael
import ael.impl
import ael.ref

# ---------- bridge 的四个叶子：按 internal/bridge 的文件级依赖分层 ----------

ael.Component("bridge_kernel") {
    parent = ref.component("bridge")
    visibility = "internal"
    consumes = [ref.interface("rex_api"), ref.interface("chat_message_shapes"), ref.interface("state_db_v4")]
    uses = [
        ael.Use(ref.component("db")) { purpose = "Store 是 db.Store 的别名，端口用它声明自己读写谁" via = [ref.interface("state_db_v4")] }
        ael.Use(ref.component("rex")) { purpose = "RexCLI 端口的签名用 rex 的 InspectResult、ProgramStatus 和 ProcessInfo" via = [ref.interface("rex_api")] }
        ael.Use(ref.component("jstext")) { purpose = "空白字符集与 trim 与 1.x 一致" }
        ael.Use(ref.component("lark_events")) { purpose = "端口签名里的 InboundMessage 与 CardSpec" via = [ref.interface("chat_message_shapes")] }
        ael.Use(ref.component("lark_rest")) { purpose = "端口签名里的 FetchedResource、ResourceRef 和 UploadMeta" }
        ael.Use(ref.component("lark_transport")) { purpose = "HealthReporter 返回 lark 的 TransportHealth" }
    ]
    forbids = [
        ael.Forbid(ref.component(c)) { reason = "kernel 是 internal/bridge 的最底层，被其余三层引用。" } for c in ["bridge_core", "bridge_outbound", "bridge_server"]
    ]
    title = "bridge 共享内核"
    statement = "internal/bridge 的端口、文本规则和计时：Transport 等接口、入站文本规范化、bind 码生成、截屏清理和耗时跟踪。"
    description = "transport.go 定义 bridge 依赖外部世界的全部端口；text.go 是命令表、@ 处理、bind 码、RedactCodes 和 EscapeLarkMarkdown；timing.go 与 timing_cli.go 在 REX_LARK_TIMING=1 时记录每条等待路径的耗时。这四个文件不引用包内其他文件，所以单独成一层。"
}

impl.Bind(ref.component("bridge_kernel")) {
    owns = [impl.glob("internal/bridge/transport.go"), impl.glob("internal/bridge/text.go"), impl.glob("internal/bridge/timing.go"), impl.glob("internal/bridge/timing_cli.go")]
}

ael.Component("bridge_outbound") {
    parent = ref.component("bridge")
    consumes = [ref.interface("chat_message_shapes"), ref.interface("rex_api"), ref.interface("state_db_v4")]
    preserves = [ref.invariant("done_once_per_turn"), ref.invariant("bind_codes_stay_masked")]
    satisfies = [ref.requirement("tab_state_reaches_chat"), ref.requirement("operations_are_observable")]
    uses = [
        ael.Use(ref.component("bridge_kernel")) { purpose = "CleanCapture、TruncateTail、RedactCodes、EscapeLarkMarkdown 和 Trace" }
        ael.Use(ref.component("db")) { purpose = "status 文本要读 bindings、pending_binds、settings 和 home" via = [ref.interface("state_db_v4")] }
        ael.Use(ref.component("rex")) { purpose = "LiveBindings 用 InspectBlock、BlockProcess 和 ProgramStatus 判断终端还在不在" via = [ref.interface("rex_api")] }
        ael.Use(ref.component("lark_events")) { purpose = "StatusCard、NoticeCard 和 AgentMessageCard 都产出 CardSpec" via = [ref.interface("chat_message_shapes")] }
    ]
    forbids = [
        ael.Forbid(ref.component("bridge_core")) { reason = "状态文本和卡片在 Bridge 对象之下：bridge.go 引用 cards.go 与 status.go，反过来不引用。" }
        ael.Forbid(ref.component("bridge_server")) { reason = "同上，在装配之下。" }
    ]
    title = "终端状态到卡片"
    statement = "把终端状态变成会话里的卡片：轮次判定、防抖队列、卡片构造和 status 文本。"
    description = "status.go 是 ChatStatus、LocalStatus、LiveBindings 和 Trace；cards.go 是 StatusCard、NoticeCard 和 AgentMessageCard；notifyqueue.go 的 NotifyQueue 按终端防抖；turn.go 的 Turns 判定一个 Done 该不该发。status.go 引用 timing 文件，cards.go 引用 text.go，所以这一层在 kernel 之上。"
}

impl.Bind(ref.component("bridge_outbound")) {
    owns = [impl.glob("internal/bridge/status.go"), impl.glob("internal/bridge/cards.go"), impl.glob("internal/bridge/notifyqueue.go"), impl.glob("internal/bridge/turn.go")]
}

ael.Component("bridge_core") {
    parent = ref.component("bridge")
    consumes = [ref.interface("chat_transport"), ref.interface("chat_message_shapes"), ref.interface("rex_api"), ref.interface("state_db_v4")]
    preserves = [ref.invariant("chat_text_is_untrusted"), ref.invariant("bind_code_redeems_once"), ref.invariant("bind_codes_stay_masked"), ref.invariant("injection_serial_per_terminal"), ref.invariant("injection_skips_foreign_foreground"), ref.invariant("done_once_per_turn"), ref.invariant("small_resident_heap")]
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("tab_state_reaches_chat"), ref.requirement("agent_replies_from_tab"), ref.requirement("processes_without_terminal"), ref.requirement("injection_is_safe"), ref.requirement("one_machine_many_identities")]
    uses = [
        ael.Use(ref.component("bridge_kernel")) { purpose = "Transport 端口、NormalizeInboundText、ParseCommand、NewBindCode 和 Trace" }
        ael.Use(ref.component("bridge_outbound")) { purpose = "NotifyQueue、Turns、StatusCard、NoticeCard 和 AgentMessageCard" }
        ael.Use(ref.component("db")) { purpose = "绑定、bind 码、设置、终端状态和 outbox 都经 Store" via = [ref.interface("state_db_v4")] }
        ael.Use(ref.component("config")) { purpose = "防抖、模板、monitor 等行为开关" }
        ael.Use(ref.component("profiles")) { purpose = "DefaultProfile 区分默认身份" }
        ael.Use(ref.component("rex")) { purpose = "事件流、注入、截屏与并发工具 MapLimit" via = [ref.interface("rex_api")] }
        ael.Use(ref.component("jstext")) { purpose = "CleanStreamLabel 的空白规则" }
        ael.Use(ref.component("lark_events")) { purpose = "InboundMessage、CardSpec 和 jsonx 的 Obj 与 Get" via = [ref.interface("chat_message_shapes")] }
        ael.Use(ref.component("lark_rest")) { purpose = "ResourceRef、FetchedResource、ClassifyUpload 和 UploadMeta" }
        ael.Use(ref.component("lark_transport")) { purpose = "TransportHealth 与 Transport 的 Direct 实现" via = [ref.interface("chat_transport")] }
    ]
    forbids = [
        ael.Forbid(ref.component("bridge_server")) { reason = "Bridge 对象在装配之下：bridge.go、bind.go 和 stream.go 被 protocol.go、client.go、server.go 和 serve.go 引用，反过来不引用。" }
    ]
    title = "Bridge 对象 internal/bridge"
    statement = "Bridge 对象本身：事件泵、入站路由、绑定与 bind 码、stream 注册表、send、outbox 和 inbox。"
    description = "bridge.go 是枢纽，引用 outbound 与 kernel 的文件，被 protocol.go、client.go、server.go 和 serve.go 引用；bind.go（RequestBind）、inbox.go（InboxSweeper）、stream.go（StreamRegistry）和 channels.go（PickChannel）不引用 bridge.go，与它同层。"
}

impl.Bind(ref.component("bridge_core")) {
    owns = [impl.glob("internal/bridge/bridge.go"), impl.glob("internal/bridge/bind.go"), impl.glob("internal/bridge/inbox.go"), impl.glob("internal/bridge/stream.go"), impl.glob("internal/bridge/channels.go")]
}

ael.Component("bridge_server") {
    parent = ref.component("bridge")
    implements = [ref.interface("local_socket_v1"), ref.interface("chat_transport")]
    consumes = [ref.interface("chat_transport"), ref.interface("chat_message_shapes"), ref.interface("rex_api"), ref.interface("state_db_v4")]
    preserves = [ref.invariant("one_bridge_per_socket"), ref.invariant("files_owner_only")]
    satisfies = [ref.requirement("one_bridge_per_machine"), ref.requirement("operations_are_observable"), ref.requirement("compatible_with_1x")]
    uses = [
        ael.Use(ref.component("bridge_kernel")) { purpose = "Transport 端口、Store 别名和文本工具" }
        ael.Use(ref.component("bridge_core")) { purpose = "Bridge 的全部导出方法和 Deps" }
        ael.Use(ref.component("bridge_outbound")) { purpose = "StatusResponse 里的 StreamStatus，以及 Trace" }
        ael.Use(ref.component("db")) { purpose = "Open、ListBindings 和 Store 类型" via = [ref.interface("state_db_v4")] }
        ael.Use(ref.component("config")) { purpose = "config.json、凭据、InboxDir 和 SockPath" }
        ael.Use(ref.component("profiles")) { purpose = "凭据表与 DefaultProfile" }
        ael.Use(ref.component("rex")) { purpose = "ResolveRexBin、Cli、Watch 与事件类型" via = [ref.interface("rex_api")] }
        ael.Use(ref.component("lark_events")) { purpose = "Console 处理的 InboundMessage 与 CardSpec" via = [ref.interface("chat_message_shapes")] }
        ael.Use(ref.component("lark_transport")) { purpose = "NewDirect 为每个 profile 建一条长连接" via = [ref.interface("chat_transport")] }
    ]
    title = "装配与本机 socket"
    statement = "装配并运行 bridge 进程：StartBridge 与 Serve、本机 socket 的 server 与 client、请求形状、status 快照和 --dry-run 的 Console。"
    description = "serve.go 的 StartBridge 负责配置、凭据、socket 探测和退出码；server.go 的 LocalServer 在 0600 的 socket 上应答 /v1/*；client.go 是 CLI 一侧的 Client；protocol.go 是路由常量、SendRequest 与 StatusResponse；console.go 的 Console 把卡片打印到 stdout。"
}

impl.Bind(ref.component("bridge_server")) {
    owns = [impl.glob("internal/bridge/serve.go"), impl.glob("internal/bridge/server.go"), impl.glob("internal/bridge/client.go"), impl.glob("internal/bridge/protocol.go"), impl.glob("internal/bridge/console.go")]
}

# ---------- 操作：bridge_kernel ----------

ael.Operation(ref.component("bridge_kernel"), "normalize_text") {
    effects = { forbids = ["io", "blocking"] }
    preserves = [ref.invariant("chat_text_is_untrusted")]
    title = "入站文本规范化"
    statement = "StripLeadingMention、JSTrim 和 NormalizeInboundText 把一条入站文字变成 bridge 可以路由的形式。"
    description = "ParseCommand 按命令表 Commands（bind、unbind、status、monitor、home、help）识别第一个词；控制字符的过滤在 internal/rex 的 StripControlChars，这里只管空白与 @。"
    post = ["返回的文字不含前导 @ 与 1.x 定义的空白"]
}

ael.Operation(ref.component("bridge_kernel"), "mint_code") {
    preserves = [ref.invariant("bind_code_redeems_once")]
    title = "生成 bind 码"
    statement = "NewBindCode 用不含 0、O、I、1 的字母表生成指定位数的 bind 码，NormalizeCode 去掉用户输入里的分隔符。"
    description = "默认 6 位；随机数来自 crypto/rand。"
}

ael.Operation(ref.component("bridge_kernel"), "clean_capture") {
    effects = { forbids = ["io", "blocking"] }
    title = "清理截屏尾部"
    statement = "CleanCapture 去掉边框行，TruncateTail 按 TailLimits 截断，FenceSafe 保证放进 Markdown 代码块后围栏不成对。"
    description = "RedactCodes 给 bind 码打码，EscapeLarkMarkdown 转义飞书的 Markdown 特殊字符。"
}

# ---------- 操作：bridge_outbound ----------

ael.Operation(ref.component("bridge_outbound"), "turn_verdict") {
    reads = [ref.component("bridge_outbound").state("turns")]
    writes = [ref.component("bridge_outbound").state("turns")]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "轮次判定"
    statement = "Turns 按注入与 working 的时间关系判定一个 Done 该不该发：RemoteTurnWindowMS 内的 working 算飞书发起的轮次，DoneSuppressAfterReplyMS 内 agent 发过回复就抑制 Done。"
    description = "Injected、AgentPosted、Acknowledged、NotAcknowledged 和 Started 记事件，Finished 返回 DoneVerdict；Drop 在终端不再有绑定时清掉它。"
    effects = { forbids = ["io", "blocking"] }
}

ael.Operation(ref.component("bridge_outbound"), "push_status") {
    reads = [ref.component("bridge_outbound").state("notify_queue")]
    writes = [ref.component("bridge_outbound").state("notify_queue")]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "状态事件进防抖队列"
    statement = "NotifyQueue 按终端暂存状态事件：普通状态防抖 DebounceMS，blocked 要持续 BlockedHoldMS 才发，期间恢复就 CancelBlocked。"
    description = "Push 用可拨动的 Timers 排 flush，到期后回调 deliver；同一终端的新状态替换待发的旧状态；PendingState 供 status 查看某个终端当前待发的状态。"
    effects = { forbids = ["io"] }
}

ael.Operation(ref.component("bridge_outbound"), "build_card") {
    calls = [ref.component("bridge_kernel").operation("clean_capture")]
    effects = { forbids = ["io", "blocking"] }
    title = "构造卡片"
    statement = "StatusCard、NoticeCard 和 AgentMessageCard 把卡片输入变成 CardSpec：截屏尾部经 CleanCapture、TruncateTail 和 RedactCodes，文本经 EscapeLarkMarkdown。"
    description = "ProvenanceFooter 拼来源脚注；SpecToText 给 Console 和 outbox 日志用。"
}

ael.Operation(ref.component("bridge_outbound"), "status_text") {
    calls = [ref.component("db").operation("list_bindings"), ref.component("db").operation("pending_bind_remove"), ref.component("db").operation("settings"), ref.component("rex").operation("inspect")]
    reads = [ref.component("db").state("bindings"), ref.component("db").state("pending_bind"), ref.component("db").state("settings")]
    effects = ["blocking", "io"]
    satisfies = [ref.requirement("operations_are_observable")]
    title = "status 文本"
    statement = "ChatStatus、LocalStatus、LiveBindings 和 BindingLine 把 bindings、待兑换的 bind 码、连接健康和 stream 统计排成 rex-lark status 打印的文字。"
    description = "LiveBindings 用 InspectBlock、BlockProcess 和 ProgramStatus 标出终端还在不在；列 bind 码前先 PendingBindsPurgeExpired。bridge 没在运行时 CLI 直接调用这一组函数。"
}

ael.Operation(ref.component("bridge_outbound"), "trace") {
    effects = ["io"]
    title = "耗时跟踪"
    statement = "NewTrace、Mark、End 和 TracedCLI 在 REX_LARK_TIMING=1 时记录一条等待路径上每一段和每次 rex 调用的毫秒数。"
    description = "trace.end 以一行 JSON 写到 stderr；不开时 Trace 为 nil，Mark 不做事。"
}

# ---------- 状态：bridge_outbound ----------

ael.State(ref.component("bridge_outbound"), "notify_queue") {
    form = "model"
    persistence = "memory"
    access = "shared_write"
    concurrency = "single_owner"
    consistency = "每个终端最多一个待发事件；新状态替换旧状态；定时器可拨动"
    phases = ["idle", "pending", "held_blocked"]
    transitions = [
        ael.Transition {
            from = "idle"
            to = "pending"
            via = [ref.component("bridge_outbound").operation("push_status")]
            condition = "该终端来了新的状态事件"
        }
        ael.Transition {
            from = "pending"
            to = "held_blocked"
            via = [ref.component("bridge_outbound").operation("push_status")]
            condition = "状态是 blocked，要保持 BlockedHoldMS"
        }
        ael.Transition {
            from = "pending"
            to = "idle"
            via = [ref.component("bridge_outbound").operation("push_status"), ref.component("bridge_core").operation("release_binding")]
            condition = "防抖 DebounceMS 到期后交给 deliver；或终端的绑定全部解除时 Drop"
        }
        ael.Transition {
            from = "held_blocked"
            to = "idle"
            via = [ref.component("bridge_outbound").operation("push_status"), ref.component("bridge_core").operation("release_binding")]
            condition = "blocked 持续满 BlockedHoldMS 后交给 deliver；期间恢复则 CancelBlocked；或绑定全部解除时 Drop"
        }
    ]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "状态防抖队列 NotifyQueue"
    statement = "NotifyQueue 在内存里按终端暂存待发的状态事件，普通状态防抖 800 ms，blocked 保持 30 秒。"
    description = "进程重启即清空；未发出的事件随之丢失，靠下一次状态或对账补上。"
}

ael.State(ref.component("bridge_outbound"), "turns") {
    form = "model"
    persistence = "memory"
    access = "shared_write"
    concurrency = "single_owner"
    consistency = "每个终端一个 turnState，只由 bridge 的 goroutine 读写"
    phases = ["idle", "injected", "started"]
    transitions = [
        ael.Transition {
            from = "idle"
            to = "injected"
            via = [ref.component("bridge_core").operation("inject_text")]
            condition = "注入成功；RemoteTurnWindowMS 内的 working 将算作飞书发起的轮次"
        }
        ael.Transition {
            from = "injected"
            to = "started"
            via = [ref.component("bridge_core").operation("filter_status")]
            condition = "终端上报 working"
        }
        ael.Transition {
            from = "started"
            to = "idle"
            via = [ref.component("bridge_core").operation("deliver_card")]
            condition = "Finished 返回 DoneVerdict，Done 发出或被抑制"
        }
        ael.Transition {
            from = "injected"
            to = "idle"
            via = [ref.component("bridge_core").operation("release_binding")]
            condition = "终端的绑定全部解除，Drop"
        }
    ]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "轮次记录 Turns"
    statement = "Turns 在内存里为每个绑定终端记注入、agent 回复和 working 的时间，决定一个 Done 发不发。"
    description = "进程重启即清空；重启后的 Done 判定退化为只看 block_state。"
}

# ---------- 操作：bridge_core ----------

ael.Operation(ref.component("bridge_core"), "bind_inbound") {
    calls = [ref.component("lark_transport").operation("on_message")]
    title = "注册入站 handler"
    statement = "BindInbound 给每条 Transport 注册 OnMessage，把入站消息交给 onInbound。"
    description = "一个 profile 一条连接；handler 一旦注册，lark_transport 挂起的启动期事件开始投递。"
}

ael.Operation(ref.component("bridge_core"), "on_event") {
    calls = [ref.component("rex").operation("resync"), ref.component("bridge_core").operation("filter_status"), ref.component("bridge_core").operation("close_terminal")]
    reads = [ref.component("db").state("bindings")]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "处理 rex 事件"
    statement = "Handle 接收 rex 事件流的事件：connected 时对账，状态记录交给 handleStatus，终端关闭交给 handleClosed。"
    description = "只处理绑定终端；对账得到的记录带 resync 标记，done 不通知。handleClosed 删除 block_state、解除该终端的全部绑定，并在 NotifyBlockClosed 时给每个会话发「终端已退出，绑定已解除」。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "route_inbound") {
    calls = [
        ref.component("bridge_kernel").operation("normalize_text")
        ref.component("bridge_core").operation("run_command")
        ref.component("bridge_core").operation("release_binding")
        ref.component("lark_transport").operation("post")
    ]
    reads = [ref.component("db").state("bindings"), ref.component("bridge_core").state("streams")]
    writes = [ref.component("bridge_core").state("streams")]
    preserves = [ref.invariant("chat_text_is_untrusted")]
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("processes_without_terminal")]
    title = "入站路由"
    statement = "onInbound 和 routeInbound 决定一条入站消息的去向：bot 自己发的丢弃，命令交给 runCommand，未绑定的会话只应答 bind 和 help，stream 绑定推进 StreamRegistry。"
    description = "inject 绑定不在这里处理，交给后面的注入链：下载附件、InjectText、贴 OK reaction，见 Flow inbound_message_to_terminal。@ 的是本桥另一个 profile 的 bot 时忽略。"
    effects = ["blocking", "io", "allocates"]
}

ael.Operation(ref.component("bridge_core"), "run_command") {
    calls = [ref.component("bridge_core").operation("redeem_bind"), ref.component("bridge_core").operation("release_binding"), ref.component("lark_transport").operation("post")]
    title = "执行会话命令"
    statement = "runCommand 执行会话里的命令：bind 兑换 bind 码，unbind 解除绑定，status 和 monitor 回应当前状态，home 设主渠道，help 列出用法。"
    description = "命令名来自 bridge_kernel 的命令表 Commands；参数是消息里命令之后的文字。"
}

ael.Operation(ref.component("bridge_core"), "redeem_bind") {
    calls = [ref.component("db").operation("pending_bind_remove"), ref.component("db").operation("bind"), ref.component("lark_transport").operation("post")]
    preserves = [ref.invariant("bind_code_redeems_once")]
    title = "bind 命令兑换"
    statement = "bind 命令把一次性 bind 码换成绑定：无效、过期或 profile 不匹配直接回复原因；终端 bind 码对应的终端已退出时作废该码，会话原有绑定保持不变。"
    description = "兑换前先 PendingBindsPurgeExpired；兑换成功回复「已绑定」，--home 生成的码把该会话设为主渠道。"
}

ael.Operation(ref.component("bridge_core"), "inject_text") {
    calls = [ref.component("rex").operation("inject"), ref.component("bridge_outbound").operation("turn_verdict")]
    preserves = [ref.invariant("chat_text_is_untrusted"), ref.invariant("injection_serial_per_terminal"), ref.invariant("injection_skips_foreign_foreground")]
    pre = ["同一终端没有正在进行的注入，Terminal 的串行链会排队", "文字已经压成一行可打印字符"]
    post = ["返回 OK 与原因；OK 时事件流或截屏给出了提交证据"]
    errors = {
        "gone": "终端或会话已不存在，调用方解除该终端的绑定"
        "not_submitted": "打了字、补了回车仍没有提交证据，原因照实回复"
        "foreign_foreground": "上报根记录的 agent 已不是前台进程，不注入"
    }
    title = "注入终端"
    statement = "InjectText 是 bridge 往终端里打字的唯一出口：renderInbound 之后调用 Terminal.Inject，并让 Turns 记下这次注入。"
    description = "renderInbound 用 InboundPrefix 与 InboundTemplate 加来源前缀，tabName 的标签缓存 TabLabelTTLMS；离开提示 BroadcastMonitor 也走这里。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "inbound_failure") {
    calls = [ref.component("lark_transport").operation("post"), ref.component("bridge_core").operation("release_binding")]
    title = "注入失败应答"
    statement = "注入失败时回复「注入失败」和原因；终端已退出的绑定一并解除。"
    description = "失败分支的终点，不再回到入站主链。"
    effects = ["io"]
}

ael.Operation(ref.component("bridge_core"), "mark_delivered") {
    calls = [ref.component("lark_transport").operation("react")]
    writes = [ref.component("bridge_core").state("inbound_marks")]
    title = "记录已投递"
    statement = "注入成功后给原消息贴 OK reaction（DeliveredReaction），并把这次入站记进 inbound_marks，供 reply 引用和撤 reaction。"
}

ael.Operation(ref.component("bridge_core"), "clear_mark") {
    calls = [ref.component("lark_transport").operation("react"), ref.component("bridge_outbound").operation("turn_verdict")]
    writes = [ref.component("bridge_core").state("inbound_marks")]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "回复后撤标记"
    statement = "reply 发出后移除被回复消息上的 OK reaction，并让 Turns 记下 agent 已回复，DoneSuppressAfterReplyMS 内的 Done 不再发。"
}

ael.Operation(ref.component("bridge_core"), "mint_bind_request") {
    calls = [ref.component("db").operation("pending_bind_remove"), ref.component("bridge_kernel").operation("mint_code"), ref.component("db").operation("pending_bind_add")]
    preserves = [ref.invariant("bind_code_redeems_once")]
    title = "生成 bind 请求"
    statement = "RequestBind 先清理过期 bind 码，再记下目标终端、profile、模式和过期时间；--mode stream 用 RequestStreamBind，标签经 CleanStreamLabel。"
    description = "BindTTLMS 默认 10 分钟；--home 表示兑换后把该会话设为主渠道。由 rex-lark bind 在目标终端的进程里调用，不在 bridge 进程内。"
}

ael.Operation(ref.component("bridge_core"), "filter_status") {
    calls = [
        ref.component("bridge_outbound").operation("turn_verdict")
        ref.component("bridge_outbound").operation("push_status")
        ref.component("db").operation("block_state")
    ]
    reads = [ref.component("db").state("bindings"), ref.component("db").state("block_state"), ref.component("db").state("settings")]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "过滤状态记录"
    statement = "handleStatus 只处理绑定终端：记下 block_state，working 到达时让 Turns 开始一轮，对账得到的 done 与不在 notifyStates 里的状态不通知，已通知过的状态不重发，其余交给 NotifyQueue。"
    description = "状态不是 blocked 时 CancelBlocked；终端没有绑定就直接返回。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "deliver_card") {
    calls = [
        ref.component("bridge_outbound").operation("build_card")
        ref.component("db").operation("block_state")
        ref.component("lark_transport").operation("post")
        ref.component("bridge_core").operation("enqueue_outbox")
    ]
    reads = [ref.component("db").state("bindings"), ref.component("db").state("block_state")]
    preserves = [ref.invariant("done_once_per_turn"), ref.invariant("bind_codes_stay_masked")]
    satisfies = [ref.requirement("tab_state_reaches_chat")]
    title = "投递状态卡片"
    statement = "deliver 是 NotifyQueue 防抖到期后的回调：再核对一次绑定还在，用 StatusCard 组卡片，PostCard 发到会话，成功后 MarkNotified。"
    description = "发送失败写 outbox；Turns 的 DoneVerdict 在这里决定 Done 发不发。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "close_terminal") {
    calls = [
        ref.component("db").operation("block_state")
        ref.component("bridge_core").operation("release_binding")
        ref.component("lark_transport").operation("post")
    ]
    title = "终端关闭"
    statement = "handleClosed 先 BlockStateDelete 删掉终端的状态行，再逐个 releaseBinding；NotifyBlockClosed 时给每个绑定的会话发「终端已退出，绑定已解除」。"
    description = "发送失败只记日志，不写 outbox。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "enqueue_outbox") {
    calls = [ref.component("db").operation("outbox_add")]
    title = "发不出去的卡片写 outbox"
    statement = "卡片发不出去时写 outbox 并排下一次重试：首次 OutboxAdd，重试再失败 OutboxFailed。"
    description = "Done 卡不补发，不入队；入队时核对会话仍绑在那次绑定上。失败分支的终点。"
    effects = ["io"]
}

ael.Operation(ref.component("bridge_core"), "flush_outbox") {
    calls = [
        ref.component("db").operation("outbox_due")
        ref.component("bridge_outbound").operation("build_card")
        ref.component("lark_transport").operation("post")
        ref.component("db").operation("outbox_finish")
        ref.component("bridge_core").operation("enqueue_outbox")
    ]
    title = "补发 outbox"
    statement = "armOutbox 每 OutboxRetryMS（15 秒）触发一轮 flushOutbox：OutboxDue 取到期的行，核对绑定还在才补发，发出就删。"
    description = "会话已换绑或解绑的卡片直接删除，旧截屏不会发到新绑定；入队超过 30 分钟的由 OutboxDropExpired 放弃。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "send_from_agent") {
    calls = [ref.component("lark_rest").operation("upload"), ref.component("lark_transport").operation("post"), ref.component("bridge_core").operation("clear_mark")]
    reads = [ref.component("db").state("bindings"), ref.component("db").state("settings"), ref.component("bridge_core").state("inbound_marks")]
    interface = ref.interface("local_socket_v1")
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("processes_without_terminal")]
    pre = ["请求已过 ParseSendRequest 的形状检查", "发起终端或 --chat 指向一个绑定"]
    post = ["返回 SendResponse：OK、已发送的渠道与文件，或拒绝原因"]
    errors = {
        "no_binding": "发起的终端没有绑定，且没有 --chat"
        "ambiguous_channel": "绑定了多个渠道、未带 --to 又没有主渠道"
        "stream_needs_chat": "stream 绑定只能用 --chat 指定"
    }
    title = "处理 send 请求"
    statement = "SendFromAgent 处理 socket 上的 send 请求：按发起终端的绑定选 profile 和渠道，再上传文件并发送。"
    description = "PickChannel 按 --to 选渠道；reply 未带 --to 时发到 inbound_marks 里 30 分钟内最近一条入站消息所在的渠道，否则主渠道。文件经 ClassifyUpload 分类、PostFile 上传；带 replyTo 时 PostText 引用回复，否则 PostCard 顶层卡片。"
    effects = ["blocking", "io", "allocates"]
}

ael.Operation(ref.component("bridge_core"), "attach_listener") {
    calls = [ref.component("lark_transport").operation("react")]
    writes = [ref.component("bridge_core").state("streams")]
    interface = ref.interface("local_socket_v1")
    satisfies = [ref.requirement("processes_without_terminal")]
    errors = {
        "404": "该 profile 下没有这个 chat 的绑定"
        "400": "这个 chat 是终端绑定，不是 stream 绑定"
        "409": "这个 stream 绑定已有监听者"
    }
    title = "挂上 stream 监听者"
    statement = "AttachListener 为 stream 绑定挂上监听者：会话没有绑定回 404，是终端绑定回 400，已有监听者回 409，否则 200 并先补发缓存的帧。"
    description = "Listener 的帧队列 listenerQueue 是 256；监听者不读时 write 返回 errListenerGone。"
}

ael.Operation(ref.component("bridge_core"), "set_monitor") {
    calls = [ref.component("db").operation("settings")]
    reads = [ref.component("db").state("bindings")]
    interface = ref.interface("local_socket_v1")
    title = "切换 monitor"
    statement = "SetMonitor 切换 monitor 开关并写进 settings，重启后保留；返回每个绑定终端是否要收到离开提示。"
}

ael.Operation(ref.component("bridge_core"), "broadcast_away") {
    when = [ael.ConfigGate { config = ref.component("bridge_core").config("monitor_broadcast"), any_of = ["true"] }]
    calls = [ref.component("rex").operation("inspect"), ref.component("bridge_core").operation("inject_text"), ref.component("bridge_outbound").operation("turn_verdict")]
    title = "广播离开提示"
    statement = "BroadcastMonitor 把 MonitorAwayText 注入每个绑定终端，REXConcurrency 五个一组；根记录不在 working 的终端记为已确认。"
    description = "注入失败的终端记为未确认，原因汇总在 MonitorBroadcast 里。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_core"), "release_binding") {
    calls = [ref.component("db").operation("remove_binding"), ref.component("db").operation("home")]
    writes = [ref.component("bridge_core").state("inbound_marks"), ref.component("bridge_core").state("streams"), ref.component("bridge_outbound").state("notify_queue"), ref.component("bridge_outbound").state("turns")]
    title = "解除绑定"
    statement = "releaseBinding 解除一个绑定：RemoveBinding、清掉 inbound_marks、必要时 HomeClear；终端不再有绑定时 Drop 它的防抖队列和 Turns。"
    description = "stream 绑定解除时 StreamRegistry.End 让监听者以退出码 0 结束。"
}

ael.Operation(ref.component("bridge_core"), "sweep_inbox") {
    title = "清理 inbox"
    statement = "InboxSweeper 每天 InboxSweepHour（03:00）清理 inbox，下载完成后 InboxSweepDebounceMS（5 秒）再触发一次；PruneInbox 删掉 7 天前的文件并把总量压到 inboxMaxBytes 以内。"
    description = "ScheduleDaily 用可拨动的 Timers；Stop 取消未到期的清理。"
    effects = ["io"]
}

ael.Operation(ref.component("bridge_core"), "watchdog_check") {
    calls = [ref.component("rex").operation("resync")]
    reads = [ref.component("lark_transport").state("connection")]
    title = "watchdog 巡检"
    statement = "look 每 WatchdogIntervalMS（60 秒）看一次 HealthReporter：默认 profile 连续 WatchdogFatalChecks（3）次未就绪就判致命；时钟跳过 SleepJumpMS 当作休眠唤醒，对账绑定终端。"
    description = "第二身份只有当每条连接都断着时才算致命；未就绪的提示每 WatchdogRepeatEvery 次巡检重复一遍。"
    effects = ["blocking", "io"]
}

# ---------- 状态：bridge_core ----------

ael.State(ref.component("bridge_core"), "streams") {
    form = "model"
    persistence = "memory"
    access = "shared_read"
    concurrency = "single_owner"
    consistency = "每个 profile 加 chat 一个槽位；同一时刻至多一个 sink；buffered 帧先于实时帧"
    phases = ["open", "attached", "ended"]
    transitions = [
        ael.Transition {
            from = "open"
            to = "attached"
            via = [ref.component("bridge_core").operation("attach_listener")]
            condition = "该 chat 是 stream 绑定且没有别的监听者"
        }
        ael.Transition {
            from = "attached"
            to = "open"
            via = [ref.component("bridge_core").operation("attach_listener")]
            condition = "监听者断开（Detach），之后的消息回到缓存"
        }
        ael.Transition {
            from = "open"
            to = "ended"
            via = [ref.component("bridge_core").operation("release_binding")]
            condition = "绑定解除，StreamRegistry.End 发 end 帧"
        }
        ael.Transition {
            from = "attached"
            to = "ended"
            via = [ref.component("bridge_core").operation("release_binding")]
            condition = "绑定解除，监听者收到 end 帧后退出 0"
        }
    ]
    title = "stream 注册表 StreamRegistry"
    statement = "StreamRegistry 在内存里为每个 stream 绑定保存一个槽位：最近 50 条（StreamBufferMax）消息缓存 30 分钟（StreamBufferTTLMS），监听者上线后先补发。"
    description = "进程重启即清空；没有监听者的消息只保留在缓存里。"
}

ael.State(ref.component("bridge_core"), "inbound_marks") {
    form = "cache"
    persistence = "memory"
    access = "owner_only"
    concurrency = "mutex"
    invalidation = "超过 ReplyTargetTTLMS（30 分钟）的记录不再作为引用对象；reply 发出或绑定解除时删除"
    consistency = "每个 profile 加 chat 加 message 一条；只在注入成功后写入"
    title = "入站标记 inbound_marks"
    statement = "bridge 在内存里记住最近哪些入站消息已注入并贴过 OK reaction，reply 据此决定引用哪条消息、撤哪个 reaction。"
    description = "进程重启即清空；重启后的 reply 退回主渠道。"
}

# ---------- 操作：bridge_server ----------

ael.Operation(ref.component("bridge_server"), "start") {
    calls = [
        ref.component("config").operation("load")
        ref.component("config").operation("credentials")
        ref.component("rex").operation("resolve_bin")
        ref.component("db").operation("open")
        ref.component("bridge_server").operation("socket_client")
        ref.component("bridge_server").operation("console_transport")
        ref.component("lark_transport").operation("start")
        ref.component("bridge_core").operation("bind_inbound")
        ref.component("rex").operation("watch")
        ref.component("bridge_server").operation("socket_serve")
        ref.component("bridge_server").operation("serve_loop")
    ]
    errors = {
        "no_credentials": "缺少 LARK_APP_ID / LARK_APP_SECRET，退出码 1"
        "already_running": "socket 已有 bridge 应答，退出码 1"
    }
    satisfies = [ref.requirement("one_bridge_per_machine")]
    title = "启动 bridge"
    statement = "StartBridge 读配置与凭据、定位 rex、打开 state.db、探测 socket，再为每个 profile 装配连接并进入 Serve。"
    description = "缺少默认凭据或 socket 已有响应都返回 1；--dry-run 用 Console 代替飞书连接。第二身份起不来只记日志，bridge 照常服务其余身份。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_server"), "fatal_exit") {
    title = "致命退出"
    statement = "onFatal 记下致命原因并让 Serve 以退出码 1 结束，由 launchd 重启进程。"
    description = "失败分支的终点：默认身份的长连接连续三次巡检未就绪时走到这里。"
}

ael.Operation(ref.component("bridge_server"), "serve_loop") {
    calls = [ref.component("bridge_server").operation("fatal_exit")]
    title = "运行到停止"
    statement = "Serve 装配完成后 Run 等到 SIGTERM、SIGINT 或致命错误，Wait 收尾，Stop 逐项停掉 socket、事件流和每条连接。"
    description = "runUntilStopped 把停止原因翻译成退出码：正常停止 0，致命 1。停 socket 时最多等 shutdownGrace（2 秒）让监听者的 end 帧写完，再断开连接。"
    effects = ["blocking"]
}

ael.Operation(ref.component("bridge_server"), "socket_serve") {
    calls = [
        ref.component("bridge_server").operation("parse_send_request")
        ref.component("bridge_server").operation("refuse")
        ref.component("bridge_server").operation("status_view")
        ref.component("bridge_core").operation("send_from_agent")
        ref.component("bridge_core").operation("set_monitor")
        ref.component("bridge_core").operation("broadcast_away")
        ref.component("bridge_core").operation("attach_listener")
        ref.component("bridge_core").operation("release_binding")
    ]
    preserves = [ref.invariant("one_bridge_per_socket"), ref.invariant("files_owner_only")]
    errors = {
        "413": "请求体超过 MaxBodyBytes，排空到 BodyDrainBytes 后拒绝"
        "socket_in_use": "socket 存在且 ProbeMS 内无响应，不动它并拒绝启动"
    }
    title = "本机 socket server"
    statement = "StartLocalServer 在 0600 的 Unix socket 上应答 /v1/*：请求体经 readJSONBody 限制在 MaxBodyBytes（64 KiB），每条路由交给 Bridge 的对应方法。"
    description = "RefuseIfOwned 不动一个存在但 3 秒内无响应的 socket；失败经 refusal 回 4xx 与原因。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_server"), "refuse") {
    title = "拒绝应答"
    statement = "refusal 和 refuse 把一次拒绝写成带原因的结果：socket 侧回 4xx 的 JSON，SendFromAgent 侧回 OK=false 的 SendResponse。"
    description = "失败分支的终点，CLI 把原因原样打印并以退出码 1 结束。"
}

ael.Operation(ref.component("bridge_server"), "socket_client") {
    interface = ref.interface("local_socket_v1")
    title = "本机 socket client"
    statement = "Client 是 CLI 一侧的 socket 客户端：Status、Send、Monitor 和 Unbind 各发一次请求，Inbound 读一行一帧的流；BridgeIsRunning 用 1.5 秒超时判断是否已有 bridge。"
    description = "MonitorOutcome 区分 bridge 应答了、socket 没人应答和请求出错三种结果。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_server"), "parse_send_request") {
    interface = ref.interface("local_socket_v1")
    effects = { forbids = ["io", "blocking"] }
    preserves = [ref.invariant("chat_text_is_untrusted")]
    title = "检查 send 请求形状"
    statement = "ParseSendRequest 是检查 socket 请求形状的唯一地方：kind、text、目标与 files 的类型和长度不对就返回原因。"
    description = "SendRequestJSON 是 CLI 一侧的编码器，两边共用 protocol.go 的字段定义。"
}

ael.Operation(ref.component("bridge_server"), "status_view") {
    reads = [ref.component("db").state("bindings"), ref.component("db").state("pending_bind"), ref.component("lark_transport").state("connection"), ref.component("bridge_core").state("streams")]
    interface = ref.interface("local_socket_v1")
    satisfies = [ref.requirement("operations_are_observable")]
    title = "status 快照"
    statement = "每次 /v1/status 都现拼一份 StatusResponse：进程信息与 CurrentRSS、每条连接的 TransportHealth、bindings、stream 统计和待兑换的 bind 码。"
    description = "CurrentRSS 用 ps 读本进程的 RSS；结果不落盘。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("bridge_server"), "console_transport") {
    interface = ref.interface("chat_transport")
    title = "Console 传输"
    statement = "Console 实现 chat_transport 的全部端口，把卡片和文字打印到 stdout，用于 --dry-run。"
    description = "OnMessage 不投递任何事件，Start 立即就绪。"
}

# ---------- 状态：bridge_server ----------

ael.State(ref.component("bridge_server"), "status_snapshot") {
    form = "model"
    persistence = "memory"
    access = "shared_read"
    concurrency = "single_owner"
    derived_from = ref.component("db").state("bindings")
    consistency = "每次请求现拼，反映的是应答那一刻的 bindings、连接健康和 stream 统计"
    title = "StatusResponse 快照"
    statement = "StatusResponse 是一次 /v1/status 应答的内存快照，由 bindings、pending_binds、连接健康和 StreamRegistry 的统计拼出。"
    description = "不落盘；CLI 的 status 和 launchd restart 的等待都读它。"
}
