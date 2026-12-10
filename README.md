# rex-lark-bridge

把 [Rex](https://superlogical.com/rex) 终端里的 agent 和飞书（Lark）连起来的双向桥，一个 Go 二进制、一个进程：

- **终端 → 飞书**：agent 卡住（blocked，带截屏尾部）时推卡片到绑定的群或私聊；一轮正常结束发一行 `✅ Done`（从飞书发起的轮次必发，本地敲出来的轮次离开前 `rex-lark monitor on` 才发）。
- **飞书 → 终端**：群里/私聊里不用 @，每句话都注入到绑定的终端；图片和文件下载到本地并把路径一起带过去。
- **agent → 飞书**：agent 用 `rex-lark reply` 把回答作为引用回复发回去（顺手撤掉那条消息的 OK 反应），`rex-lark notify` 发顶层通知，`--file` 发图片/文件。

**一会话 ↔ 一终端**：在目标终端里 `rex-lark bind` 拿一次性 bind id，去飞书里发 `bind <id>`，10 分钟内有效。默认一机一 bot（`rex`）；需要第二个身份（比如让某个会话以另一个 bot 说话）时加 profile，绑定关系按机器存。

## 前置

- macOS + [Rex](https://superlogical.com/rex)（终端复用器，bridge 通过它的 CLI 读 7501 状态、打字、回车、截屏）
- 无需运行时：`rex-lark` 是不依赖 C 库的 Go 二进制（自己构建需要 Go ≥ 1.26）
- 飞书账号（能自建企业自建应用）；agent 可以是 pi、Devin、Antigravity、Claude Code 等任何会发 OSC 7501 状态的 TUI

## 安装

```sh
# 从源码，构建一个不依赖任何 C 库的二进制：
git clone https://github.com/GeorgeDong32/rex-lark-bridge && cd rex-lark-bridge
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$(go env GOPATH)/bin/rex-lark" ./cmd/rex-lark
```

npm 包 `rex-lark-bridge`（1.1.0 及更早）是旧的 Bun 实现，不再发布。

## 5 步上手

```sh
# 1. 扫码创建本机 bot（权限和事件订阅由扫码流程自动配置），拿到凭据
rex-lark init
export LARK_APP_ID=cli_xxx LARK_APP_SECRET=xxx     # init 会打印这两行

# 2.（可选）给 agent 装 skill。不装也行：注入模板自带「默认用 rex-lark reply 回复」提示，rex-lark --help 里有全部命令
rex-lark skill install          # 把内嵌的 SKILL.md 写到 ~/.pi/agent/skills/rex-lark；其他 agent 用 --dir 指定它的 skills 目录

# 3. 前台跑一次看看
rex-lark start                  # Ctrl-C 停；--dry-run 只打印卡片不连飞书

# 4. 在要让飞书看到的那个 agent 终端里运行，然后去飞书（群或私聊都行）发 bind <id>
rex-lark bind                   # 不用 @ 机器人

# 5. 满意后装成 launchd 常驻（登录即起、崩溃自动拉起）
rex-lark launchd install        # 把当前 shell 里的 LARK_APP_ID/SECRET 写进 ~/.config/rex-lark/env.sh（600）
rex-lark launchd status
```

离开机器前 `rex-lark monitor on`（本机全局）：本地发起的轮次结束也会发 `✅ Done`，并给每个绑定的终端注入一行"用户已离开"的系统提示，让 agent 把结果摘要 `rex-lark reply` 回群；回来 `rex-lark monitor off`。

## 命令

| 命令                                                                      | 作用                                                                                                                                              |
| ------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| `rex-lark init`                                                           | 扫码创建本机飞书 bot                                                                                                                              |
| `rex-lark bind [--block <id>] [--ttl <分钟>] [--profile <名字>]`          | 在目标终端里运行，打印一次性 bind id；`--profile` 缺省 `rex`                                                                                      |
| `rex-lark bind --mode stream --label <名字> [--profile <名字>]`           | 不在终端里的 agent：打印一次性 bind id，兑换后本群由 `rex-lark listen` 的进程服务                                                                 |
| `rex-lark listen --chat <chat_id> [--chat <chat_id>…] [--profile <名字>]` | stream 绑定的接收端：消息一行一条 JSON 写到 stdout，桥重启自动重连                                                                                |
| `rex-lark profile ls \| add <名字> --env-file <.env> \| rm <名字>`        | 第二个飞书身份：把该 bot 的 `FEISHU_APP_ID` / `FEISHU_APP_SECRET` 拷进 `~/.config/rex-lark/profiles.json`（600），然后 `rex-lark launchd restart` |
| `rex-lark start [--dry-run]`                                              | 启动 bridge                                                                                                                                       |
| `rex-lark status`                                                         | bridge 存活、绑定、每个绑定终端的 agent 与状态、monitor                                                                                           |
| `rex-lark monitor [on\|off]`                                              | 本机全局开关                                                                                                                                      |
| `rex-lark bindings ls \| rm <chat_id> \| add …`                           | 不经飞书管理绑定（`ls` 带渠道名和主渠道标记）                                                                                                     |
| `rex-lark send --block <id> "<text>"`                                     | 走与飞书入站相同的注入路径，调试用                                                                                                                |
| `rex-lark reply "<text>" [--file <路径>[,…]]`                             | agent 回答：引用回复最近一条飞书消息；stream 绑定的进程用 `--chat <chat_id> [--profile <名字>]` 代替终端                                          |
| `rex-lark notify "<text>" [--file …]`                                     | agent 通知：顶层卡片                                                                                                                              |
| `rex-lark launchd install \| uninstall \| restart \| status`              | 常驻                                                                                                                                              |

飞书里的命令（不用 @）：`bind <id>`、`unbind`、`status`、`monitor on|off`、`help`。

### 第二个身份（profile）

身份是**绑定的属性**：`rex-lark bind --profile assistant` 铸的 bind id 只能发给该身份的机器人，绑定的会话此后以该身份收发；`rex-lark reply` / `notify` 不用加参数，bridge 按发起终端的绑定选身份。同一个群可以在 `rex` 和 `assistant` 下各绑一个终端，消息到达哪个 bot 就进哪个终端。一个终端只能属于一个身份。`rex` 的凭据仍走 `LARK_APP_ID` / `LARK_APP_SECRET`，其他身份：

```bash
rex-lark profile add assistant --env-file ~/.config/assistant/.env   # 读 FEISHU_APP_ID / FEISHU_APP_SECRET，写 profiles.json（600）
rex-lark launchd restart                                              # 新身份在 bridge 重启后生效
rex-lark bind --profile assistant                                     # 在要让该身份代表的终端里运行，然后对那个机器人发 bind <id>
```

### 一个终端服务多个渠道

同一终端在同一身份下可以绑多个会话（每个会话各发一次 `bind <id>`，或 `rex-lark bindings add …`）。其中一个可设为**主渠道**：`rex-lark bind --home` 铸码并在主渠道兑换，或绑定后在那个会话里对机器人发 `home`。

- `rex-lark reply` 不带 `--to` 时**回到最近一条入站消息所在的渠道**（30 分钟内；群里问就群里答），否则主渠道；`notify` 和 blocked / Done 卡片发到主渠道。只绑了一个会话时以上都是那个会话。
- 发到其他渠道：`rex-lark reply "<text>" --to <chat_id>`（`--to home` 即主渠道）。渠道名只用于显示——群名会重复、会改，所以寻址只认 `rex-lark status` 里列出的 chat_id。
- `rex-lark status` 列出每个终端的渠道（`渠道名（chat_id）`）和主渠道。绑了多个渠道时，注入到终端的消息前缀会带渠道名，例如 `【rex-lark 飞书投递·名字·某群】`。
- 绑了多个渠道又没设主渠道时，不带 `--to` 的 reply / notify 会被拒绝并列出渠道（不猜）；状态卡发到最新绑定的渠道并记日志。
- 同一个群绑了多个身份（比如 `rex` 和另一个 profile 各绑一个终端）时：消息 @ 了哪个机器人，就只进那个身份的终端（按 open_id 判断，不靠名字）；@ 的是人、或谁都没 @，两边终端都收到。

### 不在终端里的 agent（stream 绑定）

守护进程、GUI agent、脚本也能当一个会话的 agent：绑定不指向终端，消息由进程从桥里读。

1. 任何目录下 `rex-lark bind --mode stream --label <名字>`，照打印的那行在飞书里发 `bind <id>`。会话已有终端绑定时要先 `unbind`（同一个会话同一身份只能有一种绑定）。
2. 进程里 `rex-lark listen --chat <chat_id>`（`--chat` 可重复，一个进程服务多个会话）：stdout 一行一个 JSON——`{"type":"hello",…,"buffered":N}` 先到，然后是缓存的、再是实时的 `{"type":"message","chatId":…,"messageId":…,"text":…,"resources":[{"path":…}],…}`（文本保留换行，附件已下载到 inbox 并给出路径）；绑定解除时收到 `{"type":"end"}` 并退出 0。桥重启会自动重连。一个 stream 绑定同一时刻只能有一个监听者（后来的退出码 3）。
3. 回复用 `rex-lark reply "<text>" --chat <chat_id>`（身份按绑定的 profile；没有 `--to`，stream 绑定只有一个渠道）。shell 里最简单的接收端：

   ```sh
   rex-lark listen --chat oc_xxx | while IFS= read -r line; do
     text=$(printf '%s' "$line" | jq -r 'select(.type=="message") | .text')
     [ -n "$text" ] && rex-lark reply "收到：$text" --chat oc_xxx
   done
   ```

4. 监听者不在线时桥缓存最近 50 条 / 30 分钟，上线先补发。stream 绑定没有状态卡、blocked、Done（那是 Rex 终端的事），要汇报进展就自己 `reply` / `notify`。同一 workspace 里一个终端 agent 和一个进程 agent 各绑各的会话互不干扰——绑定按会话，不按目录。

## 配置

`~/.config/rex-lark/config.json`，非敏感；密钥只在环境变量 `LARK_APP_ID` / `LARK_APP_SECRET`（launchd 安装时写进 `env.sh`，权限 600）。常用项：

| 键                                    | 默认                                           | 说明                                                                                      |
| ------------------------------------- | ---------------------------------------------- | ----------------------------------------------------------------------------------------- |
| `notifyStates`                        | `["blocked", "done"]`                          | 哪些状态推卡片（`error` 可加）                                                            |
| `inboundTemplate`                     | `{prefix}（默认用 rex-lark reply 回复）{text}` | 注入终端的单行模板；提示在前、写明"默认"，用户原文在最后                                  |
| `monitorBroadcast`                    | `true`                                         | `monitor on` 时向所有绑定终端注入离开提示                                                 |
| `doneSuppressAfterReplyMs`            | `60000`                                        | agent 刚 reply/notify 过就跳过 Done                                                       |
| `blockedHoldMs`                       | `30000`                                        | blocked 持续这么久才发卡片；pi 把扩展的选择菜单也报成 blocked，随手开合的菜单等不到就不发 |
| `remoteTurnWindowMs`                  | `60000`                                        | 注入后多久内进入 working 算飞书发起的轮次                                                 |
| `inboxMaxBytes`                       | `209715200`                                    | 附件目录总量上限，超了从最旧的删（保留 7 天，每天 03:00 清）                              |
| `submitDelayMs` / `submitVerifyMs`    | `1200` / `2500`                                | 打字后到回车的间隔、回车后的提交验证窗口                                                  |
| `notifyBlockClosed`                   | `true`                                         | 终端关闭时发「👋 终端已退出，绑定已解除」                                                 |
| `debounceMs`                          | `800`                                          | 同一终端新状态替换待发旧状态的窗口                                                        |
| `tailLines` / `maxLines` / `maxChars` | `30` / `40` / `1200`                           | blocked 卡片截屏尾部的行数与字数上限                                                      |
| `domain`                              | `feishu`                                       | 飞书品牌；Lark 品牌改 `lark`                                                              |

## 开发

```sh
go vet ./... && go test -race -count=1 ./...   # 提交前的门禁；格式交给 gofmt
```

代码全在 `cmd/rex-lark` 和 `internal/`，依赖只有飞书官方的 `oapi-sdk-go`、纯 Go 的 `modernc.org/sqlite` 和 `qrterminal`，所以 `CGO_ENABLED=0` 就能构建。`internal/lark` 的测试对着一个假飞书和一份 golden（`test/fixtures/`，1.x Bun 实现的行为）跑，出站的内容与线上格式因此不会悄悄变化。

## 权限说明

`rex-lark init` 的扫码流程会配好默认权限和事件订阅。**群里不 @ 也能收到消息**需要 `im:message.group_msg`（接收群聊中所有消息），这是敏感权限：到开发者后台「权限管理」开通，然后**创建版本并发布**才生效——企业租户通常要管理员审批。没开通时只有 @ 机器人的消息会进来。

## 常见问题

- **同一台机器只能跑一个 bridge**：两个实例会分摊飞书事件、重复注入。`rex-lark start` 发现 socket 上已有 bridge 会拒绝启动；`launchd install` 同理。
- **每个部署的 bot 显示名要唯一**，否则飞书里拉群、搜索时分不清。
- **注入失败提示"按了两次回车"**：bridge 已经做了打字 → 等 1.2s → 回车 → 验证 → 补回车的配方（Devin、Antigravity 等 Ink TUI 会丢弃紧跟粘贴的回车）。如果还失败，多半是终端里的 agent 没在 7501 根状态里（不是受支持的 TUI）。
- **飞书卡片 Markdown 只认 HTML 实体**转义，`_` 要写 `&#95;`；bridge 内部已处理，自己拼卡片时注意。
- **agent 回复后消息上的 OK 反应会撤掉**：OK 只表示"已送进终端"，留着就是"收到了还没答"。

## 安全

经历过两轮安全审计（源码审查），加固项见 [DESIGN.md](DESIGN.md) 第 4 节的「可靠性与安全」：聊天里的 `status` 不显示 bind 码和其它群的拓扑、注入文字剥控制字符、附件限额与清理、socket 请求体上限、状态库和 socket 仅本用户可读写、`umask 077`。

## License

[MIT](LICENSE)
