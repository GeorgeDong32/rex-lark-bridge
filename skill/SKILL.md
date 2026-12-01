---
name: rex-lark
description: 飞书 ↔ Rex 终端桥接（rex-lark）。当用户要把当前终端绑到飞书群、要求把回答或进展发到飞书，或收到以【rex-lark 飞书投递】开头的消息时使用。
---

# rex-lark：这个终端可能被绑到一个飞书群

绑定后（一机一个 bot，一个群对应一个终端）：

- 用户在群里发 `<文字>`（不需要 @）→ 以 `【rex-lark 飞书投递】（默认用 rex-lark reply 回复）<文字>` 这样一条消息进入本终端——"默认"表示对方在文字里另有要求（如"在终端回复"）时以对方为准。
- 本终端 agent 进入 `blocked` 时自动推卡片到群里；一轮正常结束会发一行 `✅ Done`（不用自己再 notify 说"做完了"）——从飞书发起的轮次必发，用户在终端里敲出来的轮次只有本机开了 `rex-lark monitor on`（全局）才发；`error` 默认不推（`notifyStates` 可开）。

## 看到【rex-lark 系统提示】用户已离开
用户不在机器前。**这条不用回复**。之后每轮结束时用 `rex-lark reply` 把结果摘要发到本群（简短、自包含）；需要用户决定的事也发飞书，不要干等。用户直接在终端跟你说话就说明已回来，之后不用再自动发摘要——但他仍可能用飞书沟通，照常 `rex-lark reply`。

## 看到【rex-lark 飞书投递】开头的消息

对方在手机上，**看不到这个终端的输出**。回答必须发回飞书：

```bash
rex-lark reply "<回答，Lark markdown>"
```

- 卡片会引用回复对方最近那条消息；`rex-lark notify` 则是群里的顶层消息。
- 前缀里带渠道名（如 `【rex-lark 飞书投递·名字·某群】`）说明本终端绑了多个渠道：不带 `--to` 的 reply / notify 发到**主渠道**；不带 `--to` 的 reply 回到对方最近那条消息所在的渠道，notify 发主渠道；要发到别的渠道用 `rex-lark reply "<text>" --to <chat_id>`（`rex-lark status` 列出「渠道名（chat_id）」和主渠道；`--to home` 即主渠道）。
- `rex-lark reply "<text>" --file <绝对路径>[,路径…]`：文字卡片后紧跟图片/文件消息（图片 ≤10 MiB、文件 ≤30 MiB、一次 ≤4 个）；`notify --file` 同理。不要自己拿应用凭证调 OpenAPI。
- 对方发的图片/文件会下载到本机，消息里带「附件：/path…」——用 read 工具打开就能看图。
- 回答自包含、简短；长输出只给结论，需要时分几条 reply。
- 需要对方确认的事在 reply 里直接问，对方会在群里 @ 回来。
- 不要把密钥、完整日志原样贴进飞书。

## 用户要求"绑到飞书 / 把进展发到飞书"

- 用户说要离开、要做完提醒：运行 `rex-lark monitor on`（本机全局；回来 `monitor off`）。
- 绑定：运行 `rex-lark bind`，把打印的那行原样告诉用户，例如「在飞书里对 Rex on Air 发：bind K7Q2XF」（不用 @；10 分钟内有效，一次性）。用户指定了别的身份时加 `--profile <名字>`，bind id 必须发给那个身份的机器人；要把这个会话设为该终端的主渠道加 `--home`（或绑定后在那个会话里对机器人发 `home`）。
- 主动汇报：`rex-lark notify "<文字>"`。只在用户要求时用，不要自行推送。

## 排错

- 不在 Rex 终端里运行的进程（守护进程、GUI agent）当一个会话的 agent：`rex-lark bind --mode stream --label <名字>` 铸码，兑换后由它跑 `rex-lark listen --chat <chat_id>` 收消息（stdout 一行一个 JSON），用 `rex-lark reply "<text>" --chat <chat_id>` 回复。
- `rex-lark status` 看绑定、待确认的 bind id、桥接是否就位。
- `reply` / `notify` 报"bridge 未运行" → 需要 `rex-lark start` 在跑；报"没有绑定" → 先走绑定流程。照实告诉用户，不要假装已发送。
