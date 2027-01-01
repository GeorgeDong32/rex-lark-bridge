package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	assets "github.com/GeorgeDong32/rex-lark-bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/jstext"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
	"github.com/larksuite/oapi-sdk-go/v3/scene/registration"
	"github.com/mdp/qrterminal/v3"
)

type output struct {
	stdout, stderr io.Writer
}

// Main routes one command and returns the process's exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	out := &output{stdout: stdout, stderr: stderr}
	var cmd string
	var rest []string
	if len(args) > 0 {
		cmd, rest = args[0], args[1:]
	}
	switch cmd {
	case "init":
		return cmdInit(context.Background(), out)
	case "bind":
		return cmdBind(context.Background(), rest, out)
	case "start":
		return bridge.StartBridge(slices.Contains(rest, "--dry-run"), func(msg string) { logLine(stderr, msg) })
	case "status":
		return cmdStatus(context.Background(), out)
	case "skill":
		if len(rest) > 0 && rest[0] == "install" {
			return cmdSkillInstall(rest, out)
		}
		fmt.Fprintln(stdout, usage())
		return 1
	case "bindings":
		return cmdBindings(context.Background(), rest, out)
	case "profile", "profiles":
		return cmdProfile(rest, out)
	case "send":
		return cmdSend(context.Background(), rest, out)
	case "reply":
		return cmdAgentSend(context.Background(), "reply", rest, out)
	case "notify":
		return cmdAgentSend(context.Background(), "notify", rest, out)
	case "listen":
		return cmdListen(rest, out)
	case "launchd":
		return cmdLaunchd(context.Background(), first(rest), out)
	case "monitor":
		return cmdMonitor(context.Background(), first(rest), out)
	}
	fmt.Fprintln(stdout, usage())
	if cmd == "help" || cmd == "--help" || cmd == "" {
		return 0
	}
	return 1
}

// logLine is a line of the bridge's own log: a time, so that launchd.log reads as a story.
func logLine(w io.Writer, msg string) {
	fmt.Fprintf(w, "[%s] %s\n", time.Now().Format("15:04:05"), msg)
}

func usage() string {
	return `rex-lark — Rex 终端 agent 状态 ↔ 飞书 桥接器

  rex-lark init                       扫码创建本机飞书 bot，打印 LARK_APP_ID / LARK_APP_SECRET 的 export 行
  rex-lark skill install [--dir <skills 目录>]
                                      把 agent skill 装到 ~/.pi/agent/skills/rex-lark（其他 agent 用 --dir 指定它的 skills 目录）
  rex-lark bind [--block <id>] [--ttl <分钟>] [--profile <名字>] [--home]
                                      在目标终端里运行：打印一次性 bind id，然后去飞书（群或私聊，不用 @）对 profile 的机器人发 bind <id>
                                      --profile 缺省 rex；其他身份先 rex-lark profile add；--home 把兑换的会话设为该终端的主渠道
  rex-lark bind --mode stream --label <名字> [--ttl <分钟>] [--profile <名字>]
                                      不在终端里运行的 agent：兑换后本群的消息不进任何终端，由 rex-lark listen 的进程接收
  rex-lark listen --chat <chat_id> [--chat <chat_id>…] [--profile <名字>]
                                      stream 绑定的接收端：把消息一行一条 JSON 写到 stdout，直到绑定解除（退出码 0）；桥重启会自动重连
  rex-lark start [--dry-run]          启动 bridge（--dry-run 只打印卡片，不连飞书）
  rex-lark monitor [on|off]           本机全局：本地发起的轮次结束是否也发 ✅ Done（离开前 on、回来 off；不带参数显示状态）
  rex-lark status                     bridge 存活、按 profile 分档的绑定、每个终端的 agent 与状态、monitor
  rex-lark bindings ls | rm <chat_id> | add --block <id> --chat <chat_id> [--session <id>] [--profile <名字>] [--home]
                                      不经飞书直接管理绑定（dry-run 时 --chat 可填 dry-run）；stream 绑定：add --chat <chat_id> --mode stream --label <名字>
  rex-lark profile ls | add <名字> --env-file <.env 路径> [--id-key <变量名> --secret-key <变量名>] | rm <名字>
                                      第二个飞书身份：把它的 FEISHU_APP_ID / FEISHU_APP_SECRET 拷进 ~/.config/rex-lark/profiles.json（600）
  rex-lark send --block <id> [--session <id>] "<text>"
                                      与飞书入站相同的注入路径（含 agent 存活校验），本地调试用
  rex-lark reply "<text>" [--to <渠道>] [--file <路径>[,…]] | notify "<text>" [--to <渠道>] [--file …]
                                      agent 用：把回答/通知发回本终端绑定的飞书会话（经正在跑的 bridge）；本终端绑了多个渠道时
                                      不带 --to 发主渠道，--to 填 chat_id（rex-lark status 列出「渠道名（chat_id）」）或 home；
                                      --file 后面紧跟图片/文件消息（图片 ≤10 MiB，文件 ≤30 MiB，一次 ≤4 个）
                                      stream 绑定的进程：把 --block 换成 --chat <chat_id> [--profile <名字>]（身份按绑定，没有 --to）
  rex-lark reply --receipt           Orca 终端模式下查看最近待回复消息的回执码，不发消息。reply 默认按当前终端的来源群回复，多群可用 --to 指定群名或 ID
  rex-lark launchd install | uninstall | restart | status
                                      装成 launchd 用户代理：登录即起、崩溃自动拉起，日志在 ~/.config/rex-lark/launchd.log
                                      install 把当前 shell 里的 LARK_APP_ID / LARK_APP_SECRET 写进 ~/.config/rex-lark/env.sh（600）

配置：` + config.Path() + `（非敏感）  密钥：rex 走环境变量 LARK_APP_ID / LARK_APP_SECRET，其他 profile 在 ` + profiles.Path() + `  状态库：` + config.DBPath() + `  socket：` + config.SockPath() + `
`
}

func first(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[0]
}

// flag is the value after `name` in `args`: empty when it is not there.
func flag(args []string, name string) string {
	if i := slices.Index(args, name); i != -1 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

func openStore(out *output) (*db.Store, bool) {
	store, err := db.Open(config.DBPath())
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return nil, false
	}
	return store, true
}

func loadConfig(out *output) (config.Config, bool) {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return config.Config{}, false
	}
	return cfg, true
}

func cmdInit(ctx context.Context, out *output) int {
	fmt.Fprintln(out.stdout, "用飞书手机端扫码，为本机创建 bot（权限与事件订阅由扫码流程自动配置）：")
	result, err := registration.RegisterApp(ctx, &registration.Options{
		OnQRCode: func(info *registration.QRCodeInfo) {
			fmt.Fprintf(out.stdout, "\n扫码链接（%d 分钟内有效，可在手机飞书里打开）：\n%s\n\n", int(math.Round(float64(info.ExpireIn)/60)), info.URL)
			qrterminal.GenerateHalfBlock(info.URL, qrterminal.L, out.stdout)
		},
		OnStatusChange: func(info *registration.StatusChangeInfo) { fmt.Fprintln(out.stdout, "状态:", info.Status) },
	})
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	fmt.Fprintf(out.stdout, "\n完成。把下面两行加入 ~/.zshrc（密钥只放环境变量，不落盘）：\n\nexport LARK_APP_ID=%s\nexport LARK_APP_SECRET=%s\n\n", result.ClientID, result.ClientSecret)
	fmt.Fprintln(out.stdout, "然后：飞书客户端建群并拉入 bot → rex-lark start → 在目标终端里 rex-lark bind → 群里 @机器人 bind <id>")
	if _, err := os.Stat(config.Path()); errors.Is(err, os.ErrNotExist) {
		if _, err := config.Save(func(*config.Config) {}); err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
	}
	fmt.Fprintf(out.stdout, "配置文件：%s\n", config.Path())
	return 0
}

// resolveSession finds the session that owns a block when only the block id is known (`REX_BLOCK` alone).
func resolveSession(ctx context.Context, cli *rex.Cli, blockID string) (string, error) {
	list, err := cli.ListSessions(ctx)
	if err != nil {
		return "", err
	}
	owners, err := rex.MapLimit(list.Sessions, rex.REXConcurrency, func(s rex.SessionInfo, _ int) (string, error) {
		blocks, err := cli.ListBlocks(ctx, s.SessionID)
		if err != nil {
			return "", nil
		}
		for _, b := range blocks.Blocks {
			if b.BlockID == blockID {
				return s.SessionID, nil
			}
		}
		return "", nil
	})
	if err != nil {
		return "", err
	}
	for _, id := range owners {
		if id != "" {
			return id, nil
		}
	}
	return "", nil
}

func newTerminal(cfg config.Config, bin string, out *output) *rex.Terminal {
	return rex.NewTerminal(&rex.Cli{Bin: bin}, rex.TerminalOptions{SubmitDelayMS: cfg.SubmitDelayMS, SubmitVerifyMS: cfg.SubmitVerifyMS, Log: func(msg string) { logLine(out.stderr, msg) }})
}

func cmdBind(ctx context.Context, args []string, out *output) int {
	mode := flag(args, "--mode")
	if mode == "" {
		mode = "inject"
	}
	if mode != "inject" && mode != "stream" {
		fmt.Fprintln(out.stderr, "--mode 只能是 inject（终端）或 stream（进程）")
		return 1
	}
	ttlMin := float64(bridge.BindTTLMS) / 60_000
	if t := flag(args, "--ttl"); t != "" {
		n, err := strconv.ParseFloat(jstext.Trim(t), 64)
		if err != nil {
			n = math.NaN()
		}
		ttlMin = n
	}
	profile := flag(args, "--profile")
	if profile == "" {
		profile = profiles.DefaultProfile
	}
	known, err := profiles.IsKnown(profile, config.Dir())
	if err != nil || !known {
		fmt.Fprintf(out.stderr, "profile %s 未配置：rex-lark profile add %s --env-file <含 FEISHU_APP_ID / FEISHU_APP_SECRET 的 .env>\n", profile, profile)
		return 1
	}
	ttlMS := int64(ttlMin * 60_000)
	store, ok := openStore(out)
	if !ok {
		return 1
	}
	defer store.Close()
	if mode == "stream" {
		if slices.Contains(args, "--home") {
			fmt.Fprintln(out.stderr, "stream 绑定只有一个渠道，没有主渠道：去掉 --home")
			return 1
		}
		req, err := bridge.RequestStreamBind(ctx, store, profile, flag(args, "--label"), ttlMS, nowMS())
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		botName, _ := botNameFromBridge(ctx, profile)
		fmt.Fprintf(out.stdout, "bind id: %s   （profile %s，stream 绑定「%s」，%s 分钟内有效，一次性）\n", req.Code, profile, req.Label, jsNumber(ttlMin))
		fmt.Fprintf(out.stdout, "\n在飞书里对 %s 发（群或私聊，不用 @）：bind %s\n", botOr(botName, profile), req.Code)
		return 0
	}
	blockID := flag(args, "--block")
	if blockID == "" {
		blockID = os.Getenv("REX_BLOCK")
	}
	if blockID == "" {
		fmt.Fprintln(out.stderr, "请在 Rex 终端里运行（会自动带 REX_BLOCK），或用 --block <id> 指定目标终端。")
		return 1
	}
	cfg, ok := loadConfig(out)
	if !ok {
		return 1
	}
	bin, err := resolveRexBin(cfg)
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	cli := &rex.Cli{Bin: bin}
	sessionID := flag(args, "--session")
	if sessionID == "" {
		if sessionID, err = resolveSession(ctx, cli, blockID); err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
	}
	if sessionID == "" {
		fmt.Fprintf(out.stderr, "找不到窗格 %s\n", blockID)
		return 1
	}
	home := slices.Contains(args, "--home")
	req, err := bridge.RequestBind(ctx, store, newTerminal(cfg, bin, out), blockID, sessionID, profile, ttlMS, home, nowMS())
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	botName, _ := botNameFromBridge(ctx, profile)
	homeNote := ""
	if home {
		homeNote = "，兑换后设为主渠道"
	}
	fmt.Fprintf(out.stdout, "bind id: %s   （profile %s%s，%s 分钟内有效，一次性）\n", req.Code, req.Profile, homeNote, jsNumber(ttlMin))
	fmt.Fprintf(out.stdout, "目标终端: %s · %s\n", rex.ShortID(blockID), req.Path)
	fmt.Fprintf(out.stdout, "\n在飞书里对 %s 发（群或私聊，不用 @）：bind %s\n", botOr(botName, profile), req.Code)
	return 0
}

func nowMS() int64 { return time.Now().UnixMilli() }

// jsNumber prints a number the way a template literal would: 10, 10.5, NaN.
func jsNumber(v float64) string { return fmt.Sprintf("%v", v) }

// botOr is how the bind instructions name the bot to talk to.
func botOr(botName, profile string) string {
	if botName != "" {
		return botName
	}
	if profile == profiles.DefaultProfile {
		return "机器人"
	}
	return profile + " 机器人"
}

func resolveRexBin(cfg config.Config) (string, error) {
	return rex.ResolveRexBin(cfg.RexBin, os.Getenv, exec.LookPath, homeDir())
}

func cmdBindings(ctx context.Context, args []string, out *output) int {
	store, ok := openStore(out)
	if !ok {
		return 1
	}
	defer store.Close()
	sub, target := first(args), ""
	if len(args) > 1 {
		target = args[1]
	}
	if sub == "ls" || sub == "list" || sub == "" {
		list, err := store.ListBindings(ctx)
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		if len(list) == 0 {
			fmt.Fprintln(out.stdout, "没有绑定")
			return 0
		}
		cfg, ok := loadConfig(out)
		if !ok {
			return 1
		}
		bin, err := resolveRexBin(cfg)
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		current, _ := bridge.NewClient(config.SockPath(), 0).Status(ctx)
		names, err := channelNames(ctx, list, labelsOf(current))
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		streams := map[string]bridge.StreamStatus{}
		for _, s := range streamsOf(current) {
			streams[s.Profile+":"+s.ChatID] = s
		}
		var inject []db.Binding
		for _, b := range list {
			if !b.IsStream() {
				inject = append(inject, b)
			}
		}
		live := bridge.LiveBindings(ctx, &rex.Cli{Bin: bin}, inject)
		i := 0
		for _, b := range list {
			name := names[b.ChatID]
			if name == "" {
				name = b.ChatID
			}
			if b.IsStream() {
				state := "无监听者"
				if st, found := streams[b.Profile+":"+b.ChatID]; found && st.Listening {
					state = "监听中"
				}
				fmt.Fprintf(out.stdout, "%s\t%s\t%s\t%s\tstream · %s\n", b.Profile, name, b.ChatID, labelOr(b.Label, "stream"), state)
				continue
			}
			home := ""
			if h, _ := store.HomeGet(ctx, b.Profile, b.Block()); h == b.ChatID {
				home = "\t主渠道"
			}
			fmt.Fprintf(out.stdout, "%s\t%s\t%s\t%s\t%s%s\n", b.Profile, name, b.ChatID, labelOr(b.Label, b.Path), bridge.LiveStateText(live[i]), home)
			i++
		}
		return 0
	}
	if target == "" {
		fmt.Fprintln(out.stdout, usage())
		return 1
	}
	if sub == "rm" || sub == "remove" {
		list, err := store.ListBindings(ctx)
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		var bound []string
		for _, b := range list {
			if b.ChatID == target && !slices.Contains(bound, b.Profile) {
				bound = append(bound, b.Profile)
			}
		}
		if bridge.BridgeIsRunning(ctx, config.SockPath()) {
			client := bridge.NewClient(config.SockPath(), 0)
			for _, profile := range bound {
				client.Unbind(ctx, profile, target)
			}
		} else {
			for _, profile := range bound {
				if _, err := store.RemoveBinding(ctx, profile, target); err != nil {
					fmt.Fprintln(out.stderr, err.Error())
					return 1
				}
			}
		}
		if err := store.HomeClearChat(ctx, target); err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		if len(bound) > 0 {
			fmt.Fprintf(out.stdout, "已解除 %s（%d 个 profile）\n", target, len(bound))
		} else {
			fmt.Fprintf(out.stdout, "没有绑定 %s\n", target)
		}
		return 0
	}
	if sub == "add" {
		chatID := flag(args, "--chat")
		if chatID == "" {
			fmt.Fprintln(out.stderr, "bindings add 需要 --chat <chat_id>（dry-run 可填 dry-run）")
			return 1
		}
		profile := flag(args, "--profile")
		if profile == "" {
			profile = profiles.DefaultProfile
		}
		if flag(args, "--mode") == "stream" {
			label, err := bridge.CleanStreamLabel(flag(args, "--label"))
			if err != nil {
				fmt.Fprintln(out.stderr, err.Error())
				return 1
			}
			if existing, _ := store.BindingByChat(ctx, profile, chatID); existing != nil && existing.IsStream() && bridge.BridgeIsRunning(ctx, config.SockPath()) {
				bridge.NewClient(config.SockPath(), 0).Unbind(ctx, profile, chatID)
			}
			bound, err := store.Bind(ctx, db.BindInput{Profile: profile, ChatID: chatID, Mode: "stream", Label: &label})
			if err != nil {
				fmt.Fprintln(out.stderr, err.Error())
				return 1
			}
			if !bound.OK {
				fmt.Fprintln(out.stderr, bound.Reason)
				return 1
			}
			fmt.Fprintf(out.stdout, "已绑定 %s/%s → stream「%s」：rex-lark listen --chat %s\n", profile, chatID, label, chatID)
			return 0
		}
		blockID := flag(args, "--block")
		if blockID == "" {
			blockID = target
		}
		cfg, ok := loadConfig(out)
		if !ok {
			return 1
		}
		bin, err := resolveRexBin(cfg)
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		cli := &rex.Cli{Bin: bin}
		sessionID := flag(args, "--session")
		if sessionID == "" {
			if sessionID, err = resolveSession(ctx, cli, blockID); err != nil {
				fmt.Fprintln(out.stderr, err.Error())
				return 1
			}
		}
		if sessionID == "" {
			fmt.Fprintf(out.stderr, "找不到窗格 %s\n", blockID)
			return 1
		}
		ws, err := newTerminal(cfg, bin, out).Workspace(ctx, blockID, sessionID)
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		bound, err := store.Bind(ctx, db.BindInput{Profile: profile, ChatID: chatID, BlockID: blockID, SessionID: sessionID, Path: ws.Path, Label: &ws.Label})
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		if !bound.OK {
			fmt.Fprintln(out.stderr, bound.Reason)
			return 1
		}
		home := slices.Contains(args, "--home")
		if home {
			if err := store.HomeSet(ctx, profile, blockID, chatID); err != nil {
				fmt.Fprintln(out.stderr, err.Error())
				return 1
			}
		}
		homeNote := ""
		if home {
			homeNote = "，主渠道"
		}
		fmt.Fprintf(out.stdout, "已绑定 %s/%s → %s（终端 %s）%s\n", profile, chatID, ws.Path, rex.ShortID(blockID), homeNote)
		return 0
	}
	fmt.Fprintln(out.stdout, usage())
	return 1
}

func labelOr(label *string, fallback string) string {
	if label != nil && *label != "" {
		return *label
	}
	return fallback
}

func labelsOf(status *bridge.StatusResponse) map[string]string {
	if status == nil {
		return nil
	}
	return status.ChatLabels
}

func streamsOf(status *bridge.StatusResponse) []bridge.StreamStatus {
	if status == nil {
		return nil
	}
	return status.Streams
}

// channelNames: a chat's name as the bridge learned it; the others are asked of Feishu here, each within
// its own bound.
func channelNames(ctx context.Context, bindings []db.Binding, known map[string]string) (map[string]string, error) {
	creds, err := profiles.LoadEnv(os.Getenv)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	rests := map[string]*lark.Rest{}
	restFor := func(profile string) *lark.Rest {
		c, ok := creds.Get(profile)
		if !ok {
			return nil
		}
		if r := rests[profile]; r != nil {
			return r
		}
		r := lark.NewRest(lark.RestOptions{AppID: c.AppID, AppSecret: c.AppSecret, Domain: string(cfg.Domain)})
		rests[profile] = r
		return r
	}
	names := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	seen := map[string]bool{}
	for _, b := range bindings {
		if seen[b.ChatID] {
			continue
		}
		seen[b.ChatID] = true
		if learned := known[b.Profile+":"+b.ChatID]; learned != "" {
			names[b.ChatID] = learned
			continue
		}
		rest := restFor(b.Profile)
		if rest == nil {
			continue
		}
		chatID := b.ChatID
		wg.Add(1)
		go func() {
			defer wg.Done()
			label := bridge.WithinMS(ctx, func(ctx context.Context) string {
				res, err := rest.Get(ctx, "/open-apis/im/v1/chats/"+lark.EncodeURIComponent(chatID), 0)
				if err != nil {
					return chatID
				}
				defer res.Body.Close()
				var body map[string]any
				if json.NewDecoder(res.Body).Decode(&body) != nil {
					return chatID
				}
				if label, ok := lark.ChatLabelFrom(body, chatID); ok {
					return label
				}
				return chatID
			}, 2000, chatID)
			mu.Lock()
			names[chatID] = label
			mu.Unlock()
		}()
	}
	wg.Wait()
	return names, nil
}

func cmdProfile(args []string, out *output) int {
	sub, name := first(args), ""
	if len(args) > 1 {
		name = args[1]
	}
	if sub == "ls" || sub == "" {
		fmt.Fprintf(out.stdout, "%s\t（环境变量 LARK_APP_ID / LARK_APP_SECRET）\n", profiles.DefaultProfile)
		names, err := profiles.Stored(config.Dir())
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		for _, n := range names {
			fmt.Fprintf(out.stdout, "%s\t%s\n", n, profiles.Path())
		}
		return 0
	}
	if name == "" || !(sub == "add" || sub == "rm" || sub == "remove") {
		fmt.Fprintln(out.stdout, usage())
		return 1
	}
	if sub != "add" {
		removed, err := profiles.Remove(name, config.Dir())
		if err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
		if removed {
			fmt.Fprintf(out.stdout, "已删除 profile %s\n", name)
		} else {
			fmt.Fprintf(out.stdout, "没有 profile %s\n", name)
		}
		return 0
	}
	envFile := flag(args, "--env-file")
	if envFile == "" {
		fmt.Fprintln(out.stderr, "profile add 需要 --env-file <含 FEISHU_APP_ID / FEISHU_APP_SECRET 的 .env 路径>（密钥不走命令行参数）")
		return 1
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	env := profiles.ParseEnvFile(string(raw))
	idKey, secretKey := flag(args, "--id-key"), flag(args, "--secret-key")
	if idKey == "" {
		idKey = "FEISHU_APP_ID"
	}
	if secretKey == "" {
		secretKey = "FEISHU_APP_SECRET"
	}
	appID, appSecret := env[idKey], env[secretKey]
	if appID == "" {
		appID = env["LARK_APP_ID"]
	}
	if appSecret == "" {
		appSecret = env["LARK_APP_SECRET"]
	}
	if appID == "" || appSecret == "" {
		fmt.Fprintf(out.stderr, "%s 里没有 FEISHU_APP_ID / FEISHU_APP_SECRET（或用 --id-key / --secret-key 指定变量名）\n", envFile)
		return 1
	}
	if err := profiles.Save(config.Dir(), name, profiles.Credentials{AppID: appID, AppSecret: appSecret}); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	fmt.Fprintf(out.stdout, "已保存 profile %s（appId %s）到 %s（600）；新身份在 bridge 下次启动时生效：rex-lark launchd restart\n", name, appID, profiles.Path())
	return 0
}

// cmdAgentSend is `rex-lark reply` / `notify`: hand the text to the running bridge over its Unix socket.
func cmdAgentSend(ctx context.Context, kind string, args []string, out *output) int {
	chatID, profile := flag(args, "--chat"), flag(args, "--profile")
	blockID := ""
	if chatID == "" {
		blockID = flag(args, "--block")
		if blockID == "" {
			blockID = os.Getenv("REX_BLOCK")
		}
	}
	if chatID != "" && flag(args, "--block") != "" {
		fmt.Fprintln(out.stderr, "--block 和 --chat 只能给一个")
		return 1
	}
	if chatID != "" && flag(args, "--to") != "" {
		fmt.Fprintln(out.stderr, "stream 绑定只有一个渠道，没有 --to")
		return 1
	}
	if profile != "" && chatID == "" {
		fmt.Fprintln(out.stderr, "--profile 跟 --chat 一起用")
		return 1
	}
	var files []string
	for i, a := range args {
		if i == 0 || args[i-1] != "--file" {
			continue
		}
		for _, f := range strings.Split(a, ",") {
			if f = jstext.Trim(f); f != "" {
				files = append(files, f)
			}
		}
	}
	to := flag(args, "--to")
	var text []string
	for i, a := range args {
		prev := ""
		if i > 0 {
			prev = args[i-1]
		}
		if !strings.HasPrefix(a, "--") && prev != "--block" && prev != "--file" && prev != "--to" && prev != "--chat" && prev != "--profile" {
			text = append(text, a)
		}
	}
	pendingID := ""
	if handle := os.Getenv("ORCA_TERMINAL_HANDLE"); handle != "" && blockID == "" && chatID == "" {
		rt, err := bridge.NewClient(config.SockPath(), 0).OrcaRoute(ctx, bridge.OrcaRoute{Terminal: handle, To: to})
		if err != nil {
			fmt.Fprintln(out.stderr, "未发送：", err)
			return 1
		}
		chatID, profile, to = rt.ChatID, rt.Profile, ""
		if kind == "reply" && len(files) == 0 {
			pendingID = rt.MessageID
			if len(args) == 1 && args[0] == "--receipt" {
				if rt.Tag == "" {
					fmt.Fprintln(out.stderr, "没有待回复的飞书消息")
					return 1
				}
				fmt.Fprintln(out.stdout, rt.Tag)
				return 0
			}
		}
	}
	if (blockID == "" && chatID == "") || (strings.Join(text, " ") == "" && len(files) == 0) {
		fmt.Fprintln(out.stdout, usage())
		return 1
	}
	body, err := bridge.NewClient(config.SockPath(), 0).Send(ctx, bridge.SendRequest{
		PendingID: pendingID, BlockID: blockID, ChatID: chatID, Profile: profile, To: to, Kind: kind, Text: jstext.Trim(strings.Join(text, " ")), Files: files,
	})
	if err != nil {
		fmt.Fprintf(out.stderr, "bridge 未运行或不可达（先 rex-lark start）：%v\n", err)
		return 1
	}
	if !body.OK {
		fmt.Fprintf(out.stderr, "未发送：%s\n", body.Reason) // the bridge answered and refused: not "bridge down" above
		return 1
	}
	where := fmt.Sprintf("群 %s", body.ChatID)
	if body.Channel != "" && body.Channel != body.ChatID {
		where = fmt.Sprintf("「%s」（%s）", body.Channel, body.ChatID)
	}
	filesNote := ""
	if body.Files != nil && len(body.Files.Sent) > 0 {
		filesNote = "，文件 " + strings.Join(body.Files.Sent, "、")
	}
	fmt.Fprintf(out.stdout, "已发到飞书%s%s\n", where, filesNote)
	if body.Files != nil {
		for _, f := range body.Files.Failed {
			fmt.Fprintf(out.stderr, "文件未发：%s\n", f)
		}
	}
	return 0
}

// botNameFromBridge is the bot name as the running bridge reports it; empty when no bridge is up.
func botNameFromBridge(ctx context.Context, profile string) (string, error) {
	s, err := bridge.NewClient(config.SockPath(), 0).Status(ctx)
	if err != nil || s == nil {
		return "", err
	}
	for _, p := range s.Profiles {
		if p.Name == profile && p.BotName != nil {
			return *p.BotName, nil
		}
	}
	if profile == profiles.DefaultProfile && s.BotName != nil {
		return *s.BotName, nil
	}
	return "", nil
}

// WaitForFreshBridge waits for the bridge launchd was just told to start: the one it replaces may still
// answer for a moment, and then for a moment nothing does. Gives up after `tries` asks, and the caller
// reports what is there.
func WaitForFreshBridge(status func() (*bridge.StatusResponse, error), askedAtMS int64, tries int, pause func()) {
	for i := 0; i < tries; i++ {
		s, err := status()
		if err == nil && s != nil {
			if startedAt, err := time.Parse(time.RFC3339Nano, s.StartedAt); err == nil && startedAt.UnixMilli() >= askedAtMS {
				return
			}
		}
		pause()
	}
}

func bridgeStatus(s *bridge.StatusResponse) string {
	if s == nil {
		return "bridge：未运行（rex-lark start 或 rex-lark launchd install）"
	}
	bots := ""
	if len(s.Profiles) > 0 {
		var names []string
		for _, p := range s.Profiles {
			names = append(names, labelOr(p.BotName, p.Name))
		}
		bots = strings.Join(names, "、")
	} else if s.BotName != nil {
		bots = *s.BotName
	}
	startedAt := s.StartedAt
	if t, err := time.Parse(time.RFC3339Nano, s.StartedAt); err == nil {
		startedAt = t.Local().Format("15:04:05") // the bridge stamps UTC; the clock on the wall is not
	}
	running := fmt.Sprintf("bridge：运行中（pid %d，启动于 %s", s.PID, startedAt)
	if bots != "" {
		running += "，bot " + bots
	}
	running += "）"
	if health := healthLine(s); health != "" {
		return running + "\n" + health
	}
	return running
}

// healthLine is what the bridge knows of itself, on one line; nothing for a bridge that reports none of it.
func healthLine(s *bridge.StatusResponse) string {
	if s.Health == nil && s.RexEventsConnected == nil && s.RSSBytes == nil {
		return ""
	}
	mark := func(ok bool) string {
		if ok {
			return "✓"
		}
		return "✗"
	}
	var parts []string
	profiles := make([]string, 0, len(s.Health))
	for profile := range s.Health {
		profiles = append(profiles, profile)
	}
	sort.Strings(profiles)
	for _, profile := range profiles {
		h := s.Health[profile]
		part := fmt.Sprintf("%s %s", profile, mark(h.Connected))
		if h.Reconnects != 0 {
			part += fmt.Sprintf("（重连 %d）", h.Reconnects)
		}
		if h.LastError != "" {
			part += fmt.Sprintf("（%s）", h.LastError)
		}
		parts = append(parts, part)
	}
	if s.RexEventsConnected != nil {
		parts = append(parts, "rex 事件流 "+mark(*s.RexEventsConnected))
	}
	if s.RSSBytes != nil {
		parts = append(parts, fmt.Sprintf("内存 %d MiB", int64(math.Round(float64(*s.RSSBytes)/1048576))))
	}
	return "连接：" + strings.Join(parts, " · ")
}

func cmdMonitor(ctx context.Context, arg string, out *output) int {
	store, ok := openStore(out)
	if !ok {
		return 1
	}
	defer store.Close()
	on, err := store.MonitorGet(ctx)
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	if arg == "" {
		state, will := "off", "不会"
		if on {
			state, will = "on", "会"
		}
		fmt.Fprintf(out.stdout, "monitor %s：本机所有终端本地发起的轮次结束%s发 ✅ Done（飞书发起的轮次总会发）\n", state, will)
		return 0
	}
	if arg != "on" && arg != "off" {
		fmt.Fprintln(out.stdout, usage())
		return 1
	}
	// Through the running bridge when possible: it owns the broadcast and the Done suppression.
	r := bridge.NewClient(config.SockPath(), 0).Monitor(ctx, arg == "on")
	if r.Reached {
		if r.Broadcast != nil {
			skipped := ""
			if len(r.Broadcast.Skipped) > 0 {
				skipped = fmt.Sprintf("，跳过 %d 个：%s", len(r.Broadcast.Skipped), strings.Join(r.Broadcast.Skipped, "；"))
			}
			fmt.Fprintf(out.stdout, "monitor %s（本机全局）：已通知 %d 个终端%s\n", arg, len(r.Broadcast.Delivered), skipped)
		} else if arg == "on" { // monitorBroadcast is off: the switch alone moved
			fmt.Fprintf(out.stdout, "monitor on（本机全局）：本机所有终端本地发起的轮次结束也会发 ✅ Done\n")
		} else {
			fmt.Fprintf(out.stdout, "monitor off（本机全局）：只有从飞书发起的轮次结束才发 ✅ Done\n")
		}
		return 0
	}
	if err := store.MonitorSet(ctx, arg == "on"); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	fmt.Fprintf(out.stdout, "monitor %s（本机全局）：bridge 未运行，只切了开关、没有通知终端\n", arg)
	return 0
}

// cmdSkillInstall is `rex-lark skill install`: the bundled agent skill into an agent's skills directory.
func cmdSkillInstall(args []string, out *output) int {
	dir := flag(args, "--dir")
	if dir == "" {
		dir = filepath.Join(homeDir(), ".pi", "agent", "skills")
	}
	target := filepath.Join(dir, "rex-lark")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	if content, err := os.ReadFile(filepath.Join(target, "SKILL.md")); err == nil {
		if string(content) == assets.SkillMD {
			fmt.Fprintf(out.stdout, "已经装好：%s\n", target)
			return 0
		}
		fmt.Fprintf(out.stderr, "%s 已存在且不是本包的 skill，先处理它\n", target)
		return 1
	} else if _, statErr := os.Stat(target); statErr == nil {
		fmt.Fprintf(out.stderr, "%s 已存在且不是本包的 skill，先处理它\n", target)
		return 1
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	if err := os.WriteFile(filepath.Join(target, "SKILL.md"), []byte(assets.SkillMD), 0o644); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	fmt.Fprintf(out.stdout, "已安装：%s（本二进制内置的 skill）\n", target)
	return 0
}

func cmdStatus(ctx context.Context, out *output) int {
	tr := bridge.NewTrace("status")
	ctx = bridge.WithTrace(ctx, tr)
	defer bridge.End(tr, nil)
	cfg, ok := loadConfig(out)
	if !ok {
		return 1
	}
	store, ok := openStore(out)
	if !ok {
		return 1
	}
	defer store.Close()
	bindings, err := store.ListBindings(ctx)
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	bridge.Mark(tr, "config+open")
	rexBin, rexBinError := "", ""
	if bin, err := resolveRexBin(cfg); err != nil {
		rexBinError = err.Error()
	} else {
		rexBin = bin
	}
	var tabs []db.Binding
	seen := map[string]bool{}
	for _, b := range bindings {
		if !b.IsStream() && !seen[b.Block()] {
			seen[b.Block()] = true
			tabs = append(tabs, b)
		}
	}
	var liveTabs []bridge.LiveBinding
	var liveDone chan struct{}
	liveCtx, cancelLive := context.WithCancel(ctx)
	defer cancelLive()
	if len(tabs) > 0 && rexBin != "" {
		liveDone = make(chan struct{})
		go func() {
			defer close(liveDone)
			liveTabs = bridge.LiveBindings(liveCtx, bridge.TracedCLI(&rex.Cli{Bin: rexBin}), tabs)
		}()
	}
	waitLive := func() {
		if liveDone != nil {
			<-liveDone
		}
	}
	live, _ := bridge.NewClient(config.SockPath(), 0).Status(ctx)
	bridge.Mark(tr, "socket-status")
	fmt.Fprintln(out.stdout, bridgeStatus(live))
	names, err := channelNames(ctx, bindings, labelsOf(live))
	if err != nil {
		cancelLive()
		waitLive()
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	bridge.Mark(tr, "channel-names")
	homes := map[string]bool{}
	homeChats, _ := store.HomeChatIDs(ctx)
	for _, chatID := range homeChats {
		homes[chatID] = true
	}
	_, hasCreds := config.ReadCredentials(os.Getenv)
	fmt.Fprintln(out.stdout, bridge.LocalStatus(ctx, store, bridge.LocalStatusExtra{
		RexBin: orString(rexBin, "不可用："+rexBinError), Credentials: hasCreds, Profiles: knownProfiles(), ChatNames: names, Homes: homes, Streams: streamsOf(live),
	}, nowMS()))
	bridge.Mark(tr, "local-status")
	waitLive()
	if len(liveTabs) > 0 {
		fmt.Fprintln(out.stdout, "终端现状：")
		for _, l := range liveTabs {
			fmt.Fprintln(out.stdout, bridge.FormatLiveBinding(l))
		}
	}
	bridge.Mark(tr, "live-bindings")
	return 0
}

func orString(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}

// knownProfiles is every profile `rex-lark status` lists: the default one, those with credentials, those stored.
func knownProfiles() []string {
	creds, _ := profiles.LoadEnv(os.Getenv)
	stored, _ := profiles.Stored(config.Dir())
	set := map[string]bool{profiles.DefaultProfile: true}
	for _, n := range creds.Names {
		set[n] = true
	}
	for _, n := range stored {
		set[n] = true
	}
	out := make([]string, 0, len(set))
	for n := range set {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func cmdSend(ctx context.Context, args []string, out *output) int {
	blockID := flag(args, "--block")
	var text []string
	for i, a := range args {
		prev := ""
		if i > 0 {
			prev = args[i-1]
		}
		if !strings.HasPrefix(a, "--") && prev != "--block" && prev != "--session" {
			text = append(text, a)
		}
	}
	if blockID == "" || strings.Join(text, " ") == "" {
		fmt.Fprintln(out.stdout, usage())
		return 1
	}
	cfg, ok := loadConfig(out)
	if !ok {
		return 1
	}
	store, ok := openStore(out)
	if !ok {
		return 1
	}
	defer store.Close()
	bin, err := resolveRexBin(cfg)
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	cli := &rex.Cli{Bin: bin}
	sessionID := flag(args, "--session")
	if sessionID == "" {
		if sessionID, err = resolveSession(ctx, cli, blockID); err != nil {
			fmt.Fprintln(out.stderr, err.Error())
			return 1
		}
	}
	if sessionID == "" {
		fmt.Fprintf(out.stderr, "找不到窗格 %s\n", blockID)
		return 1
	}
	result, err := newTerminal(cfg, bin, out).Inject(ctx, blockID, sessionID, strings.Join(text, " "))
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	if !result.OK && result.Gone {
		_ = store.BlockStateDelete(ctx, blockID)
	}
	if result.OK {
		fmt.Fprintf(out.stdout, "已注入 %s\n", blockID)
		return 0
	}
	fmt.Fprintf(out.stderr, "未注入：%s\n", result.Reason)
	return 1
}
