# rex-lark-bridge

rex-lark-bridge 把 [Rex](https://superlogical.com/rex) 终端里的 agent 和飞书（Lark）连起来。它是一个 Go 二进制，一台机器跑一个进程。

- 终端到飞书：agent 卡住时，bridge 把一张 blocked 卡片推到绑定的群或私聊，卡片带截屏尾部。一轮正常结束时发一行 `✅ Done`。从飞书发起的轮次一定发。本地敲出来的轮次，只有开了 `rex-lark monitor on` 才发。
- 飞书到终端：群里和私聊里的每句话都注入绑定的终端，不用 @ 机器人。图片和文件先下载到本地，路径随文字一起注入。
- agent 到飞书：agent 用 `rex-lark reply` 把回答作为引用回复发回去，用 `rex-lark notify` 发顶层通知。两个命令都支持 `--file`，一次最多发 4 个文件，图片不超过 10 MiB，文件不超过 30 MiB。agent 回复后，那条消息上的 OK 反应会被撤掉。

## 怎么工作

- 会话指一个飞书群或一个私聊，终端指 Rex 的一个 tab。一个会话绑定一个终端。
- 绑定分两步。先在目标终端里运行 `rex-lark bind`，拿到一个一次性的 bind id。再到飞书里对机器人发 `bind <id>`。bind id 10 分钟内有效。
- 一台机器默认一个机器人，身份名是 `rex`。要让某个会话用另一个机器人说话，就加一个身份。绑定关系存在这台机器上。

## 前置

- macOS 和 [Rex](https://superlogical.com/rex)。bridge 通过 Rex 的命令行读 7501 状态、打字、回车、截屏。
- `rex-lark` 是不依赖 C 库的 Go 二进制，不需要运行时。自己构建需要 Go 1.26 或更高版本。
- 一个飞书账号，能创建企业自建应用。
- agent 可以是 pi、Devin、Antigravity、Claude Code 等任何会报告 OSC 7501 状态的 TUI。

## 安装

```sh
# 从源码构建，产物不依赖任何 C 库
git clone https://github.com/GeorgeDong32/rex-lark-bridge && cd rex-lark-bridge
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$(go env GOPATH)/bin/rex-lark" ./cmd/rex-lark
```

npm 上的 `rex-lark-bridge` 1.1.0 及更早版本是旧的 Bun 实现，不再发布。

## 上手

```sh
# 1. 扫码创建本机的飞书机器人，权限和事件订阅由扫码流程配好
rex-lark init
export LARK_APP_ID=cli_xxx LARK_APP_SECRET=xxx     # init 会打印这两行

# 2. 可选：给 agent 装 skill。不装也行，注入的文字自带"默认用 rex-lark reply 回复"的提示，全部命令见 rex-lark --help
rex-lark skill install          # 把内嵌的 SKILL.md 写到 ~/.pi/agent/skills/rex-lark。其他 agent 用 --dir 指定它的 skills 目录

# 3. 前台跑一次
rex-lark start                  # Ctrl-C 停。--dry-run 只打印卡片，不连飞书

# 4. 在要让飞书看到的那个 agent 终端里运行，然后去飞书的群或私聊里发 bind <id>
rex-lark bind                   # 不用 @ 机器人

# 5. 满意后装成 launchd 常驻服务，登录即起，崩溃自动拉起
rex-lark launchd install        # 把当前 shell 里的 LARK_APP_ID / LARK_APP_SECRET 写进 ~/.config/rex-lark/env.sh，权限 600
rex-lark launchd status
```

离开机器前运行 `rex-lark monitor on`。这是本机全局开关。之后本地发起的轮次结束也会发 `✅ Done`。bridge 还会往每个绑定的终端注入一行"用户已离开"的系统提示，agent 据此把结果摘要用 `rex-lark reply` 发回群。回来后运行 `rex-lark monitor off`。

## 命令

| 命令                                                                           | 作用                                                                                                                                                          |
| ------------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `rex-lark init`                                                                | 扫码创建本机的飞书机器人                                                                                                                                      |
| `rex-lark bind [--block <id>] [--ttl <分钟>] [--profile <名字>] [--home]`      | 在目标终端里运行，打印一次性 bind id。`--profile` 默认是 `rex`。`--home` 把兑换的会话设为该终端的主渠道                                                       |
| `rex-lark bind --mode stream --label <名字> [--ttl <分钟>] [--profile <名字>]` | 给不在终端里的 agent 打印一次性 bind id。兑换后，这个会话由运行 `rex-lark listen` 的进程服务                                                                  |
| `rex-lark listen --chat <chat_id> [--chat <chat_id>…] [--profile <名字>]`      | stream 绑定的接收端。消息一行一条 JSON 写到 stdout，绑定解除时以退出码 0 结束。bridge 重启后自动重连                                                          |
| `rex-lark profile ls \| add <名字> --env-file <.env> \| rm <名字>`             | 第二个飞书身份。`add` 把 .env 里的 `FEISHU_APP_ID` / `FEISHU_APP_SECRET` 拷进 `~/.config/rex-lark/profiles.json`，权限 600。之后要 `rex-lark launchd restart` |
| `rex-lark start [--dry-run]`                                                   | 启动 bridge                                                                                                                                                   |
| `rex-lark status`                                                              | bridge 是否在运行、绑定列表、每个绑定终端的 agent 与状态、monitor 开关                                                                                        |
| `rex-lark monitor [on\|off]`                                                   | 本机全局开关。不带参数时显示当前状态                                                                                                                          |
| `rex-lark bindings ls \| rm <chat_id> \| add …`                                | 不经过飞书管理绑定。`ls` 带渠道名和主渠道标记                                                                                                                 |
| `rex-lark send --block <id> "<text>"`                                          | 走和飞书入站相同的注入路径，调试用                                                                                                                            |
| `rex-lark reply "<text>" [--to <渠道>] [--file <路径>[,…]]`                    | agent 的回答，引用回复最近一条飞书消息。stream 绑定的进程改用 `--chat <chat_id> [--profile <名字>]`                                                           |
| `rex-lark notify "<text>" [--to <渠道>] [--file …]`                            | agent 的通知，发成顶层卡片                                                                                                                                    |
| `rex-lark launchd install \| uninstall \| restart \| status`                   | 装成 launchd 常驻服务，或卸载、重启、查看                                                                                                                     |

聊天里的命令不用 @：`bind <id>`、`unbind`、`status`、`home`、`monitor on|off`、`help`。

## 进阶

### 第二个身份

身份是绑定的属性。`rex-lark bind --profile assistant` 铸的 bind id 只能发给这个身份的机器人，绑定的会话此后用它收发。`rex-lark reply` 和 `notify` 不需要加参数，bridge 按发起终端的绑定选身份。同一个群可以在 `rex` 和 `assistant` 下各绑一个终端，消息到达哪个机器人就进哪个终端。一个终端只能属于一个身份。`rex` 的凭据仍然走环境变量 `LARK_APP_ID` / `LARK_APP_SECRET`。其他身份这样加：

```bash
rex-lark profile add assistant --env-file ~/.config/assistant/.env   # 读 FEISHU_APP_ID / FEISHU_APP_SECRET，写 profiles.json，权限 600
rex-lark launchd restart                                              # 新身份在 bridge 重启后生效
rex-lark bind --profile assistant                                     # 在要让该身份代表的终端里运行，然后对那个机器人发 bind <id>
```

### 一个终端绑多个会话

同一终端在同一身份下可以绑多个会话。每个会话各发一次 `bind <id>`，或者用 `rex-lark bindings add …`。从终端看，每个绑定的会话是一个渠道。其中一个可以设为主渠道，办法有两个：用 `rex-lark bind --home` 铸码并在主渠道兑换，或者绑定后在那个会话里对机器人发 `home`。

- `rex-lark reply` 不带 `--to` 时，回答发到最近一条入站消息所在的渠道，时限 30 分钟。群里问就群里答。没有这样的消息时发到主渠道。`notify` 和 blocked、Done 卡片发到主渠道。只绑了一个会话时，以上都发到那个会话。
- 要发到别的渠道，用 `rex-lark reply "<text>" --to <chat_id>`。`--to home` 指主渠道。渠道名只用于显示，因为群名会重复、会改。寻址只认 `rex-lark status` 里列出的 chat_id。
- `rex-lark status` 列出每个终端的渠道和主渠道，格式是 `渠道名（chat_id）`。绑了多个渠道时，注入到终端的文字带渠道名前缀，例如 `【rex-lark 飞书投递·名字·某群】`。
- 绑了多个渠道又没设主渠道时，不带 `--to` 的 reply 和 notify 会被拒绝，并列出渠道。状态卡发到最新绑定的渠道，并记一条日志。
- 同一个群绑了多个身份时，例如 `rex` 和另一个身份各绑一个终端，消息 @ 了哪个机器人，就只进那个身份的终端。判断依据是 open_id，不是名字。@ 的是人，或者谁都没 @，两边的终端都收到。

### 不在终端里的 agent

守护进程、GUI agent 和脚本也能充当一个会话的 agent。这时的绑定不指向终端，消息由进程从 bridge 读取。这种绑定叫 stream 绑定。

1. 在任何目录运行 `rex-lark bind --mode stream --label <名字>`，照打印的那一行去飞书发 `bind <id>`。会话已有终端绑定时要先 `unbind`。同一个会话在同一身份下只能有一种绑定。
2. 在进程里运行 `rex-lark listen --chat <chat_id>`。`--chat` 可以重复，一个进程可以服务多个会话。stdout 一行一条 JSON。第一行是 `{"type":"hello",…,"buffered":N}`，然后是缓存的消息，再是实时消息 `{"type":"message","chatId":…,"messageId":…,"text":…,"resources":[{"path":…}],…}`。文本保留换行，附件已下载到 inbox 并给出路径。绑定解除时进程收到 `{"type":"end"}`，以退出码 0 结束。bridge 重启后自动重连。一个 stream 绑定同一时刻只能有一个监听者，后来的以退出码 3 结束。
3. 回复用 `rex-lark reply "<text>" --chat <chat_id>`。身份按绑定的 profile。没有 `--to`，因为 stream 绑定只有一个渠道。shell 里最简单的接收端：

   ```sh
   rex-lark listen --chat oc_xxx | while IFS= read -r line; do
     text=$(printf '%s' "$line" | jq -r 'select(.type=="message") | .text')
     [ -n "$text" ] && rex-lark reply "收到：$text" --chat oc_xxx
   done
   ```

4. 监听者不在线时，bridge 缓存最近 50 条消息，保留 30 分钟，上线后先补发。stream 绑定没有状态卡、blocked 和 Done，那些属于 Rex 终端。要汇报进展就自己用 `reply` 或 `notify`。同一个 workspace 里，终端 agent 和进程 agent 各绑各的会话，互不干扰。绑定按会话，不按目录。

### 把 stream 消息转给 Orca 终端

安装 Orca CLI 后，可单独构建适配器。先按上面的步骤绑定群，再用适配器代替手动运行的 `listen`。把示例中的群 ID 和 Orca 会话 ID 换成实际值，后者可从 `orca agent list --json` 查看。

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/rex-lark-orca ./cmd/rex-lark-orca
bin/rex-lark-orca --chat oc_test --transport orchestration --terminal orca_session_id:example
```

如果要像 Rex 一样直接向自己管理的 Codex 终端输入问题，可将上面的参数改为 `--transport terminal --terminal orca_session_id:example --agent codex`。每次投递前核实本机会话和终端的 agent 身份，把回复提示、正文和附件路径整理成一行，使用 `orca terminal send` 提交。Orca 只确认接收输入时不会再次提交。直接输入可能与未提交的草稿混在一起，建议使用专用终端。此模式不需要发件终端，也不读取 Orca 邮箱。正文默认由 agent 执行 `rex-lark reply` 回群，额外指定 `--auto-reply` 时可用带标记的最终答复补回。

终端模式只显示简短提示。一个终端监听一个群时显示 `【rex-lark 飞书投递】（默认用 rex-lark reply 回复）进展如何`。同一终端监听多个群时显示 `【rex-lark 飞书投递·群名】（默认用 rex-lark reply 回复）进展如何`，群名由 `--chat-label` 提供。请同步更新 bridge、命令行和适配器，确保终端能找到 `rex-lark`。

`rex-lark reply "答复"` 通过当前终端的 `ORCA_TERMINAL_HANDLE` 查找在线监听，引用最近的待回复消息。多群时可用 `--to 群名` 或 `--to 群ID`，没有明确来源时拒绝猜测。监听断开后登记自动失效。开启 `--auto-reply` 后，可用 `rex-lark reply --receipt` 单独获取回执码，不会向飞书发送内容。

Orca 内部邮件需要发件终端。可以用 `--from` 指定专用终端的 handle。省略时，适配器优先使用在线可写且没有运行 agent 的全局浮动终端。找不到时，它会在目标工作区创建并复用名为 `rex-lark sender` 的普通终端。请把这个名称留给适配器。关掉该标签页后，下一条消息到达时会按需重建。`--dry-run` 不会创建终端或投递邮件，但仍会消费 stream 消息。

使用 `--terminal orca_session_id:example` 时，可另加 `--auto-reply`。需同时更新并重启 bridge。适配器通过 `orca agent read` 查看目标会话最近 50 条记录，只把带本次随机回执码和结束标记的答复发回原群。普通终端输出、其他会话和未完成的回答不会发送。原消息已收到普通文字引用回复时，自动回复会跳过。

仅内部邮件模式可选的 `--codex-transcript <会话 JSONL 路径>` 会扩大自动发送范围。只在确认允许把该会话对应轮次的最终回答发给原群时开启。缺少标记时，它从投递前的文件末尾开始读取，核对单条 Orca 通知、收件终端、发件终端、邮件 ID、回执码和同轮结束事件。混入其他提问、匹配失败或最终回答包含 `【不回群】` 时不补发。切换 Codex 会话后需更新路径。

每群最多保留 50 条待回复记录，有效期 30 分钟。记录仅在内存中，重启后不会补发旧答案。连接异常、发送结果未知时不自动重发，避免重复发到群里。

## 配置

`~/.config/rex-lark/config.json` 是非敏感配置。密钥只放在环境变量 `LARK_APP_ID` / `LARK_APP_SECRET`。`launchd install` 会把它们写进 `env.sh`，权限 600。常用项：

| 键                                    | 默认                                           | 说明                                                                                                |
| ------------------------------------- | ---------------------------------------------- | --------------------------------------------------------------------------------------------------- |
| `notifyStates`                        | `["blocked", "done"]`                          | 哪些状态推卡片。可以加 `error`                                                                      |
| `inboundTemplate`                     | `{prefix}（默认用 rex-lark reply 回复）{text}` | 注入终端的单行模板。提示在前并写明"默认"，用户原文在最后                                            |
| `monitorBroadcast`                    | `true`                                         | `monitor on` 时向所有绑定终端注入离开提示                                                           |
| `doneSuppressAfterReplyMs`            | `60000`                                        | agent 刚 reply 或 notify 过，就跳过 Done                                                            |
| `blockedHoldMs`                       | `30000`                                        | blocked 持续这么久才发卡片。pi 把扩展的选择菜单也报成 blocked，随手开关的菜单等不到这么久，所以不发 |
| `remoteTurnWindowMs`                  | `60000`                                        | 注入后多久内进入 working 算飞书发起的轮次                                                           |
| `inboxMaxBytes`                       | `209715200`                                    | 附件目录总量上限，超了从最旧的删。文件保留 7 天，每天 03:00 清理                                    |
| `submitDelayMs` / `submitVerifyMs`    | `1200` / `2500`                                | 补发回车或老版 Rex 回退时的等待间隔。提交验证窗口                                                   |
| `notifyBlockClosed`                   | `true`                                         | 终端关闭时发 `👋 终端已退出，绑定已解除`                                                            |
| `debounceMs`                          | `800`                                          | 同一终端的新状态替换待发旧状态的窗口                                                                |
| `tailLines` / `maxLines` / `maxChars` | `30` / `40` / `1200`                           | blocked 卡片截屏尾部的行数与字数上限                                                                |
| `domain`                              | `feishu`                                       | 飞书品牌。Lark 品牌改成 `lark`                                                                      |

## 权限

`rex-lark init` 的扫码流程会配好默认权限和事件订阅。要在群里不 @ 也收到消息，还需要 `im:message.group_msg` 权限，即接收群聊中的所有消息。这是敏感权限。到开发者后台的「权限管理」开通，再创建版本并发布才生效。企业租户通常要管理员审批。没开通时，只有 @ 机器人的消息会进来。

## 常见问题

- 同一台机器只能跑一个 bridge。两个实例会分摊飞书事件并重复注入。`rex-lark start` 发现 socket 上已有 bridge 会拒绝启动，`launchd install` 也一样。
- 每个部署的机器人显示名要唯一，否则在飞书里拉群、搜索时分不清。
- 注入失败并提示"按了两次回车"时，先看终端里的 agent 是否受支持。bridge 优先用 `rex send --submit` 原子提交（老版 Rex 自动回退到打字、等 1.2 秒、回车），若草稿仍在输入框会再等 1.2 秒补一次回车。还失败，多半是 agent 不在 7501 根状态里。
- 飞书卡片的 Markdown 只认 HTML 实体转义，`_` 要写成 `&#95;`。bridge 内部已经处理，自己拼卡片时要注意。
- agent 回复后，消息上的 OK 反应会撤掉。OK 只表示"已送进终端"，留着就是"收到了还没答"。

## 开发

```sh
go vet ./... && go test -race -count=1 ./...   # 提交前的门禁，格式交给 gofmt
```

代码在 `cmd/rex-lark` 和 `internal/`，开发约定见 [AGENTS.md](AGENTS.md)。依赖只有飞书官方的 `oapi-sdk-go`、纯 Go 的 `modernc.org/sqlite` 和 `qrterminal`，所以 `CGO_ENABLED=0` 就能构建。`internal/lark` 的测试对着一个假飞书和 `test/fixtures/` 里的一份 golden 运行。golden 记录的是 1.x Bun 实现的出站内容，所以发到飞书的格式不会悄悄变化。

## 安全

项目经历过两轮安全审计，都是源码审查。加固项列在 [DESIGN.md](DESIGN.md) 第 4 节的「可靠性与安全」：聊天里的 `status` 不显示 bind 码和其它群的拓扑，注入文字剥掉控制字符，附件有限额并定期清理，socket 请求体有上限，状态库和 socket 仅本用户可读写，进程 `umask 077`。

## License

[MIT](LICENSE)
