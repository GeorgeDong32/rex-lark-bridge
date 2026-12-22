import ael
import ael.ref

# ---------- cli：cli.go、launchd.go 与 listen.go 文件级强连通，整包一个叶子 ----------

ael.Operation(ref.component("cli"), "dispatch") {
    title = "分派子命令"
    statement = "Main 按第一个词分派子命令：init、skill install、bind、listen、start、status、monitor、bindings、profile、send、reply、notify、launchd；不认识的打印 usage，退出码 1。"
    description = "send 是 reply 的老名字，参数相同；flag 与 first 是所有子命令共用的参数读取函数。"
    errors = {
        "usage": "参数不全或不认识，stdout 打印 usage，退出码 1"
    }
}

ael.Operation(ref.component("cli"), "init_app") {
    title = "init 扫码建应用"
    statement = "cmdInit 用 SDK 的 RegisterApp 在终端里画二维码，等用户扫码建应用，最后打印 LARK_APP_ID 与 LARK_APP_SECRET 的 export 行。"
    description = "二维码由 qrterminal 的 GenerateHalfBlock 写到 stdout；注册流程的轮询、按租户切换域名和状态回调都在 SDK 的 scene/registration 里。"
    errors = {
        "register_failed": "扫码超时、被取消或飞书拒绝，退出码 1"
    }
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "bind_request") {
    calls = [
        ref.component("rex").operation("inspect")
        ref.component("db").operation("open")
        ref.component("bridge_core").operation("mint_bind_request")
        ref.component("db").operation("pending_bind_add")
    ]
    title = "bind 生成 bind 码"
    statement = "cmdBind 在目标终端的进程里运行：打开 state.db，调 RequestBind 或 RequestStreamBind 生成 bind 码，打印群里要发的 bind 命令。"
    description = "--block 指定终端，默认当前 REX_BLOCK；--ttl 调整有效期；--profile 指定身份；--home 把兑换的会话设为主渠道；--mode stream --label 生成不指向终端的 bind 码。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "bindings_cmd") {
    calls = [
        ref.component("db").operation("open")
        ref.component("db").operation("list_bindings")
        ref.component("db").operation("bind")
        ref.component("db").operation("remove_binding")
        ref.component("lark_rest").operation("rest_call")
    ]
    title = "bindings 子命令"
    statement = "cmdBindings 列出、添加或删除绑定：ls 打印每个会话绑在哪个终端，add 不带 bind 码只按规则建绑定，rm 解绑；都直接走 Store。"
    description = "bridge 没在运行时，ls 用 NewRest 查会话名；add --mode stream 建不指向终端的绑定。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "profile_cmd") {
    calls = [ref.component("profiles").operation("load"), ref.component("profiles").operation("save")]
    title = "profile 子命令"
    statement = "cmdProfile 的 ls 列出 profile，add 从 .env 读凭据写进 profiles.json，rm 删除。"
    effects = ["io"]
}

ael.Operation(ref.component("cli"), "agent_send") {
    calls = [ref.component("bridge_server").operation("socket_client"), ref.component("rex").operation("inspect")]
    interface = ref.interface("local_socket_v1")
    satisfies = [ref.requirement("agent_replies_from_tab"), ref.requirement("processes_without_terminal")]
    pre = ["bridge 在运行；否则提示先 rex-lark launchd restart 或 start"]
    post = ["OK 时打印已发送的渠道与文件；拒绝时原样打印原因并以退出码 1 结束"]
    errors = {
        "refused": "bridge 返回 OK=false，原因原样打印，退出码 1"
        "no_bridge": "socket 没人应答，提示先启动 bridge，退出码 1"
    }
    title = "reply 与 notify"
    statement = "cmdAgentSend 处理 reply 与 notify：把文字、渠道与 --file 打包成 SendRequest，经 Client.Send 交给 bridge；CLI 自身不写 state.db。"
    description = "在终端里运行时按 REX_BLOCK 定位绑定；stream 绑定用 --chat 指定。--to 指定渠道；reply 不带 --to 时由 bridge 决定发到哪。一次最多 MaxAgentFiles（4）个文件。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "status_cmd") {
    calls = [
        ref.component("bridge_server").operation("socket_client")
        ref.component("db").operation("open")
        ref.component("bridge_outbound").operation("status_text")
        ref.component("db").operation("settings")
        ref.component("db").operation("home")
    ]
    satisfies = [ref.requirement("operations_are_observable")]
    title = "status 子命令"
    statement = "cmdStatus 经 socket 取 StatusResponse 打印连接、绑定、stream 与 outbox；bridge 没在运行时自己打开 state.db，用 LocalStatus 与 LiveBindings 现算。"
    description = "现算前列出前先清理过期的 bind 码；RSS 来自 StatusResponse，现算时没有。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "monitor_cmd") {
    calls = [ref.component("bridge_server").operation("socket_client"), ref.component("db").operation("open"), ref.component("db").operation("settings")]
    interface = ref.interface("local_socket_v1")
    title = "monitor 子命令"
    statement = "cmdMonitor 切换 monitor：bridge 在运行时经 POST /v1/monitor，离开提示是否注入终端由 bridge 的 monitorBroadcast 决定；bridge 没在运行时直接 MonitorSet 写进 settings，下次启动生效。"
    description = "MonitorOutcome 区分 bridge 应答、socket 没人应答和请求出错；--all 对第二身份逐个切换。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "listen_cmd") {
    calls = [ref.component("bridge_server").operation("socket_client"), ref.component("cli").operation("listen_backoff")]
    interface = ref.interface("local_socket_v1")
    satisfies = [ref.requirement("processes_without_terminal")]
    errors = {
        "2": "会话不是 stream 绑定，或缺少 --chat"
        "3": "该 stream 绑定已有其他监听者"
    }
    title = "listen 接收端"
    statement = "cmdListen 连 GET /v1/inbound，把 stream 绑定的消息一行一个 JSON 写到 stdout；断开后经 ListenPause 退避重连，收到 end 帧退出 0。"
    description = "可带多个 --chat；按 --profile 选身份，默认是默认身份。"
    effects = ["blocking", "io"]
}

ael.Operation(ref.component("cli"), "listen_backoff") {
    title = "listen 退避重连"
    statement = "ListenPause 决定重连前等多久：上一次的流存活超过 ListenStableMS（10 秒）就从 ListenBackoffFirstMS（1 秒）重新开始，否则翻倍，上限 ListenBackoffMaxMS（30 秒）。"
    description = "sleepUnlessStopped 让 SIGTERM 与 SIGINT 立即结束等待。断线后的恢复动作，不回到读流的主链。"
    effects = ["blocking"]
}

ael.Operation(ref.component("cli"), "skill_install") {
    calls = [ref.component("assets").operation("skill")]
    title = "skill install"
    statement = "cmdSkillInstall 把 assets.SkillMD 写到 ~/.pi/agent/skills/rex-lark/SKILL.md，内容相同就不写。"
}

ael.Operation(ref.component("cli"), "launchd_cmd") {
    calls = [ref.component("bridge_server").operation("socket_client"), ref.component("config").operation("credentials")]
    satisfies = [ref.requirement("operations_are_observable")]
    title = "launchd 子命令"
    statement = "cmdLaunchd 的 install 生成 env.sh、启动包装脚本和 plist 并装进 ~/Library/LaunchAgents；restart 用 launchctl kickstart 重启并等新的 bridge 应答；另有 status 与 uninstall。"
    description = "LaunchdLabel 是 rex-lark-bridge。env.sh 里是当前 shell 的 LARK_APP_ID 与 LARK_APP_SECRET，权限 0600；launchd 包装脚本先 source 它再启动 bridge。当前 shell 没有这两个变量时拒绝安装。"
    errors = {
        "no_credentials": "当前 shell 里没有 LARK_APP_ID / LARK_APP_SECRET，无法写 env.sh，退出码 1"
        "bootstrap_failed": "launchctl bootstrap 失败，原样打印 launchctl 的输出"
    }
    effects = ["blocking", "io"]
}
