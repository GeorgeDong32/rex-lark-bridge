# AGENTS.md

本文件给在这个仓库里干活的 agent 看。用户文档是 `README.md`，设计原因和不变量在 `DESIGN.md`，第 4 节讲策略，第 5 节讲实现依赖的外部事实。本文件只写那两份里没有的东西。

## 布局

- `cmd/rex-lark/main.go` 是入口。它先设 `umask 077`，再调用 `internal/cli.Main`。
- `internal/cli` 是命令行：子命令、参数解析、打印。`launchd.go` 生成 env.sh、launchd.sh 和 plist。`listen.go` 是 stream 绑定接收端在命令行这一侧的实现。
- `internal/bridge` 是 bridge 本体：编排、绑定、渠道、卡片、Unix socket 的 server 和 client。`serve.go` 里的 `StartBridge` 和 `Serve` 负责装配和退出。
- `internal/rex` 是唯一执行 `rex` 命令行的包：事件流、注入配方、截屏。`os/exec` 另有三处用途，都不执行 `rex`：`internal/bridge` 用 `ps` 读内存、用 `exec.LookPath` 找 `rex`，`internal/cli` 调 `launchctl`，也用 `exec.LookPath` 找 `rex`。
- `internal/lark` 是飞书这一侧。`rest.go` 是 REST 的唯一出口；拿 app secret 向飞书换 token、建长连接的代码只在这个包，其余包只是读取、保存和转交它。其余文件负责长连接、事件转换、上传和附件下载。应用注册是另一条路：`internal/cli` 的 `init` 直接 import SDK 的 `scene/registration`，不经过这个包。
- `internal/db`、`internal/config`、`internal/profiles`、`internal/jstext` 分别是状态库、配置、第二身份和 JavaScript 的文本语义。
- `assets.go` 把 `skill/SKILL.md` 编进二进制。仓库里只有这一份 skill。
- `test/fixtures/` 是 golden 和跨版本夹具。`test/repo_test.go` 是公开仓库守卫。

## 构建与验证

发布构建用这条命令，产物在 `bin/`：

```sh
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/rex-lark ./cmd/rex-lark
```

提交前跑完门禁，全部通过再提交：

```sh
gofmt -l .
go vet ./...
go test -race -count=1 ./...
```

开发中的快速回路用 `sh scripts/check.sh --fast`（gofmt + vet + `-short` 全量）；完整门禁用 `sh scripts/check.sh`。

修 bug 或加行为时，先写一个会失败的测试，再改实现，最后把实现还原一次，确认测试确实失败。

## 测试

- 测试名用 Given、When、Then 三段，写清前提、动作和结果。
- 飞书用 `internal/lark/feishu_fake_test.go` 里的假飞书。它记录每个请求，事件由测试手工推送。`answer` 钩子替换标准应答，`handle` 钩子处理流式、卡住或断开的应答。
- 假飞书的 `pingMS` 不要设成 0，SDK 会空转。长时间运行的场景给 120000。
- bridge 层的测试共用 `internal/bridge/harness_test.go` 的 `newHarness`。时间和定时器用可拨动的 `now` 与 `handTimers`，只有跨进程的测试才等真实时间。
- 需要真实子进程时沿用 `internal/cli` 的 `TestHelperProcess` 模式。环境变量 `GO_WANT_HELPER_PROCESS=1` 只由测试自己设置。
- `test/repo_test.go` 有四个守卫。仓库里不出现真实 id、私人路径和名字。Go 源码的注释不带喊话式的标记。DESIGN.md 和 skill 不重复代码和运行时的话。README 的配置表列出每个配置键的默认值，所以加配置键就要加一行。

## 不变量

这些都有测试守着。要改，先读对应的测试。

- 1.x 的 Bun 实现留下的东西原样可用：`state.db` 的 schema v4、`config.json` 的键、`profiles.json`、socket 的 `/v1/*` 路由和 JSON 形状、命令行参数和退出码。`listen` 的退出码是 0、2、3。
- `db.Store.Bind` 是产生绑定的唯一入口。`ParseSendRequest` 是检查 socket 请求形状的唯一地方。`reply` 和 `notify` 经 socket 交给运行中的 bridge，命令行不直接写库。
- 发到飞书的内容和 1.x 一致，由 `test/fixtures/lark-golden.json` 守着。改 golden 是有意的行为变更，提交信息里要写原因。
- 上传和下载不把文件读进内存。`internal/lark/stream_rss_test.go` 看的是 `TotalAlloc` 的增量。
- 飞书发来的文字不可信。注入前剥掉控制字符，卡片里的 bind 码要打码，socket 请求体不超过 `MaxBodyBytes`，状态库、socket 和附件仅本用户可读写。
- 常驻进程的堆只有几 MiB。不要在启动路径之外长期持有大对象，也不要给每个事件留无界的缓存。

## 依赖

只有三个：`oapi-sdk-go/v3`、`modernc.org/sqlite`、`mdp/qrterminal/v3`。新增依赖时，提交信息里要写标准库为什么不够。`go.mod` 的 `go 1.26.0` 是这三个依赖的最低要求，`go mod tidy` 会把它改回去。

## 测量开关

这些环境变量只给测试和测量用：

- `REX_LARK_HOME` 换掉配置目录。
- `REX_LARK_API_BASE` 让真二进制连本机的假飞书。只接受 `http://127.0.0.1` 或 `http://localhost`，可带端口。
- `REX_LARK_RSS=1` 打印流式 I/O 的分配量。`REX_LARK_TIMING=1` 打印耗时。
- `REX_LARK_FAKE_ADDR=<文件>` 让测试二进制变成常驻的假飞书，把地址写进该文件，删掉文件即结束。它配合 `REX_LARK_API_BASE` 测真二进制。

## 写代码的规矩

- 注释只写代码说不出来的「为什么」：改不了的外部依赖 / 平台 / 协议的非显然规则、公开接口的契约、类型表达不了的约束，此外一律不写；拿不准就删。让代码自明靠重命名、抽取、改类型，不靠注释。
- 代码注释、测试名和提交信息用英文。用户看到的输出和文档用中文。提交信息的标题是 `范围: 概要`，正文写为什么这样改。
- 这是公开仓库：源码、测试、文档、提交信息里都不出现真实 app id / chat id / 群名 / 工作区名 / 人名 / 私人路径，测试夹具用泛化名（`alt`、`oc_test`）。`test/repo_test.go` 只拦得住已知的那几种，其余靠这条。
- 这个仓库的检出是 jj colocated 仓库。用 jj 提交，git 只读。
