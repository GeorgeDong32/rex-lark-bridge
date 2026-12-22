import ael
import ael.ref

# ---------- 入站 ----------

ael.Flow("inbound_message_to_terminal") {
    mode = "pipeline"
    trigger = ref.component("lark_transport").operation("on_message")
    steps = [
        ael.Step(ref.component("lark_transport").operation("on_message")) {
            action = "按 message_id 去重；handler 未注册时先挂起，最多 50 条；取回线程里的子消息。"
        }
        ael.Step(ref.component("lark_events").operation("to_inbound_message")) {
            action = "按 msg_type 转成 InboundMessage：@ 替换、富文本转 Markdown、收集附件引用。"
        }
        "route_inbound 分流：bot 自己发的丢弃，命令、未绑定的会话和 stream 绑定各走各的路；inject 绑定先附件，再注入，最后回执"
        ael.Step(ref.component("lark_rest").operation("fetch_resources")) {
            action = "图片和文件下载到 inbox，单个不超过 20 MiB，一条消息最多 10 个，路径拼进文字。"
        }
        ael.Step(ref.component("bridge_core").operation("inject_text")) {
            action = "加上来源前缀，经 Terminal.Inject 打进终端并确认已提交。"
            on_error = ref.component("bridge_core").operation("inbound_failure")
        }
        ael.Step(ref.component("bridge_core").operation("mark_delivered")) {
            action = "给原消息贴 OK reaction，记进 inbound_marks。"
        }
    ]
    effects = { has = ["blocking", "io", "allocates"] }
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("processes_without_terminal")]
    preserves = [ref.invariant("chat_text_is_untrusted"), ref.invariant("injection_serial_per_terminal"), ref.invariant("injection_skips_foreign_foreground"), ref.invariant("small_resident_heap")]
    title = "入站消息到终端"
    statement = "飞书消息经过去重、转换、路由和附件下载，最终作为一行文本注入绑定终端并贴上 OK reaction。"
    description = "stream 绑定在第三步分流进 StreamRegistry，不走注入；见 stream_listen。"
}

ael.Flow("stream_listen") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("listen_cmd")
    steps = [
        ael.Step(ref.component("cli").operation("listen_cmd")) {
            action = "解析 --chat 与 --profile，经 Client.Inbound 连 GET /v1/inbound。"
        }
        "GET /v1/inbound 到达 server，路由把它交给 AttachListener，结果翻译成 HTTP 状态：200 才开始流式应答"
        ael.Step(ref.component("bridge_core").operation("attach_listener")) {
            action = "会话没有绑定回 404，是终端绑定回 400，已有监听者回 409；否则挂上 sink。"
        }
        "先补发缓存的帧（最多 50 条、30 分钟内），再把实时的 message 帧一行一个 JSON 写到 stdout"
        "收到 end 帧退出 0；会话不是 stream 绑定或缺少 --chat 退出 2；已有别的监听者退出 3"
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("processes_without_terminal"), ref.requirement("compatible_with_1x")]
    title = "listen 接收 stream 绑定"
    statement = "监听进程经本机 socket 读 stream 绑定的消息：先收 hello 与缓存的帧，再逐帧写 stdout，绑定结束时以退出码 0 退出。"
    description = "入站消息怎么进 StreamRegistry 见 inbound_message_to_terminal；断线后的重连见 listen_reconnect。"
}

ael.Flow("listen_reconnect") {
    mode = "recovery"
    trigger = ref.component("bridge_server").operation("socket_client")
    recovers = [ref.component("cli").operation("listen_cmd"), ref.component("bridge_core").state("streams")]
    steps = [
        "读流返回错误：bridge 重启了，或者 socket 断了。"
        ael.Step(ref.component("cli").operation("listen_backoff")) {
            action = "ListenPause：上一次的流存活超过 10 秒就立刻重连，否则从 1 秒起翻倍，上限 30 秒。"
        }
        "重新 GET /v1/inbound，先收 hello 帧"
        ael.Step(ref.component("bridge_core").operation("attach_listener")) {
            action = "重新挂上 sink；绑定还在就先补发断线期间的缓存。"
        }
        "绑定已被解除时收到 end 帧，退出 0；退避期间收到 SIGTERM 立即结束。"
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("processes_without_terminal")]
    preserves = [ref.invariant("small_resident_heap")]
    title = "listen 断线重连"
    statement = "监听进程在读流出错后按退避重连 bridge，重新挂上 sink 并补发断线期间缓存的消息。"
    description = "恢复的是 listen_cmd 这条读流，不回到 stream_listen 的开头重新解析参数。"
}

# ---------- 出站 ----------

ael.Flow("agent_reply_to_chat") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("agent_send")
    steps = [
        ael.Step(ref.component("cli").operation("agent_send")) {
            action = "把文字、渠道与 --file 打包成 SendRequest，POST /v1/send；CLI 不访问 state.db。"
        }
        ael.Step(ref.component("bridge_server").operation("parse_send_request")) {
            action = "检查请求形状与大小；不对就经 refuse 回 OK=false。"
            on_error = ref.component("bridge_server").operation("refuse")
        }
        ael.Step(ref.component("bridge_core").operation("send_from_agent")) {
            action = "按发起终端或 --chat 找绑定，定 profile 与渠道。"
        }
        ael.Step(ref.component("lark_rest").operation("upload")) {
            action = "图片不超过 10 MiB、文件不超过 30 MiB、一次最多 4 个，边读边上传。"
            on_error = ref.component("bridge_server").operation("refuse")
        }
        ael.Step(ref.component("lark_transport").operation("post")) {
            action = "带 replyTo 时文字作为引用回复，引用 30 分钟内最近一条入站消息；否则顶层卡片。"
        }
        ael.Step(ref.component("bridge_core").operation("clear_mark")) {
            action = "移除被回复消息上的 OK reaction，60 秒内的 Done 不再发。"
        }
    ]
    effects = { has = ["blocking", "io", "allocates"] }
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("processes_without_terminal")]
    preserves = [ref.invariant("small_resident_heap"), ref.invariant("done_once_per_turn")]
    title = "agent reply 到会话"
    statement = "agent 在终端里运行 rex-lark reply，文字和文件经本机 socket 由 bridge 发到绑定的会话。"
    description = "拒绝的两种结局都在 refuse：CLI 把原因原样打印并以退出码 1 结束。"
}

ael.Flow("status_event_to_card") {
    mode = "pipeline"
    trigger = ref.component("rex").operation("watch")
    steps = [
        "rex 事件流送来一条绑定终端的状态记录，Handle 交给 handleStatus。"
        ael.Step(ref.component("bridge_core").operation("filter_status")) {
            action = "记 block_state；working 到达让 Turns 开始一轮；对账的 done、不在 notifyStates 的和已通知过的状态不往下走。"
        }
        ael.Step(ref.component("bridge_outbound").operation("turn_verdict")) {
            action = "按注入与 working 的时间关系，判定这个轮次的 Done 该不该发。"
        }
        ael.Step(ref.component("bridge_outbound").operation("push_status")) {
            action = "进 NotifyQueue：普通状态防抖 800 ms，blocked 保持 30 秒，期间恢复就取消。"
        }
        "防抖或保持到期，NotifyQueue 回调 deliver"
        ael.Step(ref.component("bridge_core").operation("deliver_card")) {
            action = "再核对绑定还在，用 StatusCard 组卡片，PostCard 发到会话，成功后 MarkNotified。"
            on_error = ref.component("bridge_core").operation("enqueue_outbox")
        }
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("tab_state_reaches_chat")]
    preserves = [ref.invariant("done_once_per_turn"), ref.invariant("bind_codes_stay_masked")]
    title = "终端状态到卡片"
    statement = "绑定终端的状态经筛选、轮次判定和防抖后变成一张卡片发到会话，发不出去的进 outbox。"
    description = "Done 只对飞书发起的轮次发，monitor on 时也对本地轮次发；补发见 outbox_flush。"
}

ael.Flow("outbox_flush") {
    mode = "loop"
    trigger = "定时器：bridge 每 OutboxRetryMS（15 秒）触发一轮 flushOutbox。"
    watches = [ref.component("db").state("outbox")]
    steps = [
        "定时器：bridge 每 15 秒触发一轮 flushOutbox。"
        ael.Step(ref.component("db").operation("outbox_due")) {
            action = "OutboxDue 取到期的行；OutboxCanRetry 核对会话仍绑在那次绑定上。"
        }
        ael.Step(ref.component("lark_transport").operation("post")) {
            action = "把卡片补发到会话。"
            on_error = ref.component("bridge_core").operation("enqueue_outbox")
        }
        "收尾"
        ael.Step(ref.component("db").operation("outbox_finish")) {
            action = "发出就 OutboxRemove；会话已换绑或解绑的直接删；入队超过 30 分钟的 OutboxDropExpired。"
        }
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("tab_state_reaches_chat")]
    preserves = [ref.invariant("done_once_per_turn")]
    title = "补发 outbox"
    statement = "bridge 每 15 秒补发一轮发送失败的卡片，补发前核对绑定，发出或过期后删除。"
    description = "补发再失败经 enqueue_outbox 排到下一轮，不回到取到期行那一步。"
}

ael.Flow("terminal_gone_release") {
    mode = "pipeline"
    trigger = ref.component("bridge_core").operation("on_event")
    steps = [
        "rex 事件流报告终端关闭，Handle 交给 handleClosed。"
        ael.Step(ref.component("bridge_core").operation("close_terminal")) {
            action = "先删掉终端的状态行，再逐个 releaseBinding：清 inbound_marks、必要时 HomeClear、Drop 防抖队列和 Turns。"
        }
        ael.Step(ref.component("db").operation("remove_binding")) {
            action = "删除该终端在每个 profile 下的绑定；stream 绑定的监听者收到 end 帧。"
        }
        ael.Step(ref.component("lark_transport").operation("post")) {
            action = "NotifyBlockClosed 时给每个绑定的会话发「终端已退出，绑定已解除」。"
        }
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("tab_state_reaches_chat")]
    title = "终端关闭后解除绑定"
    statement = "终端关闭时 bridge 删掉它的状态与全部绑定，并告知每个绑定的会话。"
    description = "通知失败只记日志，不写 outbox。"
}

# ---------- 绑定 ----------

ael.Flow("bind_code_mint") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("bind_request")
    steps = [
        ael.Step(ref.component("cli").operation("bind_request")) {
            action = "在目标终端里运行：定位 block 与 session，打开 state.db。"
        }
        ael.Step(ref.component("bridge_core").operation("mint_bind_request")) {
            action = "RequestBind 先清理过期 bind 码，再记下终端、profile、模式与过期时间；--mode stream 走 RequestStreamBind。"
        }
        ael.Step(ref.component("bridge_kernel").operation("mint_code")) {
            action = "NewBindCode 生成 6 位无歧义字母表的 bind 码。"
        }
        ael.Step(ref.component("db").operation("pending_bind_add")) {
            action = "写入 pending_binds，默认 10 分钟内有效。"
        }
        "rex-lark bind 打印群里要发的 bind 命令；兑换在另一个时间点，见 bind_code_redeem。"
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("processes_without_terminal")]
    preserves = [ref.invariant("bind_code_redeems_once")]
    title = "生成 bind 码"
    statement = "目标终端里运行 rex-lark bind，生成一个一次性 bind 码写进 state.db 并打印群里要发的 bind 命令。"
    description = "生成与兑换之间隔着用户去群里发消息，所以拆成两条 Flow。"
}

ael.Flow("bind_code_redeem") {
    mode = "pipeline"
    trigger = ref.component("lark_transport").operation("on_message")
    steps = [
        ael.Step(ref.component("lark_transport").operation("on_message")) {
            action = "用户在群里对该 profile 的 bot 发 bind <id>，无需 @。"
        }
        ael.Step(ref.component("lark_events").operation("to_inbound_message")) {
            action = "转成 InboundMessage，第一个词是 bind。"
        }
        ael.Step(ref.component("bridge_core").operation("redeem_bind")) {
            action = "查 bind 码：无效、过期或 profile 不符直接回复原因；终端已退出则作废该码。"
        }
        ael.Step(ref.component("db").operation("bind")) {
            action = "同一个写事务里再核对码、创建绑定、作废码，--home 时设为主渠道。"
        }
        ael.Step(ref.component("lark_transport").operation("post")) {
            action = "回复「已绑定」；该终端的 blocked 卡片与 Done 从此发到此会话。"
        }
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("chat_text_reaches_tab"), ref.requirement("one_machine_many_identities"), ref.requirement("compatible_with_1x")]
    preserves = [ref.invariant("bind_code_redeems_once")]
    title = "兑换 bind 码"
    statement = "群里的 bind 命令把一次性 bind 码换成绑定，同一个 bind 码只能兑换一次。"
    description = "生成见 bind_code_mint。"
}

# ---------- 运行与自愈 ----------

ael.Flow("bridge_start") {
    mode = "pipeline"
    trigger = ref.component("bridge_server").operation("start")
    steps = [
        ael.Step(ref.component("bridge_server").operation("start")) {
            action = "StartBridge：读配置与凭据、定位 rex、打开 state.db、探测 socket；缺默认凭据或已有 bridge 都退出 1。"
        }
        ael.Step(ref.component("lark_transport").operation("start")) {
            action = "每个 profile 一条飞书长连接；默认 profile 起不来算致命，第二身份只记日志。"
            on_error = ref.component("bridge_server").operation("fatal_exit")
        }
        ael.Step(ref.component("bridge_core").operation("bind_inbound")) {
            action = "给每条连接注册 OnMessage，挂起的启动期事件开始投递。"
        }
        ael.Step(ref.component("rex").operation("watch")) {
            action = "拉起 rex events --all --json，断线后重连；连上后对账绑定终端。"
        }
        ael.Step(ref.component("bridge_server").operation("socket_serve")) {
            action = "本机 socket 开始应答 /v1/*。"
        }
        ael.Step(ref.component("bridge_server").operation("serve_loop")) {
            action = "等到 SIGTERM、SIGINT 或致命错误，再逐项 Stop。"
        }
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("one_bridge_per_machine"), ref.requirement("one_machine_many_identities")]
    preserves = [ref.invariant("one_bridge_per_socket"), ref.invariant("files_owner_only")]
    title = "启动 bridge"
    statement = "StartBridge 装配配置、状态库、每条飞书长连接、事件流和本机 socket，然后运行到停止。"
    description = "--dry-run 用 Console 代替飞书连接；launchd 重启后的启动见 watchdog_restart。"
}

ael.Flow("watchdog_restart") {
    mode = "recovery"
    trigger = "定时器：bridge 的 look 每 WatchdogIntervalMS（60 秒）巡检一次。"
    recovers = [ref.component("bridge_server").operation("serve_loop"), ref.component("lark_transport").state("connection")]
    steps = [
        "定时器：look 每 60 秒巡检一次；时钟跳过 SleepJumpMS 当作休眠唤醒，先对账绑定终端。"
        ael.Step(ref.component("lark_transport").operation("health")) {
            action = "读每条连接的 TransportHealth：是否连着、重连次数、最近错误。"
        }
        ael.Step(ref.component("bridge_core").operation("watchdog_check")) {
            action = "默认 profile 连续 3 次未就绪判致命；第二身份只在每条连接都断着时才算。"
        }
        ael.Step(ref.component("bridge_server").operation("fatal_exit")) {
            action = "以退出码 1 结束，launchd 按 KeepAlive 重启。"
        }
        ref.flow("bridge_start")
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("operations_are_observable")]
    title = "watchdog 判致命后重启"
    statement = "默认身份的长连接连续三次巡检未就绪时 bridge 以退出码 1 退出，由 launchd 重启并重新走一遍启动。"
    description = "恢复的是整个 bridge 进程；重启后的对账由 rex 事件流的 connected 事件触发。"
}

ael.Flow("monitor_toggle") {
    mode = "pipeline"
    trigger = ref.component("cli").operation("monitor_cmd")
    steps = [
        ael.Step(ref.component("cli").operation("monitor_cmd")) {
            action = "monitor on、off 或 status；--all 对第二身份逐个切换。"
        }
        "POST /v1/monitor 到达 server，路由把它交给 SetMonitor"
        ael.Step(ref.component("bridge_core").operation("set_monitor")) {
            action = "MonitorSet 写 settings，重启后保留；返回每个绑定终端是否要收到离开提示。"
        }
        ael.Step(ref.component("bridge_core").operation("broadcast_away")) {
            action = "monitorBroadcast 为 true 且是 on 时，把 MonitorAwayText 注入每个绑定终端，五个一组。"
        }
        "bridge 没在运行时 CLI 直接 MonitorSet 写 settings，下次启动生效；monitorBroadcast 为 false 时只切开关，不打扰终端。"
    ]
    effects = { has = ["blocking", "io"] }
    satisfies = [ref.requirement("operations_are_observable")]
    preserves = [ref.invariant("injection_serial_per_terminal")]
    title = "切换 monitor"
    statement = "rex-lark monitor 经 socket 切换 bridge 的 monitor 开关，按 monitorBroadcast 决定是否把离开提示注入终端。"
    description = "monitor on 时本地发起的轮次结束也会发 Done，见 status_event_to_card。"
}
