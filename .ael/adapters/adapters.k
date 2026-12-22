import ael
import ael.ref

# ---------- entry ----------

ael.Operation(ref.component("entry"), "main") {
    calls = [ref.component("cli").operation("dispatch")]
    title = "进程入口 main"
    statement = "main 先 syscall.Umask(0077)，再 os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))。"
    description = "之后新建的每个文件和目录默认仅本用户可读写，各写入点再显式收紧权限。"
}

# ---------- rex：唯一执行 rex 命令行的包 ----------

ael.Operation(ref.component("rex"), "resolve_bin") {
    title = "定位 rex"
    statement = "ResolveRexBin 按 rexBin 配置、PATH 和常见安装位置找到 rex 可执行文件，找不到时说明去哪里装。"
    description = "bridge 与 CLI 在启动时各调一次。"
    effects = ["io"]
}

ael.Operation(ref.component("rex"), "run") {
    interface = ref.interface("rex_api")
    errors = {
        "spawn": "找不到或起不来 rex，CliError"
        "bad_output": "输出不是约定的 JSON"
        "timeout": "调用超过调用方给定的时限"
    }
    title = "执行一条 rex 命令"
    statement = "Cli.Run 以子进程执行一条 rex 命令并解析 JSON：MaxEventLine 把单行限制在 1 MiB，超时由调用方给定，失败归成 CliError。"
    description = "调用方用 MapLimit 把并发压在 REXConcurrency（5）以内。"
    effects = ["blocking", "io", "allocates"]
}

ael.Operation(ref.component("rex"), "inspect") {
    calls = [ref.component("rex").operation("run")]
    interface = ref.interface("rex_api")
    title = "查询终端状态"
    statement = "InspectBlock、BlockProcess、ProgramStatus、ListBlocks 和 ListSessions 是 bridge 向 rex 问终端状态的全部调用。"
    description = "InspectResult 带终端的标签、路径与 7501 根记录；ProcessInfo 带前台进程。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("rex"), "watch") {
    calls = [ref.component("rex").operation("run")]
    interface = ref.interface("rex_api")
    errors = {
        "stream_ended": "事件流断开，按 stableAfter 决定立刻重连还是退避"
    }
    title = "读 rex 事件流"
    statement = "Watch 拉起 rex events --all --json 读 NDJSON 事件流，断开后重连：撑过 stableAfter（10 秒）的流立刻重连，10 秒内就断的退避。"
    description = "connected 与 disconnected 也作为事件交给 bridge，bridge 在重新连上后对账。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("rex"), "resync") {
    calls = [ref.component("rex").operation("inspect")]
    title = "对账绑定终端"
    statement = "ResyncBound 对每个绑定终端调 ProgramStatus 与 InspectBlock 取当前状态，MapLimit 五个一组，结果当作对账事件交给 Handle。"
    description = "在事件流连上、时钟跳变和 bridge 启动时各做一次。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("rex"), "inject") {
    calls = [ref.component("rex").operation("inspect"), ref.component("rex").operation("run"), ref.component("rex").operation("capture")]
    reads = [ref.component("rex").state("inject_chains")]
    writes = [ref.component("rex").state("inject_chains")]
    interface = ref.interface("rex_api")
    preserves = [ref.invariant("chat_text_is_untrusted"), ref.invariant("injection_serial_per_terminal"), ref.invariant("injection_skips_foreign_foreground")]
    pre = ["文字是调用方要打进终端的原文，可以含换行与制表符", "blockID 与 sessionID 指向一个存在的终端"]
    post = ["返回 InjectResult：OK 与原因；OK 时事件流或截屏给出了提交证据"]
    errors = {
        "gone": "终端或会话已不存在"
        "not_submitted": "打了字、补了回车仍没有提交证据"
        "foreign_foreground": "上报根记录的 agent 已不是前台进程，不注入"
    }
    title = "注入一行文字"
    statement = "Terminal.Inject 先 StripControlChars 并把制表符换成空格压成一行，再在同一终端的串行链上执行：查终端、7501 根记录与前台进程，优先 rex send --submit，旧版 rex 回退为 rex send 加 send-key enter。"
    description = "提交证据先听事件流（SubmitEventGraceMS 200 ms），沉默才每 SubmitPollMS（600 ms）轮询 program_status 和 capture；草稿还在输入框就再等 SubmitDelayMS 补一次回车。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("rex"), "capture") {
    calls = [ref.component("rex").operation("run")]
    interface = ref.interface("rex_api")
    title = "截屏"
    statement = "Cli.Capture 调 rex capture 取截屏，StripAnsi 去掉转义序列，DraftPending 判断输入框里是否还有草稿。"
    effects = ["blocking", "io"]
}

ael.State(ref.component("rex"), "inject_chains") {
    form = "pool"
    persistence = "memory"
    access = "owner_only"
    concurrency = "mutex"
    consistency = "每个 block 一条 chain，先到的注入先执行；Queued 报告排队数"
    title = "每终端一条注入串行链"
    statement = "Terminal 在内存里为每个终端维持一条串行链，同一终端的注入一次只跑一条，其余排队。"
    description = "进程重启即清空；Terminal 在 CLI 进程里只活一条命令的时间。"
}

# ---------- db：Store 是产生绑定的唯一入口 ----------

ael.Operation(ref.component("db"), "open") {
    interface = ref.interface("state_db_v4")
    errors = {
        "newer_schema": "PRAGMA user_version 高于 schemaVersion（4），拒绝打开"
    }
    preserves = [ref.invariant("schema_v4_stays_readable"), ref.invariant("files_owner_only")]
    title = "打开 state.db"
    statement = "Open 打开 state.db：user_version 高于 4 就拒绝，journal_mode=WAL，busy_timeout 5000，目录 0700、已有文件 0600。"
    description = "同一个路径的写入先过进程内的 turnstile 互斥锁，再由 SQLite 的 busy_timeout 处理跨进程竞争。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("db"), "bind") {
    writes = [ref.component("db").state("bindings"), ref.component("db").state("pending_bind"), ref.component("db").state("outbox"), ref.component("db").state("settings")]
    interface = ref.interface("state_db_v4")
    preserves = [ref.invariant("bind_code_redeems_once")]
    pre = ["调用方已在事务外查过一次 bind 码（带码时）"]
    post = ["恰好一个绑定存在，bind 码已作废，待补发的旧卡片已清理"]
    errors = {
        "bind_rules": "同一会话已有绑定、投递模式不同或终端属于另一个 profile"
        "bind_code": "码不存在、已过期或 profile 不符"
    }
    title = "创建绑定"
    statement = "Store.Bind 在一个写事务里校验 bind 码、创建绑定并作废该码；不带码的 BindInput 只执行绑定规则。"
    description = "绑定规则：同一 profile 下一个会话恰好一个绑定；更换投递模式须先 unbind；一个终端只属于一个 profile。换绑时清理该会话待补发的卡片，--home 时把该会话设为主渠道。"
}

ael.Operation(ref.component("db"), "remove_binding") {
    writes = [ref.component("db").state("bindings")]
    interface = ref.interface("state_db_v4")
    title = "删除绑定"
    statement = "RemoveBinding 删除一个 profile 下一个会话的绑定。"
}

ael.Operation(ref.component("db"), "list_bindings") {
    reads = [ref.component("db").state("bindings")]
    interface = ref.interface("state_db_v4")
    title = "读 bindings"
    statement = "ListBindings、BindingByChat、BindingByBlock 和 ListBindingsByBlock 是读 bindings 的全部入口。"
}

ael.Operation(ref.component("db"), "settings") {
    reads = [ref.component("db").state("settings")]
    writes = [ref.component("db").state("settings")]
    interface = ref.interface("state_db_v4")
    title = "读写 settings"
    statement = "SettingGet 与 SettingSet 读写 settings 表的一个键，MonitorGet 与 MonitorSet 读写 monitor 开关。"
}

ael.Operation(ref.component("db"), "home") {
    reads = [ref.component("db").state("settings")]
    writes = [ref.component("db").state("settings")]
    interface = ref.interface("state_db_v4")
    title = "主渠道 home"
    statement = "HomeGet、HomeSet、HomeClear、HomeClearChat 与 HomeChatIDs 维护每个终端的主渠道。"
    description = "主渠道存在 settings 表里，键由 profile 与 blockID 拼成。"
}

ael.Operation(ref.component("db"), "pending_bind_add") {
    writes = [ref.component("db").state("pending_bind")]
    interface = ref.interface("state_db_v4")
    title = "写入 bind 码"
    statement = "PendingBindAdd 写入一个 bind 码及其 profile、投递模式、终端与过期时间；PendingBindSetWantsHome 标记兑换后设为主渠道。"
}

ael.Operation(ref.component("db"), "pending_bind_remove") {
    reads = [ref.component("db").state("pending_bind")]
    writes = [ref.component("db").state("pending_bind")]
    interface = ref.interface("state_db_v4")
    title = "查、删与清理 bind 码"
    statement = "PendingBindGet 查码，PendingBindRemove 删码，PendingBindsPurgeExpired 清理全部过期码。"
    description = "生成 bind 码、群里的 bind 命令和 status 在动作之前都会先清理过期码。"
}

ael.Operation(ref.component("db"), "block_state") {
    reads = [ref.component("db").state("block_state")]
    writes = [ref.component("db").state("block_state")]
    interface = ref.interface("state_db_v4")
    title = "终端状态 block_state"
    statement = "BlockStateGet 与 BlockStateUpsert 记终端最近的状态，MarkNotified 记通知时间，BlockStateDelete 在终端关闭时清掉。"
    description = "已通知过的状态不重发、Done 只发一次，靠的是 LastState 与 LastNotifiedAt。"
}

ael.Operation(ref.component("db"), "outbox_add") {
    writes = [ref.component("db").state("outbox")]
    interface = ref.interface("state_db_v4")
    title = "outbox 入队"
    statement = "OutboxAdd 写入一张待补发的卡片，入队时核对会话仍绑在那次绑定上。"
}

ael.Operation(ref.component("db"), "outbox_due") {
    reads = [ref.component("db").state("outbox")]
    interface = ref.interface("state_db_v4")
    title = "outbox 到期查询"
    statement = "OutboxDue 列出到期的行，OutboxCanRetry 核对绑定还在，OutboxPending 供 status 计数。"
}

ael.Operation(ref.component("db"), "outbox_finish") {
    writes = [ref.component("db").state("outbox")]
    interface = ref.interface("state_db_v4")
    title = "outbox 收尾"
    statement = "OutboxRemove 删除已发出的行，OutboxFailed 排到下一次重试，OutboxDropExpired 放弃入队超过 30 分钟的卡片。"
}

# ---------- 状态：db ----------

ael.State(ref.component("db"), "bindings") {
    form = "store"
    persistence = "disk"
    access = "shared_read"
    concurrency = "mutex"
    consistency = "写入在一个事务内完成；跨进程由 busy_timeout 排队"
    title = "绑定表 bindings"
    statement = "bindings 表保存会话与终端或 stream 进程的对应关系，按 profile 区分。"
    description = "inject 绑定指向一个 Rex 终端；stream 绑定不指向终端，由运行 rex-lark listen 的进程服务。只通过 Store 的方法读写，Store.Bind 是创建绑定的唯一入口。"
    preserves = [ref.invariant("bind_code_redeems_once")]
}

ael.State(ref.component("db"), "pending_bind") {
    form = "store"
    persistence = "disk"
    access = "shared_read"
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
            via = [ref.component("db").operation("pending_bind_remove")]
            condition = "发起 bind 的终端已退出，或 bind 码超过 BindTTLMS（10 分钟）"
        }
    ]
    preserves = [ref.invariant("bind_code_redeems_once")]
    title = "bind 码表 pending_binds"
    statement = "pending_binds 表保存已生成、尚未兑换的一次性 bind 码。"
    description = "6 位，默认 10 分钟内有效。兑换或作废后该行即删除，表中只有待兑换的 bind 码。"
}

ael.State(ref.component("db"), "outbox") {
    form = "store"
    persistence = "disk"
    access = "shared_read"
    concurrency = "mutex"
    consistency = "补发前核对绑定；绑定已变的卡片不再发送"
    phases = ["queued", "sent", "dropped"]
    transitions = [
        ael.Transition {
            from = "queued"
            to = "sent"
            via = [ref.component("db").operation("outbox_finish")]
            condition = "补发成功"
        }
        ael.Transition {
            from = "queued"
            to = "dropped"
            via = [ref.component("db").operation("outbox_finish")]
            condition = "会话的绑定已变更，或入队超过 30 分钟"
        }
    ]
    title = "待补发表 outbox"
    statement = "outbox 表保存发送失败的 blocked 与 error 卡片，等待补发。"
    description = "每 OutboxRetryMS（15 秒）重试一次。Done 卡片不入队。"
}

ael.State(ref.component("db"), "settings") {
    form = "store"
    persistence = "disk"
    access = "shared_read"
    concurrency = "mutex"
    title = "设置表 settings"
    statement = "settings 表保存 monitor 开关和每个终端的主渠道。"
}

ael.State(ref.component("db"), "block_state") {
    form = "store"
    persistence = "disk"
    access = "shared_read"
    concurrency = "mutex"
    consistency = "每个终端一行，状态与通知时间一起更新"
    preserves = [ref.invariant("done_once_per_turn")]
    title = "终端状态表 block_state"
    statement = "block_state 表保存每个终端最近的状态、状态时间与最近一次通知的时间，重启后 Done 的判定靠它。"
}

# ---------- profiles ----------

ael.Operation(ref.component("profiles"), "load") {
    calls = [ref.component("config").operation("credentials")]
    title = "读 profile"
    statement = "Load 先用默认身份的环境变量凭据（ReadCredentials），再读 profiles.json 里其余 profile；Get、IsKnown 与 Names 回答某个 profile 是否存在、叫什么、凭据是什么。"
    description = "名字不合规或凭据缺项的条目被跳过；默认身份 rex 永远排在第一个。"
    effects = ["io"]
}

ael.Operation(ref.component("profiles"), "save") {
    preserves = [ref.invariant("files_owner_only")]
    title = "写 profile"
    statement = "Save 写入或更新一个 profile，Remove 删除；ParseEnvFile 解析 .env 里的 FEISHU_APP_ID 与 FEISHU_APP_SECRET。"
    description = "文件权限 0600，写入时保留其余条目的原始格式。"
    effects = ["io"]
}

# ---------- config ----------

ael.Operation(ref.component("config"), "load") {
    title = "读 config.json"
    statement = "Load 读 config.json 并与 Defaults 合并，未知键原样保留；文件不存在时用默认值。"
    effects = ["io"]
}

ael.Operation(ref.component("config"), "save") {
    preserves = [ref.invariant("files_owner_only")]
    title = "写 config.json"
    statement = "Save 写回 config.json，文件 0600、目录 0700，保留未知键。"
    effects = ["io"]
}

ael.Operation(ref.component("config"), "credentials") {
    title = "读默认身份的凭据"
    statement = "ReadCredentials 只从环境变量 LARK_APP_ID 与 LARK_APP_SECRET 读默认身份的凭据，不读任何文件。"
    description = "app secret 不落盘；rex-lark init 打印的 export 行由用户写进 shell 配置。"
}

ael.Operation(ref.component("config"), "paths") {
    preserves = [ref.invariant("files_owner_only")]
    title = "配置目录下的路径"
    statement = "Dir、Path、DBPath、SockPath、InboxDir、LogPath、EnvShPath 与 WrapperPath 由 REX_LARK_HOME 或 ~/.config/rex-lark 推出。"
    description = "新建的目录与文件仅本用户可读写；REX_LARK_HOME 只给测试和测量用。"
}

# ---------- jstext ----------

ael.Operation(ref.component("jstext"), "trim") {
    effects = { forbids = ["io", "blocking"] }
    title = "JS 的 trim"
    statement = "Trim 去掉 JavaScript 的 \\s 定义的空白，IsSpace 判断一个 rune 是否属于它。"
}

# ---------- assets ----------

ael.Operation(ref.component("assets"), "skill") {
    title = "内嵌的 skill"
    statement = "SkillMD 是构建时嵌入的 skill/SKILL.md，skill install 把它写到 ~/.pi/agent/skills/rex-lark。"
    description = "内容已相同就不重写。"
    effects = ["io"]
}
