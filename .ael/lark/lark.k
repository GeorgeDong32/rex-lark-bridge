import ael
import ael.impl
import ael.ref

# ---------- lark 的三个叶子：rest.go 引用 events.go，transport.go 引用其余全部 ----------

ael.Component("lark_events") {
    parent = ref.component("lark")
    implements = [ref.interface("chat_message_shapes")]
    uses = [ael.Use(ref.component("jstext")) { purpose = "SpaceClass：@ 与空白字符集与 1.x 一致" }]
    forbids = [
        ael.Forbid(ref.component("lark_rest")) { reason = "rest.go 引用 events.go 的类型，事件转换在最底层。" }
        ael.Forbid(ref.component("lark_transport")) { reason = "同上，长连接在最上层。" }
    ]
    title = "事件转换 lark_events"
    statement = "把飞书推来的事件转成 InboundMessage，并定义 InboundMessage、CardSpec 与卡片消息的形状。"
    description = "events.go 的 ToInboundMessage 按 msg_type 分派转换器：post、卡片、合并转发、视频和系统事件，@ 替换与富文本转 Markdown 都在这里；jsonx.go 是 1.x 从 JavaScript 继承的 JSON 取值习惯（Obj 与 Get）；emoji_gen.go 把通用 emoji 名映射成飞书的 emoji key。"
}

impl.Bind(ref.component("lark_events")) {
    owns = [impl.glob("internal/lark/events.go"), impl.glob("internal/lark/jsonx.go"), impl.glob("internal/lark/emoji_gen.go")]
}

ael.Component("lark_rest") {
    parent = ref.component("lark")
    consumes = [ref.interface("feishu_open_platform")]
    preserves = [ref.invariant("small_resident_heap"), ref.invariant("files_owner_only")]
    uses = [ael.Use(ref.component("lark_events")) { purpose = "rest.go 引用 events.go 的类型" via = [ref.interface("chat_message_shapes")] }]
    forbids = [
        ael.Forbid(ref.component("lark_transport")) { reason = "transport.go 装配 rest.go、upload.go 和 resources.go，反过来不引用。" }
    ]
    title = "REST 出口 lark_rest"
    statement = "rest.go 是 bridge 自身发起的飞书 REST 调用的唯一出口；upload.go 和 resources.go 在它之上以流的方式上传与下载文件。"
    description = "Rest 刷新 tenant_access_token，失败按 RestRetryWaitsMS（500、1500、4000 ms）重试，普通请求 15 秒、上传 60 秒超时；multipart 正文经 io.Pipe 边读边发。"
}

impl.Bind(ref.component("lark_rest")) {
    owns = [impl.glob("internal/lark/rest.go"), impl.glob("internal/lark/upload.go"), impl.glob("internal/lark/resources.go")]
}

ael.Component("lark_transport") {
    parent = ref.component("lark")
    implements = [ref.interface("chat_transport")]
    consumes = [ref.interface("feishu_open_platform"), ref.interface("chat_message_shapes")]
    preserves = [ref.invariant("small_resident_heap")]
    uses = [
        ael.Use(ref.component("lark_events")) { purpose = "ToInboundMessage 转换事件，CardMessage 把 CardSpec 变成卡片消息" via = [ref.interface("chat_message_shapes")] }
        ael.Use(ref.component("lark_rest")) { purpose = "NewRest、NewUploader、NewFetcher：发消息、上传、下载都经 lark_rest" }
        ael.Use(ref.component("feishu_sdk")) { purpose = "ws.Client 维持长连接，dispatcher 分发事件" via = [ref.interface("feishu_open_platform")] }
    ]
    title = "飞书长连接 lark_transport"
    statement = "Direct 为一个 profile 维持一条飞书长连接，实现 bridge 的 Transport 端口：收事件、发消息、贴 reaction、上传下载和报告健康。"
    description = "Start 之前出错算启动失败；就绪之后由 SDK 的 WithAutoReconnect 重连，次数不限。WithOnReady、WithOnReconnecting、WithOnReconnected 和 WithOnError 更新 TransportHealth。"
}

impl.Bind(ref.component("lark_transport")) {
    owns = [impl.glob("internal/lark/transport.go")]
}

# ---------- 操作：lark_events ----------

ael.Operation(ref.component("lark_events"), "to_inbound_message") {
    interface = ref.interface("chat_message_shapes")
    effects = { forbids = ["io", "blocking"] }
    title = "事件转 InboundMessage"
    statement = "ToInboundMessage 把一条飞书事件转成 InboundMessage：按 msg_type 分派转换器，解析 @，把富文本转成 Markdown，收集附件引用。"
    description = "合并转发最多展开 50 条（maxForwarded）、20 层（maxForwardDepth）；一条消息最多 10 个附件（maxResourcesPerMessage）。InboundOptions 带 bot 的 open_id，用来标出作者是不是自己。"
}

ael.Operation(ref.component("lark_events"), "card_message") {
    interface = ref.interface("chat_message_shapes")
    effects = { forbids = ["io", "blocking"] }
    title = "CardSpec 转卡片消息"
    statement = "CardMessage 把 CardSpec 变成飞书的交互卡片消息，PostMessageContent 把纯文本包成 post 消息。"
    description = "卡片里的 bind 码已由 bridge 的 RedactCodes 打码，这里不再改文字。"
}

# ---------- 操作：lark_rest ----------

ael.Operation(ref.component("lark_rest"), "rest_call") {
    errors = {
        "transport": "连接失败或超时，按 RestRetryWaitsMS 重试三次后返回"
        "api_error": "飞书返回非 2xx 或 code 非 0，peekCode 读出 code 后返回"
    }
    preserves = [ref.invariant("small_resident_heap")]
    title = "REST 调用"
    statement = "Rest 的 Get、PostJSON、PostForm 和 Delete 是 bridge 自身发起的飞书 REST 调用的唯一出口：带 tenant token，失败按 RestRetryWaitsMS 重试，普通请求 RestRequestMS（15 秒）、上传 RestUploadMS（60 秒）超时。"
    description = "并发的 token 刷新由 tokenFlight 合并成一次；transportFailure 判定可重试；PostForm 的正文由 bodyFunc 在每次尝试时重新生成，重试不会读到已耗尽的 Reader。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("lark_rest"), "upload") {
    calls = [ref.component("lark_rest").operation("rest_call")]
    errors = {
        "too_large": "超过 MaxImageBytes（10 MiB）或 MaxFileBytes（30 MiB）"
        "bad_path": "路径不是绝对路径，或文件不存在"
    }
    preserves = [ref.invariant("small_resident_heap")]
    title = "流式上传"
    statement = "Uploader.Send 先用 ClassifyUpload 判断图片还是文件并检查大小，再以 multipart 经 PostForm 边读边传。"
    description = "文件在每次尝试发请求之前打开，打不开就不发上传请求，句柄在正文写完后关闭；图片不超过 10 MiB，文件不超过 30 MiB。"
    effects = ["blocking", "io", "allocates"]
}

ael.Operation(ref.component("lark_rest"), "fetch_resources") {
    calls = [ref.component("lark_rest").operation("rest_call")]
    errors = {
        "too_large": "声明的 Content-Length 超过 MaxResourceBytes（20 MiB）"
        "truncated": "未声明长度的响应在 20 MiB 加 1 字节处被截断，临时文件删除"
    }
    preserves = [ref.invariant("small_resident_heap"), ref.invariant("files_owner_only")]
    title = "下载附件"
    statement = "Fetcher.Fetch 把消息里的图片和文件下载到 inbox：声明的 Content-Length 超过 MaxResourceBytes（20 MiB）直接拒绝，未声明的经 io.LimitReader 在 20 MiB 加 1 字节处截断并删除临时文件。"
    description = "文件权限 0600，名字由 InboxFileName 决定；一条消息最多 10 个；单个失败经 onError 记日志，不中断其余附件。"
    effects = ["blocking", "io"]
}

# ---------- 操作：lark_transport ----------

ael.Operation(ref.component("lark_transport"), "start") {
    errors = {
        "start_failed": "就绪之前出错；默认 profile 为致命，第二身份只记日志"
    }
    title = "建立长连接"
    statement = "Direct.Start 用 oapi-sdk-go 的 ws.Client 建立长连接：注册 OnP2MessageReceiveV1、WithAutoReconnect 与四个健康回调，加载 bot 信息，然后 Start 并等 WithOnReady。"
    description = "就绪之前的错误原样返回，由调用方决定是否致命；就绪之后 SDK 自己重连。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("lark_transport"), "on_message") {
    calls = [ref.component("lark_events").operation("to_inbound_message")]
    reads = [ref.component("lark_transport").state("seen"), ref.component("lark_transport").state("startup_queue")]
    writes = [ref.component("lark_transport").state("seen"), ref.component("lark_transport").state("startup_queue")]
    errors = {
        "overflow": "handler 未注册且挂起的事件已满 50 条，返回 error 让飞书重投"
    }
    title = "接收并分发事件"
    statement = "OnMessage 注册 handler；每条事件先按 message_id 在 seen 里去重，handler 未注册时挂起在 startup_queue，然后取回线程里的子消息，经 ToInboundMessage 交给 handler。"
    description = "seen 最多 5000 条（seenMax），startup_queue 最多 50 条（maxStartupEvents）；SDK 在 handler 返回 error 时回 500。"
    effects = ["blocking", "io", "allocates"]
}

ael.Operation(ref.component("lark_transport"), "post") {
    calls = [ref.component("lark_events").operation("card_message"), ref.component("lark_rest").operation("rest_call")]
    title = "发消息"
    statement = "PostCard 与 PostText 经 lark_rest 把卡片或文本发到会话；PostCard 先 CardMessage，带 replyTo 时作为引用回复。"
    description = "发送前查不到会话名不影响发送。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("lark_transport"), "react") {
    calls = [ref.component("lark_rest").operation("rest_call")]
    title = "贴与撤 reaction"
    statement = "React 与 RemoveReact 给一条消息贴或撤 emoji，bridge 只用 DeliveredReaction（OK）。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("lark_transport"), "health") {
    reads = [ref.component("lark_transport").state("connection")]
    title = "报告连接健康"
    statement = "Health 返回这条连接的 TransportHealth：是否连着、重连次数、最近一次错误和最近活动时间。"
}

ael.Operation(ref.component("lark_transport"), "bot_info") {
    calls = [ref.component("lark_rest").operation("rest_call")]
    reads = [ref.component("lark_transport").state("chat_labels")]
    writes = [ref.component("lark_transport").state("chat_labels")]
    title = "身份信息与会话名"
    statement = "loadBot、BotName、BotOpenID 与 ChatLabel 提供这个身份自己的名字、open_id 和会话名；会话名经 chat_labels 缓存 10 分钟。"
    description = "ChatLabelFrom 从飞书的会话列表应答里直接读名字，CLI 的 status 也用它。"
    effects = ["blocking", "io"]
}

# ---------- 状态：lark_transport ----------

ael.State(ref.component("lark_transport"), "connection") {
    form = "model"
    persistence = "memory"
    access = "shared_read"
    concurrency = "atomic"
    consistency = "每条长连接一份 TransportHealth，回调里原子更新"
    phases = ["connecting", "ready", "reconnecting", "start_failed"]
    transitions = [
        ael.Transition {
            from = "connecting"
            to = "ready"
            via = [ref.component("lark_transport").operation("start")]
            condition = "SDK 回调 WithOnReady"
        }
        ael.Transition {
            from = "ready"
            to = "reconnecting"
            via = [ref.component("lark_transport").operation("start")]
            condition = "连接断开，SDK 回调 WithOnReconnecting"
        }
        ael.Transition {
            from = "reconnecting"
            to = "ready"
            via = [ref.component("lark_transport").operation("start")]
            condition = "SDK 回调 WithOnReconnected，Reconnects 加一"
        }
        ael.Transition {
            from = "connecting"
            to = "start_failed"
            via = [ref.component("lark_transport").operation("start")]
            condition = "就绪前出错，Start 返回错误"
        }
    ]
    title = "长连接健康 TransportHealth"
    statement = "Direct 在内存里记着这条长连接是否连着、重连过几次、最近一次错误和最近活动时间。"
    description = "rex-lark status 的「连接」一行与 bridge 的 watchdog 读的都是它。"
}

ael.State(ref.component("lark_transport"), "seen") {
    form = "cache"
    persistence = "memory"
    access = "owner_only"
    concurrency = "mutex"
    invalidation = "两代 map：超过 seenMax（5000）条后从旧的一代起淘汰最旧的 message_id"
    consistency = "只增不删（除淘汰），同一条消息只通过一次"
    title = "message_id 去重集 seen"
    statement = "Direct 在内存里记住最近 5000 个处理过的 message_id，飞书重投的同一条消息只交给 bridge 一次。"
    description = "进程重启即清空；重启后重投的消息会被再处理一次。"
}

ael.State(ref.component("lark_transport"), "startup_queue") {
    form = "pool"
    persistence = "memory"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "FIFO，上限 maxStartupEvents（50）"
    title = "启动期挂起队列"
    statement = "bridge 的 handler 还没注册时，Direct 先把事件挂起在内存里，最多 50 条，handler 注册后按先后顺序投递。"
    description = "进程重启即清空；溢出的事件返回 error，由飞书决定是否重投。"
}

ael.State(ref.component("lark_transport"), "chat_labels") {
    form = "cache"
    persistence = "memory"
    access = "owner_only"
    concurrency = "rwlock"
    invalidation = "条目 10 分钟过期，过期后下次查询重新调 lookupChatLabel"
    consistency = "每个 chat 一条，查不到的不缓存"
    title = "会话名缓存 chat_labels"
    statement = "Direct 在内存里缓存每个 chat 的名字 10 分钟，给卡片的来源脚注和 status 用。"
    description = "进程重启即清空。"
}
