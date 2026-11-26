---
name: rex-lark
description: 飞书 ↔ Rex 终端桥接（rex-lark）。当用户要把当前终端绑到飞书群、要求把回答或进展发到飞书，或收到以【rex-lark 飞书投递】开头的消息时使用。
---

# rex-lark：这个终端可能被绑到一个飞书群

绑定后（一机一个 bot，一个群对应一个终端）：

- 用户在群里发 `<文字>`（不需要 @）→ 以 `【rex-lark 飞书投递】 <文字>（对方在手机上看不到本终端输出；如无额外要求，请用 rex-lark reply 回复）` 这样一条消息进入本终端。
- 本终端 agent 进入 `blocked` 时自动推卡片到群里；`done` / `error` 默认不推（可在 `~/.config/rex-lark/config.json` 的 `notifyStates` 打开）。

## 看到【rex-lark 飞书投递】开头的消息

对方在手机上，**看不到这个终端的输出**。回答必须发回飞书：

```bash
rex-lark reply "<回答，Lark markdown>"
```

- 卡片会引用回复对方最近那条 @ 消息；`rex-lark notify` 则是群里的顶层消息。
- 对方发的图片/文件会下载到本机，消息里带「附件：/path…」——用 read 工具打开就能看图。
- 回答自包含、简短；长输出只给结论，需要时分几条 reply。
- 需要对方确认的事在 reply 里直接问，对方会在群里 @ 回来。
- 不要把密钥、完整日志原样贴进飞书。

## 用户要求"绑到飞书 / 把进展发到飞书"

- 绑定：运行 `rex-lark bind`，把打印的 bind id 原样告诉用户：「在飞书群里发：@机器人 bind <id>」（10 分钟内有效，一次性）。
- 主动汇报：`rex-lark notify "<文字>"`。只在用户要求时用，不要自行推送。

## 排错

- `rex-lark status` 看绑定、待确认的 bind id、桥接是否就位。
- `reply` / `notify` 报"bridge 未运行" → 需要 `rex-lark start` 在跑；报"没有绑定" → 先走绑定流程。照实告诉用户，不要假装已发送。
