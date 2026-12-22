import ael
import ael.ref

# ---------- Config：改变行为、不变量或取舍的开关 ----------

ael.Config(ref.component("bridge_outbound"), "debounce_ms") {
    set_at = "boot"
    default = "800"
    title = "状态防抖 debounceMs"
    statement = "普通状态在 NotifyQueue 里的防抖时间；同一终端的新状态替换待发的旧状态。"
    description = "internal/bridge/notifyqueue.go 的 NewNotifyQueue 收下它；测试用可拨动的 Timers。"
}

ael.Config(ref.component("bridge_outbound"), "blocked_hold_ms") {
    set_at = "boot"
    default = "30000"
    title = "blocked 保持 blockedHoldMs"
    statement = "blocked 要持续这么久才发卡片，期间恢复就取消。"
}

ael.Config(ref.component("bridge_outbound"), "notify_states") {
    set_at = "boot"
    default = "blocked,done"
    title = "通知状态 notifyStates"
    statement = "哪些状态会触发卡片：默认 blocked 与 done，可以加上 error。"
    description = "一个列表；handleStatus 用 notifyStatesHas 过滤，不在表里的状态不进 NotifyQueue。"
}

ael.Config(ref.component("bridge_outbound"), "notify_block_closed") {
    set_at = "boot"
    values = ["true", "false"]
    default = "true"
    title = "终端关闭通知 notifyBlockClosed"
    statement = "终端关闭时是否给每个绑定的会话发「终端已退出，绑定已解除」。"
}

ael.Config(ref.component("bridge_outbound"), "tail_lines") {
    set_at = "boot"
    default = "30"
    title = "截屏尾部 tailLines"
    statement = "截屏超出上限时保留最后这么多行。"
    description = "TruncateTail 的三个上限之一：先保留尾部 tailLines 行，再从前面丢弃直到不超过 maxChars。"
}

ael.Config(ref.component("bridge_outbound"), "max_lines") {
    set_at = "boot"
    default = "40"
    title = "截屏行数上限 maxLines"
    statement = "截屏不超过 maxLines 行且不超过 maxChars 时原样放进卡片，否则按 tailLines 截尾。"
}

ael.Config(ref.component("bridge_outbound"), "max_chars") {
    set_at = "boot"
    default = "1200"
    title = "截屏字符上限 maxChars"
    statement = "卡片里的截屏最多这么多 UTF-16 单元，超出时从前面丢行，最后一行前面加省略号。"
}

ael.Config(ref.component("bridge_core"), "submit_delay_ms") {
    set_at = "boot"
    default = "1200"
    title = "回车前等待 submitDelayMs"
    statement = "回退到 rex send 之后等这么久再 send-key enter；草稿仍在输入框时补回车也等这么久。"
}

ael.Config(ref.component("bridge_core"), "submit_verify_ms") {
    set_at = "boot"
    default = "2500"
    title = "提交验证时限 submitVerifyMs"
    statement = "注入后最多等这么久找提交证据，没有就判定未提交并照实回复。"
}

ael.Config(ref.component("bridge_core"), "done_suppress_after_reply_ms") {
    set_at = "boot"
    default = "60000"
    title = "Done 抑制窗口 doneSuppressAfterReplyMs"
    statement = "agent 发过回复之后这么久内的 Done 不再发，卡片不叠加。"
}

ael.Config(ref.component("bridge_core"), "remote_turn_window_ms") {
    set_at = "boot"
    default = "60000"
    title = "飞书轮次窗口 remoteTurnWindowMs"
    statement = "注入后这么久内出现的 working 算飞书发起的轮次，只有这种轮次的结束才发 Done。"
}

ael.Config(ref.component("bridge_core"), "inbound_prefix") {
    set_at = "boot"
    default = "【rex-lark 飞书投递】"
    title = "注入前缀 inboundPrefix"
    statement = "注入文字的前缀，让终端里的 agent 知道这句话来自飞书。"
}

ael.Config(ref.component("bridge_core"), "inbound_template") {
    set_at = "boot"
    default = "{prefix}（默认用 rex-lark reply 回复）{text}"
    title = "注入模板 inboundTemplate"
    statement = "注入文字的模板，{prefix} 与 {text} 会被替换成前缀和原文。"
}

ael.Config(ref.component("bridge_core"), "host_label") {
    set_at = "boot"
    title = "机器名 hostLabel"
    statement = "卡片来源脚注里的机器名，默认是主机名去掉 .local。"
}

ael.Config(ref.component("bridge_core"), "inbox_max_bytes") {
    set_at = "boot"
    default = "209715200"
    title = "inbox 上限 inboxMaxBytes"
    statement = "inbox 的总量上限，默认 200 MiB；超过时 PruneInbox 从最旧的文件删起。"
}

ael.Config(ref.component("bridge_core"), "monitor_broadcast") {
    set_at = "boot"
    values = ["true", "false"]
    default = "true"
    title = "离开提示广播 monitorBroadcast"
    statement = "monitor on 时是否把 monitorAwayText 注入每个绑定终端。"
    description = "关掉后只切开关，终端里的 agent 不会收到「用户已离开」的提示。"
}

ael.Config(ref.component("bridge_core"), "monitor_away_text") {
    set_at = "boot"
    title = "离开提示 monitorAwayText"
    statement = "monitor on 时注入终端的提示文字，告诉 agent 用户已离开、每轮结束用 rex-lark reply 汇报。"
}

ael.Config(ref.component("lark_transport"), "domain") {
    set_at = "boot"
    values = ["feishu", "lark"]
    default = "feishu"
    title = "域名族 domain"
    statement = "长连接与 REST 使用的域名族：飞书（feishu）或 Lark（lark）。"
    description = "REX_LARK_API_BASE 只给测试和测量用，且只接受本机回环地址。"
}

ael.Config(ref.component("rex"), "bin") {
    set_at = "boot"
    title = "rex 可执行文件 rexBin"
    statement = "rex 可执行文件的位置；不设时 ResolveRexBin 按 PATH 与常见安装位置查找。"
}

# ---------- Constraint：今天生效的硬边界 ----------

ael.Constraint("rex_cli_is_the_only_automation_surface") {
    category = "platform"
    scope = [ref.component("rex"), ref.component("bridge_kernel"), ref.component("bridge_core")]
    title = "终端只能经 rex CLI 触达"
    statement = "终端只能经 rex CLI 触达：没有别的 API，也没有别的进程替 bridge 打字。"
    description = "bridge 依赖的只有 terminal.go 的 RexAPI 与 Submitter 两个接口；rex 的输出字段随版本变化，以实测为准。"
}

ael.Constraint("terminal_treats_text_as_keystrokes") {
    category = "platform"
    scope = [ref.component("rex"), ref.component("bridge_core")]
    title = "终端把文字当按键"
    statement = "打进去的文字被终端当作按键：一个 Ctrl-C、ESC 或换行就是一次按键。"
    description = "所以进终端的文字必须先是一行可打印字符，前台不是 agent 时不能打。"
}

ael.Constraint("feishu_event_delivery") {
    category = "platform"
    scope = [ref.component("lark_transport"), ref.component("lark_rest"), ref.component("lark_events")]
    title = "飞书事件的投递方式"
    statement = "飞书把一个应用的事件只投给一条长连接；handler 返回 error 时 SDK 回 500，是否重投由飞书决定；REST 的 tenant token 会过期。"
    description = "长连接就绪之后由 SDK 自动重连，次数不限；lark_rest 在 token 过期或传输失败时刷新并重试。"
}

ael.Constraint("request_and_file_limits") {
    category = "resource"
    scope = [ref.component("bridge_server"), ref.component("lark_rest"), ref.component("bridge_core")]
    title = "请求与文件的大小上限"
    statement = "socket 请求体不超过 MaxBodyBytes（64 KiB）；一条消息最多 10 个附件、单个不超过 MaxResourceBytes（20 MiB）；图片 10 MiB、文件 30 MiB；一次 reply 最多 MaxAgentFiles（4）个文件。"
    description = "超限的请求体排空到 BodyDrainBytes（8 MiB）后拒绝；超限的附件删除临时文件。"
}

ael.Constraint("waits_have_upper_bounds") {
    category = "resource"
    scope = [ref.component("lark_rest"), ref.component("bridge_core"), ref.component("bridge_outbound"), ref.component("cli")]
    title = "每处等待都有上限"
    statement = "每一处等待都有上限：REST 请求 15 秒、上传 60 秒，重试三段 500、1500、4000 ms；提交验证不超过 SubmitVerifyMS；listen 的退避不超过 30 秒；outbox 30 分钟后放弃；bind 码 10 分钟后过期。"
    description = "没有无限等待，也没有无限重试；唯一不设次数上限的是 SDK 的长连接重连，由 watchdog 兜底。"
}

ael.Constraint("v1_surface_is_frozen") {
    category = "compatibility"
    scope = [ref.component("db"), ref.component("config"), ref.component("bridge_server"), ref.component("cli")]
    title = "1.x 的表面不变"
    statement = "1.x 留下的表面不改：state.db 的 schema v4、config.json 的键、socket 的 /v1/* 路由与 JSON 形状、命令行参数与退出码。"
    description = "发到飞书的内容由 test/fixtures/lark-golden.json 守着；listen 的退出码是 0、2、3。"
}

ael.Constraint("secrets_stay_out_of_logs_and_config") {
    category = "security"
    scope = [ref.component("config"), ref.component("profiles"), ref.component("cli"), ref.component("bridge_server"), ref.component("lark_rest")]
    title = "app secret 不进 config.json、日志和卡片"
    statement = "app secret 只存在于环境变量、0600 的 env.sh 与 profiles.json；不进 config.json、日志、卡片和 socket 应答。"
    description = "默认身份的凭据由 ReadCredentials 只从环境变量读；rex-lark launchd install 把它们抄进 env.sh 供 launchd 使用。"
}

ael.Constraint("writes_go_through_store") {
    category = "policy"
    scope = [ref.component("db"), ref.component("bridge_core"), ref.component("cli"), ref.component("bridge_server")]
    title = "state.db 只经 Store 写"
    statement = "state.db 只经 Store 的方法写；Store.Bind 是产生绑定的唯一入口，bridge 与 CLI 两个进程都遵守。"
    description = "reply 与 notify 不写库，经 socket 交给运行中的 bridge；bind 与 bindings 是直接写库的两个子命令。"
}

ael.Constraint("macos_launchd_host") {
    category = "platform"
    scope = [ref.component("cli"), ref.component("bridge_server")]
    title = "常驻只支持 macOS 的 launchd"
    statement = "常驻只支持 macOS 的 launchd：plist 由 rex-lark launchd 生成，RunAtLoad 与 KeepAlive 为真，ThrottleInterval 是 10 秒；bridge 自己只以退出码 1 请求重启。"
    description = "入口的 umask 与各写入点的 0600 都按单用户的 macOS 机器假设。"
}

# ---------- Decision：今天生效的架构选择 ----------

ael.Decision("files_stream_not_buffer") {
    motivated_by = [ref.invariant("small_resident_heap")]
    governs = [ref.component("lark_rest").operation("upload"), ref.component("lark_rest").operation("fetch_resources"), ref.interface("chat_transport")]
    rejected_alternatives = {
        "read_file_into_memory": "一个 30 MiB 的文件就意味着 30 MiB 的堆分配，internal/lark/stream_rss_test.go 按 TotalAlloc 增量的断言会失败。"
    }
    title = "文件流式传输，不整块缓冲"
    statement = "上传和下载都边读边传，不把整个文件读入内存。"
    rationale = "常驻进程的堆只有几 MiB；20 到 30 MiB 的附件一旦进入内存，常驻内存的目标就无法保持。"
}

ael.Decision("inject_one_printable_line") {
    motivated_by = [ref.invariant("chat_text_is_untrusted"), ref.constraint("terminal_treats_text_as_keystrokes")]
    governs = [ref.component("rex").operation("inject"), ref.component("bridge_core").operation("inject_text")]
    rejected_alternatives = {
        "trust_chat_text": "飞书发来的文字不可信，控制字符会原样变成按键。"
        "escape_in_bridge": "在 bridge 层再做一遍会产生两套规则，只有 internal/rex 这一个出口才约束得住。"
    }
    title = "注入文本规范化为单行可打印字符"
    statement = "输入终端的文字先去除控制字符并折叠为一行。"
    rationale = "终端把文字当作按键处理。一个 Ctrl-C、ESC 或换行会打断 agent，或被当作命令执行。"
}

ael.Decision("redeem_bind_atomically") {
    motivated_by = [ref.invariant("bind_code_redeems_once")]
    governs = [ref.component("db").operation("bind"), ref.component("db").state("pending_bind"), ref.component("bridge_core").operation("redeem_bind")]
    rejected_alternatives = {
        "check_then_delete": "并发兑换会产生两个绑定，internal/bridge 的并发兑换测试复现过这条路径。"
    }
    title = "bind 码原子兑换"
    statement = "bind 码的校验、创建绑定和作废在同一个写事务内完成。"
    rationale = "两个会话同时兑换同一个 bind 码时，先查询后删除的两步写法会让两边都通过校验。"
}

ael.Decision("feishu_sdk_enters_by_two_doors") {
    motivated_by = [ref.requirement("compatible_with_1x")]
    governs = [ref.component("cli"), ref.component("lark"), ref.component("bridge"), ref.interface("feishu_open_platform")]
    rejected_alternatives = {
        "wrap_registration_in_lark": "internal/lark 要为一个用不到 app secret 的流程再开一个出口，包的职责反而变得模糊。"
        "cli_calls_raw_http": "注册流程的轮询、按租户切换域名和状态回调都需要重新实现。"
    }
    title = "飞书 SDK 的两个引入点"
    statement = "运行期的飞书调用只在 internal/lark；应用注册流程例外，放在 internal/cli。"
    rationale = "rex-lark init 负责创建应用并把凭据交给用户，此时还没有 app secret；把它放进 internal/lark，会让负责运行期的包同时承担交互流程。"
    description = "internal/cli/cli.go 直接 import oapi-sdk-go/v3/scene/registration。长连接、事件分发和 REST 都在 internal/lark。bridge 的任何文件都不得 import 该 SDK。"
}

ael.Decision("os_exec_not_a_package_rule") {
    governs = [ref.component("rex"), ref.component("bridge_server"), ref.component("cli")]
    rejected_alternatives = {
        "forbid_os_exec_outside_rex": "现有代码立即出现 5 处违禁，该规则只能依赖豁免维持。"
    }
    title = "不以包级规则限制 os/exec"
    statement = "不把 os/exec 限制在 internal/rex；其他包里以子进程调用外部命令的合法用途保持不变。"
    rationale = "os/exec 在三个包的五个文件中都有用途：internal/rex 运行事件流和注入，internal/bridge 用 ps 读取内存并用 exec.LookPath 查找 rex，internal/cli 调用 launchctl。按包禁止会把它们一并禁掉。"
}

ael.Decision("rest_has_one_exit") {
    motivated_by = [ref.constraint("feishu_event_delivery")]
    governs = [ref.component("lark_rest"), ref.component("lark_rest").operation("rest_call"), ref.component("lark_transport").operation("post")]
    rejected_alternatives = {
        "call_sdk_http_directly": "重试、tenant token 刷新和超时会出现多套实现，阻塞的调用没有一致的处理。"
    }
    title = "REST 单一出口"
    statement = "bridge 自身发起的飞书 REST 调用全部经 internal/lark/rest.go 发出。"
    rationale = "重试、tenant token 刷新、超时和 multipart 流式正文集中在一处，调用阻塞时才能给出一致的结果。"
}

ael.Decision("single_bridge_per_socket") {
    motivated_by = [ref.requirement("one_bridge_per_machine"), ref.assumption("events_go_to_one_connection")]
    governs = [ref.component("bridge_server").operation("start"), ref.component("bridge_server").operation("socket_serve"), ref.invariant("one_bridge_per_socket")]
    rejected_alternatives = {
        "allow_two_instances": "飞书把事件分摊给两条连接，同一条消息可能被注入两次或一次都不注入。"
    }
    title = "一个 socket 一个 bridge"
    statement = "同一台机器只允许一个 bridge：启动时探测本机 socket，已有应答就拒绝启动。"
    rationale = "飞书的事件只投给一条长连接；第二个实例只会分摊事件并重复注入。"
}

ael.Decision("outbox_for_failed_cards") {
    motivated_by = [ref.requirement("tab_state_reaches_chat")]
    governs = [ref.component("bridge_core").operation("enqueue_outbox"), ref.component("bridge_core").operation("flush_outbox"), ref.component("db").state("outbox")]
    rejected_alternatives = {
        "drop_failed_cards": "网络抖一下，用户就看不到 agent 卡住。"
        "retry_in_memory": "bridge 重启后待发的卡片全部丢失。"
    }
    title = "发不出去的卡片进 outbox"
    statement = "卡片发不出去时写进 state.db 的 outbox，定时补发并核对绑定，而不是丢掉或在内存里重试。"
    rationale = "blocked 卡片是用户等待的信号，丢掉就没人知道 agent 卡住了；持久化让 bridge 重启后还能补，核对绑定避免旧截屏发到新绑定。"
}

ael.Decision("debounce_before_notify") {
    motivated_by = [ref.tradeoff("debounce_vs_latency")]
    governs = [ref.component("bridge_outbound").operation("push_status"), ref.component("bridge_outbound").config("debounce_ms"), ref.component("bridge_outbound").config("blocked_hold_ms")]
    rejected_alternatives = {
        "notify_every_state": "agent 在两个状态间抖动一次，会话里就多两张卡片。"
        "notify_blocked_immediately": "几秒钟就自愈的卡顿也会打扰用户。"
    }
    title = "状态先防抖再通知"
    statement = "状态事件先在 NotifyQueue 里按终端防抖 800 ms，blocked 保持 30 秒才发。"
    rationale = "同一终端的新状态替换待发的旧状态，抖动被合并；blocked 的保持期过滤掉自愈的卡顿。"
}

ael.Decision("prefer_send_submit") {
    motivated_by = [ref.requirement("injection_is_safe"), ref.assumption("rex_supports_send_submit")]
    governs = [ref.component("rex").operation("inject")]
    rejected_alternatives = {
        "always_type_and_enter": "每次注入多一次调用、多等 SubmitDelayMS；草稿留在输入框的这段时间可能被别的回车提交。"
    }
    title = "优先 rex send --submit"
    statement = "注入优先用 rex send --submit 一次原子提交；旧版 rex 不认这个参数时记住并回退为 rex send 加 send-key enter。"
    rationale = "--submit 在 Rex 一侧原子完成打字与回车，没有草稿被别人看到的窗口。"
}

ael.Decision("verify_submission_by_events") {
    assumes = [ref.assumption("root_state_moves_after_submit")]
    governs = [ref.component("rex").operation("inject"), ref.component("rex").operation("watch"), ref.component("bridge_core").operation("inject_text")]
    rejected_alternatives = {
        "poll_only": "每次注入多出几次 rex 调用，事件流已经在手的证据还要再问一遍。"
        "trust_send": "rex send 只保证打字，回车没有生效时文字留在输入框，没人知道。"
    }
    title = "提交证据先听事件流"
    statement = "提交证据先听 rex 的事件流，沉默才轮询 program_status 与 capture；草稿仍在输入框时再补一次回车。"
    rationale = "事件流在回车后立即给出根状态变化；轮询要多调 rex，但事件流不说话时是唯一的证据。"
}

ael.Decision("cli_goes_through_socket") {
    motivated_by = [ref.requirement("compatible_with_1x"), ref.constraint("writes_go_through_store")]
    governs = [ref.component("cli").operation("agent_send"), ref.component("bridge_server").operation("socket_serve"), ref.component("bridge_core").operation("send_from_agent")]
    rejected_alternatives = {
        "cli_writes_bindings_directly": "引用回复要的 inbound_marks 和 Turns 都在 bridge 进程的内存里，CLI 另写一份就会分叉。"
    }
    title = "reply 与 notify 经 socket"
    statement = "reply、notify 和 monitor 经本机 socket 交给运行中的 bridge，CLI 不在别处写 bindings。"
    rationale = "引用回复要的 inbound_marks 和 Turns 都在 bridge 进程的内存里；两个进程各写一份状态就会分叉。bind 与 bindings 是例外：它们在 bridge 之外生成 bind 码和按规则建绑定。"
}

ael.Decision("launchd_and_watchdog") {
    assumes = [ref.assumption("launchd_restarts_the_bridge"), ref.assumption("feishu_ws_reconnects_forever")]
    governs = [ref.component("bridge_core").operation("watchdog_check"), ref.component("bridge_server").operation("fatal_exit"), ref.component("bridge_server").operation("serve_loop"), ref.component("cli").operation("launchd_cmd")]
    rejected_alternatives = {
        "restart_transport_in_process": "进程内再建一条连接，事件会被两条连接分摊。"
        "never_restart": "断网或休眠唤醒后 bridge 可能永远收不到事件。"
    }
    title = "launchd 托管，watchdog 请求重启"
    statement = "bridge 由 launchd 托管：进程内的 watchdog 发现默认身份的长连接救不回来时以退出码 1 退出，launchd 再把它拉起来。"
    rationale = "SDK 的自动重连次数不限，卡死的连接不会被它放弃；进程外重启是最后一招。"
}

# ---------- Tradeoff：结构性的取舍 ----------

ael.Tradeoff("debounce_vs_latency") {
    via = [ref.component("bridge_outbound").operation("push_status"), ref.component("bridge_outbound").config("debounce_ms"), ref.component("bridge_outbound").config("blocked_hold_ms")]
    sides = [
        ael.TradeoffSide { item = ref.invariant("done_once_per_turn"), direction = "improves", explanation = "同一终端的抖动被合并，一个轮次不会连发几张状态卡片。" }
        ael.TradeoffSide { item = ref.requirement("tab_state_reaches_chat"), direction = "degrades", explanation = "blocked 卡片晚 30 秒才到，其他状态晚 800 ms；30 秒内自愈的卡顿用户看不到。" }
    ]
    title = "通知延迟对卡片数量"
    statement = "状态事件先防抖再发：用 800 ms 与 blocked 的 30 秒换更少的卡片。"
    rationale = "agent 在 working 与 blocked 之间来回是常态，每个状态都发就是刷屏。"
}

ael.Tradeoff("startup_queue_vs_failing_fast") {
    via = [ref.component("lark_transport").operation("on_message"), ref.component("lark_transport").state("startup_queue")]
    sides = [
        ael.TradeoffSide { item = ref.requirement("chat_text_reaches_tab"), direction = "improves", explanation = "bridge 装配期间到达的事件先挂起，handler 注册后照常投递，不丢消息。" }
        ael.TradeoffSide { item = ref.invariant("small_resident_heap"), direction = "degrades", explanation = "启动期多一份最多 50 条事件的缓存，超出即返回错误交给飞书重投。" }
    ]
    title = "启动期挂起对快速失败"
    statement = "handler 未就绪时把事件挂起在内存里，最多 50 条，而不是立刻返回错误。"
    rationale = "飞书是否重投失败的请求不由本仓库控制，挂起比赌重投可靠。"
}

ael.Tradeoff("stream_buffer_vs_memory") {
    via = [ref.component("bridge_core").state("streams"), ref.component("bridge_core").operation("attach_listener")]
    sides = [
        ael.TradeoffSide { item = ref.requirement("processes_without_terminal"), direction = "improves", explanation = "监听者没连着的时候消息先进缓存，上线后先补发，脚本不必一直在线。" }
        ael.TradeoffSide { item = ref.invariant("small_resident_heap"), direction = "degrades", explanation = "每个 stream 绑定最多缓存 50 条、保留 30 分钟，绑定多时这部分内存随绑定数增长。" }
    ]
    title = "stream 缓存对内存"
    statement = "stream 绑定的消息在没有监听者时缓存最近 50 条、30 分钟。"
    rationale = "监听者是短命进程，缓存让它错过的消息不至于丢。"
}

ael.Tradeoff("submission_verification_vs_speed") {
    via = [ref.component("rex").operation("inject"), ref.component("bridge_core").config("submit_verify_ms")]
    sides = [
        ael.TradeoffSide { item = ref.requirement("injection_is_safe"), direction = "improves", explanation = "没有提交证据就补回车、再没有就照实回复，文字不会悄悄留在输入框。" }
        ael.TradeoffSide { item = ref.requirement("chat_text_reaches_tab"), direction = "degrades", explanation = "一条注入在提交验证结束前占着该终端的串行链，同一终端排队的消息要多等。" }
    ]
    title = "提交验证对吞吐"
    statement = "每次注入都等到提交证据才返回，同一终端的下一条消息排在后面。"
    rationale = "没有验证的注入是把文字扔进一个不知道有没有按回车的输入框。"
}

ael.Tradeoff("bind_code_ttl_vs_usability") {
    via = [ref.component("bridge_core").operation("mint_bind_request"), ref.component("bridge_core").operation("redeem_bind")]
    sides = [
        ael.TradeoffSide { item = ref.invariant("bind_code_redeems_once"), direction = "improves", explanation = "bind 码 10 分钟后过期，泄露的码只有很短的窗口可以被兑换。" }
        ael.TradeoffSide { item = ref.requirement("chat_text_reaches_tab"), direction = "degrades", explanation = "用户超过 10 分钟才去群里发 bind 就得在终端里重新生成。" }
    ]
    title = "bind 码有效期对易用性"
    statement = "bind 码默认 10 分钟内有效，--ttl 可调。"
    rationale = "bind 码是六位无歧义字母表，猜中的概率随有效期增长。"
}

ael.Tradeoff("watchdog_vs_false_restarts") {
    via = [ref.component("bridge_core").operation("watchdog_check"), ref.component("bridge_server").operation("fatal_exit")]
    sides = [
        ael.TradeoffSide { item = ref.requirement("operations_are_observable"), direction = "improves", explanation = "救不回来的长连接三次巡检后进程重启，launchd 十秒内把它拉起来。" }
        ael.TradeoffSide { item = ref.requirement("processes_without_terminal"), direction = "degrades", explanation = "一次误判的重启会清空 stream 缓存和 inbound_marks，离线的监听者丢掉这 30 分钟的消息。" }
    ]
    title = "watchdog 自愈对误重启"
    statement = "连续三次巡检未就绪就退出让 launchd 重启，代价是误判时丢掉内存里的状态。"
    rationale = "没有 watchdog，一条卡死的连接会让 bridge 静默地再也收不到事件。"
}

ael.Tradeoff("serial_injection_vs_throughput") {
    via = [ref.component("rex").operation("inject"), ref.component("rex").state("inject_chains")]
    sides = [
        ael.TradeoffSide { item = ref.invariant("injection_serial_per_terminal"), direction = "improves", explanation = "同一终端一次只跑一条注入，两条消息不会在输入框里交错。" }
        ael.TradeoffSide { item = ref.requirement("chat_text_reaches_tab"), direction = "degrades", explanation = "同一终端的第二条消息要等第一条确认提交，最坏情况多等 SubmitVerifyMS。" }
    ]
    title = "串行注入对吞吐"
    statement = "每个终端一条串行链，注入按先后顺序执行。"
    rationale = "两条注入同时打字，回车会把谁的文字提交进去说不准。"
}

ael.Tradeoff("redaction_vs_fidelity") {
    via = [ref.component("bridge_outbound").operation("build_card"), ref.component("bridge_kernel").operation("clean_capture")]
    sides = [
        ael.TradeoffSide { item = ref.invariant("bind_codes_stay_masked"), direction = "improves", explanation = "卡片里的 bind 码被打码，看到卡片的人不能拿它去兑换绑定。" }
        ael.TradeoffSide { item = ref.requirement("tab_state_reaches_chat"), direction = "degrades", explanation = "卡片里的截屏去掉了边框行并按 tailLines、maxLines、maxChars 截断，不再是终端的原文。" }
    ]
    title = "打码与截断对原样呈现"
    statement = "卡片里的截屏先打码 bind 码、去掉边框行并截断尾部。"
    rationale = "卡片发在群聊里，任何能看到群的人都不该从卡片拿到 bind 码。"
}

# ---------- Assumption：承重但未验证的前提 ----------

ael.Assumption("feishu_redelivers_failed_events") {
    title = "处理失败的事件会被飞书重投"
    statement = "handler 返回错误的事件，飞书会重新投递。"
    description = "SDK 在 handler 返回 error 时回应 500；之后是否重投由飞书决定，本仓库未验证。"
    if_broken = "启动期挂起队列溢出的事件会丢失，对应的消息不会进入终端。"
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

ael.Assumption("rex_supports_send_submit") {
    title = "当前 Rex 支持 send --submit"
    statement = "机器上的 rex 认得 send --submit；不认的时候 internal/rex 会记住并回退。"
    description = "回退路径靠 stderr 的 unknown flag 判定，只在第一次注入时探测一次。"
    if_broken = "每次注入退回 rex send 加等待 SubmitDelayMS 再 send-key enter，草稿在输入框里停留更久。"
}

ael.Assumption("launchd_restarts_the_bridge") {
    title = "launchd 会重启 bridge"
    statement = "bridge 以退出码 1 退出后，launchd 按 KeepAlive 在 ThrottleInterval（10 秒）内重启它。"
    description = "plist 由 rex-lark launchd install 生成并安装。"
    if_broken = "watchdog 判致命后 bridge 退出，但没有人把它拉起来，直到用户手动启动。"
}

ael.Assumption("feishu_ws_reconnects_forever") {
    title = "SDK 的长连接会一直重连"
    statement = "就绪之后连接断开，oapi-sdk-go 的 ws.Client 会自己重连，次数不限，直到进程退出。"
    description = "WithAutoReconnect 打开；每次重连 WithOnReconnected 把 Reconnects 加一。"
    if_broken = "断网恢复后连接停在 reconnecting，watchdog 在三次巡检后重启进程。"
}
