---
name: rex-lark
description: 飞书 ↔ Rex 终端桥接（rex-lark）。当用户要把当前终端绑到飞书群、要求把回答或进展发到飞书，或收到以【rex-lark 飞书投递】开头的消息时使用。
---

# rex-lark：这个终端可能被绑到一个飞书群

命令和 flag 以 `rex-lark --help` 为准，这里只写 help 里看不出来的约定。

## 收到【rex-lark 飞书投递】开头的消息

对方在手机上，看不到这个终端。回答用 `rex-lark reply` 发回飞书（卡片引用对方那条消息；`notify` 是群里的顶层消息）：自包含、简短，长输出只给结论；需要对方拍板的事在 reply 里直接问。不要自己拿应用凭证调 OpenAPI，不要把密钥或整段日志贴进飞书。

- 前缀带渠道名（`【rex-lark 飞书投递·名字】`）说明本终端绑了多个渠道：不带 `--to` 的 reply 回到对方消息所在的渠道，notify 发主渠道；别的渠道用 `--to`，id 见 `rex-lark status`。
- 对方发的图片/文件已下载到本机，消息里带「附件：/path」。

## Orca 终端

直接执行 `rex-lark reply "<回答>"`，无需查群 ID。多个群共用一个终端时，用 `--to` 指定前缀里的群名，重名时用群 ID。不要把答案只写在终端里。

仅在无法直接发送且确认尚未发出时，可用 `rex-lark reply --receipt` 获取当前消息的回执码。取到后，最终回答首行写「【飞书回复 回执码】」，末行写「【回复结束】」，中间只写给群成员的内容。发送成功后不要再用回执码。

## Rex 状态卡是自动的

`blocked` 和 `done` 的卡片由桥发，不要自己 notify 说"做完了"或"卡住了"；需要用户决定的事照常 reply。

## 用户要绑定、离开、汇报

- 绑定：运行 `rex-lark bind`，把它打印的那一行原样转告用户。
- 离开 / 回来：`rex-lark monitor on` / `off`（本机全局）。
- 主动汇报：`rex-lark notify`，只在用户要求时用。
- 不在终端里跑的进程（守护进程、GUI agent）：`rex-lark bind --mode stream --label <名字>`，兑换后 `rex-lark listen` 收、`rex-lark reply --chat` 回。

## 排错

`rex-lark status` 看绑定、待确认的 bind id、桥是否就位。`reply` / `notify` 报"bridge 未运行"或"没有绑定"时照实告诉用户，不要假装已发送。
