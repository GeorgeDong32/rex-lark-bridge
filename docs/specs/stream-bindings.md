# Spec：stream 绑定——不在终端里运行的 agent 也能接飞书消息

状态：草案，待 review。实现后并入 DESIGN.md，本文件删除。

## 1. 目标与非目标

**目标**：让一个不在 Rex 终端 tab 里运行的进程（守护进程、GUI agent、脚本）也能作为某个飞书会话的 agent 收发消息：入站不再靠 `rex send` 敲进终端，而是由进程从桥里读；出站沿用 `rex-lark reply` / `notify`。

**非目标**：
- 不为 stream 绑定提供状态卡 / blocked / Done——那些是 Rex 事件，流里没有。
- 不做消息持久化；离线缓存是有界、短期的内存队列（见 §5）。
- 不改终端绑定（`inject`）的任何行为。

## 2. 模型

绑定仍然是 `(profile, chat_id)` 唯一；只是多一个**投递方式**：

| | `inject`（现有） | `stream`（新增） |
| --- | --- | --- |
| 地址 | Rex tab（`block_id`, `session_id`） | 桥内一个队列，按 chat_id 寻址 |
| 入站 | `rex send` + Enter 敲进 tab | 推给当前监听者；没有监听者则缓存 |
| agent 自报地址 | `$REX_BLOCK`（隐式，它所在的 tab） | `--chat <chat_id>`（显式） |
| 出站 | `rex-lark reply`（按 block 找绑定） | `rex-lark reply --chat <chat_id>` |
| 状态卡 / blocked / Done / monitor 广播 | 有 | 无（只对终端有意义） |

CWD / workspace 从来不是绑定的键（今天只用于显示 label）。同一个 workspace 里的两个 agent：服务不同会话 → 两条绑定，各用各的 chat_id；服务同一会话同一身份 → 第二次 `bind` 替换第一次（与今天同群绑两个 tab 的规则一致）；同一会话不同身份 → 本来就是设计内的"两声部"。

一个 stream 绑定**同一时刻只允许一个监听者**；第二个 `listen` 被拒（409），否则两个进程都会回答。

## 3. 数据

schema v3（`PRAGMA user_version = 3`，单事务重建两张表，存量行 `mode = 'inject'`）：

```sql
CREATE TABLE bindings (
  profile    TEXT NOT NULL DEFAULT 'rex',
  chat_id    TEXT NOT NULL,
  mode       TEXT NOT NULL DEFAULT 'inject' CHECK (mode IN ('inject', 'stream')),
  block_id   TEXT,                -- inject 必填；stream 为 NULL
  session_id TEXT,                -- 同上
  path       TEXT NOT NULL DEFAULT '',
  label      TEXT,
  bound_at   INTEGER NOT NULL,
  PRIMARY KEY (profile, chat_id)
);
CREATE INDEX idx_bindings_block ON bindings(block_id) WHERE block_id IS NOT NULL;
CREATE TABLE pending_binds (… 原有列 …, mode TEXT NOT NULL DEFAULT 'inject');
```

`Binding` 类型：`mode: "inject" | "stream"`，`block_id: string | null`，`session_id: string | null`。`Bindings.byBlock` 只会命中 inject 行（stream 行 block_id 为 NULL）。v2 → v3 的迁移照 v1 → v2 的做法：事务内重建、每行写默认值、备份先行、用生产备份副本演练。

## 4. CLI

```
rex-lark bind [--mode inject|stream] [--label <名字>] [--profile <名字>] [--home] [--ttl <分钟>]
    # inject（缺省）：同今天，需要 REX_BLOCK / --block
    # stream：不需要终端；label 必填（status 里显示）；打印同样的"在飞书里对 <bot> 发 bind <id>"
rex-lark listen --chat <chat_id> [--profile <名字>]      # 缺省 rex
    # 把该 stream 绑定的入站消息按行写到 stdout，阻塞直到绑定解除或桥停止；非 stream 绑定 → 退出码 2 并说明
rex-lark reply|notify "<text>" (--block <id> | --chat <chat_id> [--profile <名字>]) [--to …] [--file …]
    # 二选一；--chat 走 (profile, chat_id) 找绑定，身份仍是绑定的 profile
rex-lark bindings ls     # 多两列：mode、label；stream 行显示 label → chat_id
rex-lark bindings add --chat <chat_id> --mode stream --label <名字> [--profile …]
```

`listen` 的输出：每行一个 JSON，顺序即到达顺序：

```json
{"type":"hello","chatId":"oc_…","profile":"rex","buffered":3}
{"type":"message","chatId":"oc_…","messageId":"om_…","replyTo":"om_…","text":"…","authorName":"…","resources":[{"type":"image","fileKey":"…"}],"at":1730000000000}
{"type":"end","reason":"unbind"}
```

`resources` 里的文件已下载到本机 inbox（与终端注入相同的 fetcher），`message.resources[].path` 给出本地路径。命令（`bind/unbind/status/monitor/home`）由桥处理，不进流。

## 5. 桥的行为

- **入站**：`onInbound(profile, msg)` 查到绑定后按 `mode` 分派。`stream`：下载附件（同 inject）→ 入该绑定的内存队列 → 有监听者就立刻推送并贴 OK 反应；没有监听者只缓存、不贴反应。队列上限 **50 条 / 30 分钟**，超出丢最旧并记一行日志（含条数）。
- **监听者接入**：`GET /v1/inbound?chat=<id>&profile=<p>`，响应 `application/x-ndjson` 长连接。接入时先发 `hello`（带 `buffered` 条数），再把缓存按序发完，然后实时推送。已有监听者 → `409 {"error":"listener already connected"}`；绑定不存在 → 404；绑定不是 stream → 400。监听者断开（进程退出、连接关闭）→ 标记为无监听者，后续消息进缓存。
- **出站**：`sendFromAgent` 增加按 `(profile, chat_id)` 寻址的入口；stream 绑定没有 block，`--to` 多渠道规则同样适用（`home` / chat_id / 最近入站渠道）。
- **解绑**：聊天里的 `unbind`、`bindings rm`、桥停止 → 向监听者发 `end` 后关闭流。
- **status / monitor / 终端现状**：stream 行不进 `liveBindings`（没有终端）；`monitor on` 广播只注入 inject 绑定；`status` 显示 `  <profile> · <label>（chat_id）→ stream`。
- **安全**：socket 文件 600 不变；`--chat` 寻址对本研究同一用户的所有进程开放，与今天 `reply --block <任意 block>` 的信任模型一致；请求体上限、注入文字剥控制字符等不变量不动。流是只读的，不接受写入。

## 6. 协议（`protocol.ts`）

`ROUTES.inbound = "/v1/inbound"`；`SendRequest` 增加 `chatId?: string`、`profile?: string`（与 `blockId` 二选一）；`SendResponse` 不变。`local-server.ts` 的 `fetch` 加一个分支：校验 query → `opts.inbound(profile, chatId)` 返回 `ReadableStream<Uint8Array>` 或错误码；用 `Bun.serve` 的 streaming `Response` 返回，`req.signal` 的 abort 用于感知客户端断开。

## 7. 实现拆分

1. `db.ts`：v3 迁移 + `Binding.mode`、`Bindings.byChat` 返回含 mode；`listByBlock` 过滤 inject。
2. `src/bridge/stream.ts`（新）：`createStreamRegistry()`——每个 stream 绑定一个 `{ listener: Controller | null, buffer: InboundMessage[] }`，提供 `push`、`connect`（返回流 + hello + 补发）、`end(reason)`、`dropStale`；有界 + TTL 在这里。
3. `bridge.ts`：`onInbound` 按 mode 分派；`sendFromAgent` 接受 `{ blockId } | { profile, chatId }`；`releaseBinding` 对 stream 调 `streams.end`；`broadcastMonitor` / `liveBindings` 跳过 stream。
4. `bind.ts`：`requestBind` 的 stream 变体不需要 `terminal.workspace`，label 由 `--label` 给。
5. `local-server.ts` / `protocol.ts` / `bridge-client.ts`：inbound 流 + `listen` 客户端（逐行读、写 stdout）。
6. `cli.ts`：`bind --mode/--label`、`listen`、`reply/notify --chat`、`bindings ls/add` 的 mode 列、USAGE。
7. 文档：DESIGN.md（§3 概念、§6 schema、文件表 `stream.ts`）、README（"不在终端里的 agent"一节）、skill/SKILL.md（一段：stream 绑定的 agent 怎么 listen/reply）。

## 8. 测试与验收

- `db.test.ts`：v2 → v3 迁移（含带 home / 多渠道的行）、幂等、拒绝 v4。
- `stream.test.ts`：缓存上限与过期、hello + 补发顺序、单监听者、`end`。
- `bridge.test.ts`：stream 绑定的入站不敲终端、推送与 OK 反应只在有监听者时发生；`reply --chat` 走对的 profile；`unbind` 关闭流；inject 行为不变（现有全部测试）。
- `local-server.test.ts`：`/v1/inbound` 的 200/400/404/409 与 ndjson 帧；客户端断开后可重连。
- CLI 端到端（dry-run）：`bind --mode stream` → `bindings add` → `listen | while read` 回一句 → `reply --chat`；同一 workspace 下一个终端绑定 + 一个 stream 绑定并存，`status` 分列。
- 上线：备份 → dry-run → 重启 → 验收：① 存量 rex 终端绑定收发不变；② stream 绑定：群里发 → `listen` 收到，`reply --chat` 回到群里、身份正确；③ 监听者离线时的消息重连后补发；④ `status` 显示 mode；⑤ 终端绑定与 stream 绑定同 workspace 并存不串。

## 9. 给 reviewer 的问题

1. 缓存 50 条 / 30 分钟是否合适？是否应把丢弃计数暴露在 `status` 里？
2. `listen` 是否也接受 `--label`（唯一时）？我倾向只认 chat_id，和 `--to` 一致。
3. 多渠道（一个 stream 绑定对应多个会话？）——本 spec 里 stream 绑定仍是"一个会话一条"，`home`/`--to` 规则是否也该覆盖 stream？（一个进程服务多个会话 = 多个 stream 绑定 + 多个 listen，还是允许一个 listen 订多个 chat？）
4. 监听者的存活检测：只靠连接断开，还是要心跳？
5. 命名：`stream` / `inject` / `listen` / `--chat`。
