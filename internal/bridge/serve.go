package bridge

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

type ServeDeps struct {
	DB         *Store
	Config     config.Config
	CLI        RexCLI
	Transports map[string]Transport
	Log        func(string)
	// Identity is what `rex-lark status` reports: every connected identity, and the default one's bot name.
	Identity []ProfileIdentity
	SockPath string
	Timers   Timers
	// InboxDir is where attachments land; the bridge runs the inbox's one sweeper.
	InboxDir string
}

// Served is the bridge between the Unix socket and the bridge: every route the CLI can reach goes through
// here, and with `watch` the Rex event loop runs until `Stop`.
type Served struct {
	Bridge  *Bridge
	deps    ServeDeps
	watch   bool
	server  *LocalServer
	cancel  context.CancelFunc
	done    chan struct{}
	stop    sync.Once
	stopped chan struct{}
	mu      sync.Mutex
	ended   bool
	// exit is how the watchdog ends the process with a non-zero code; whoever runs the loop reads it.
	exit chan int
}

// onFatal is the watchdog's word that a Feishu connection is not coming back.
func (s *Served) onFatal(reason string) {
	s.deps.Log(reason)
	select {
	case s.exit <- 1:
	default:
	}
}

func Serve(ctx context.Context, deps ServeDeps, watch bool) (*Served, error) {
	s := &Served{deps: deps, watch: watch, done: make(chan struct{}), stopped: make(chan struct{}), exit: make(chan int, 1)}
	inbox := NewInboxSweeper(SweeperOptions{Dir: deps.InboxDir, MaxBytes: deps.Config.InboxMaxBytes, OnLog: deps.Log, Timers: deps.Timers})
	bridge := New(Deps{DB: deps.DB, Config: deps.Config, CLI: deps.CLI, Transports: deps.Transports, Log: deps.Log, Inbox: inbox, Timers: deps.Timers, OnFatal: s.onFatal})
	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	var botName *string
	for _, c := range deps.Identity {
		if c.Name == profiles.DefaultProfile {
			botName = c.BotName
		}
	}
	server, err := StartLocalServer(ServerOptions{
		SockPath: deps.SockPath,
		Status: func(ctx context.Context) StatusResponse {
			var tr *trace
			if timing {
				tr = newTrace("bridge-status")
				defer tr.end(nil)
			}
			go bridge.WarmChatLabels(context.WithoutCancel(ctx))
			bindings, _ := deps.DB.ListBindings(ctx)
			tr.mark("bindings")
			rss := CurrentRSS()
			tr.mark("rss")
			up := bridge.RexEventsConnected()
			streams := bridge.StreamStatuses()
			tr.mark("streams")
			labels := bridge.ChatLabels()
			health := bridge.TransportHealth()
			tr.mark("labels+health")
			return StatusResponse{
				StartedAt: startedAt, Bindings: len(bindings), BotName: botName, Profiles: deps.Identity,
				Streams: streams, ChatLabels: labels, RSSBytes: &rss, RexEventsConnected: &up,
				Health: health,
			}
		},
		Monitor: func(ctx context.Context, on bool) (*MonitorBroadcast, error) { return bridge.SetMonitor(ctx, on) },
		Send: func(ctx context.Context, r SendRequest) SendResponse {
			if r.ChatID != "" {
				return bridge.SendFromAgent(ctx, SendTarget{ChatID: r.ChatID, Profile: r.Profile}, r.Text, r.Kind, r.Files)
			}
			return bridge.SendFromAgent(ctx, SendTarget{BlockID: r.BlockID, To: r.To}, r.Text, r.Kind, r.Files)
		},
		Inbound: bridge.AttachListener,
		Unbind:  bridge.ReleaseChat,
	})
	if err == nil {
		if err = bridge.BindInbound(ctx); err != nil {
			server.Stop()
		}
	}
	if err != nil {
		bridge.Stop()
		for _, t := range deps.Transports {
			t.Stop()
		}
		deps.DB.Close()
		return nil, err
	}
	s.Bridge, s.server = bridge, server
	prefix := ""
	for _, t := range deps.Transports {
		if _, dry := t.(*Console); dry {
			prefix = "dry-run "
		}
	}
	deps.Log(fmt.Sprintf("%sbridge 已启动，rex=%s，socket=%s", prefix, cliBin(deps.CLI), deps.SockPath))
	return s, nil
}

func cliBin(cli RexCLI) string {
	if c, ok := cli.(*rex.Cli); ok {
		return c.Bin
	}
	return "rex"
}

func (s *Served) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		cancel()
		return nil
	}
	s.cancel = cancel
	s.mu.Unlock()
	if s.watch {
		go func() {
			defer close(s.done)
			rex.Watch(runCtx, s.deps.CLI, rex.WatchOptions{Log: s.deps.Log})(func(ev rex.Event) bool {
				if runCtx.Err() != nil {
					return false
				}
				if err := s.Bridge.Handle(runCtx, ev); err != nil {
					s.deps.Log(fmt.Sprintf("处理事件失败: %v", err))
				}
				return runCtx.Err() == nil
			})
		}()
	} else {
		close(s.done)
	}
	<-runCtx.Done()
	return nil
}

// Wait blocks until the event loop ends.
func (s *Served) Wait() {
	<-s.done
}

// runUntilStopped is the process's main loop. A signal asked for the stop (0), the watchdog gave up (1,
// which is what launchd needs to start the bridge again), or something else stopped the bridge (0).
func runUntilStopped(s *Served, sig <-chan os.Signal) int {
	go s.Run(context.Background())
	code := 0
	select {
	case <-sig:
	case code = <-s.exit:
	case <-s.stopped:
	}
	s.Stop()
	return code
}

// Stop: the listeners get their end frames while the socket still serves them, then the socket closes.
func (s *Served) Stop() {
	s.stop.Do(func() {
		s.mu.Lock()
		s.ended = true
		cancel := s.cancel
		s.mu.Unlock()
		if cancel != nil {
			cancel()
			<-s.done
		}
		s.Bridge.Stop()
		s.server.Stop()
		for _, t := range s.deps.Transports {
			t.Stop()
		}
		s.deps.DB.Close()
		s.deps.Log("bridge 已停止")
		close(s.stopped)
	})
}

// StartBridge is `rex-lark start`: connect every profile to Feishu, then serve the bridge until SIGINT or
// SIGTERM. The return value is the process's exit code.
func StartBridge(dryRun bool, log func(string)) int {
	ctx := context.Background()
	cfg, err := config.Load()
	if err != nil {
		log(err.Error())
		return 1
	}
	store, err := db.Open(config.DBPath())
	if err != nil {
		log(err.Error())
		return 1
	}
	cli, err := resolveCLI(cfg)
	if err != nil {
		store.Close()
		log(err.Error())
		return 1
	}
	creds, err := profiles.Load(config.Dir(), os.Getenv)
	if err != nil {
		log(err.Error())
		return 1
	}
	if _, ok := creds.Get(profiles.DefaultProfile); !dryRun && !ok {
		store.Close()
		log("缺少 LARK_APP_ID / LARK_APP_SECRET（rex-lark init 后加入 ~/.zshrc）；只看出站可用 --dry-run")
		return 1
	}
	if BridgeIsRunning(ctx, config.SockPath()) {
		store.Close()
		log("已有 bridge 在运行（socket 有响应）；两个实例会分摊飞书事件并重复注入，先停掉它")
		return 1
	}
	domain := apiBase(cfg, log)
	transports := map[string]Transport{}
	var connected []ProfileIdentity
	names := creds.Names
	if dryRun {
		names = append([]string{profiles.DefaultProfile}, mustStored()...)
	}
	seen := map[string]bool{}
	for _, profile := range names {
		if seen[profile] {
			continue
		}
		seen[profile] = true
		if dryRun {
			t := NewConsole(profile, nil)
			_ = t.Start(ctx)
			transports[profile] = t
			connected = append(connected, ProfileIdentity{Name: profile})
			continue
		}
		c, _ := creds.Get(profile)
		userName := profile
		if profile == profiles.DefaultProfile {
			if env := os.Getenv("LARK_BOT_USERNAME"); env != "" {
				userName = env
			} else {
				userName = "rex-lark"
			}
		}
		transport := lark.NewDirect(lark.Options{AppID: c.AppID, AppSecret: c.AppSecret, Domain: domain, UserName: userName, InboxDir: config.InboxDir(), InboxMaxBytes: cfg.InboxMaxBytes, Log: log})
		if err := transport.Start(ctx); err != nil {
			if profile == profiles.DefaultProfile {
				store.Close()
				log(err.Error())
				return 1
			}
			log(fmt.Sprintf("profile %s 连接失败，该身份本次不服务：%v", profile, err))
			continue
		}
		transports[profile] = transport
		identity := ProfileIdentity{Name: profile}
		if name, err := transport.BotName(ctx); err == nil && name != "" {
			identity.BotName = &name
			log(fmt.Sprintf("bot（%s）：%s", profile, name))
		}
		connected = append(connected, identity)
	}
	served, err := Serve(ctx, ServeDeps{
		DB: store, Config: cfg, CLI: cli, Transports: transports, Log: log, Identity: connected, SockPath: config.SockPath(),
		InboxDir: config.InboxDir(),
	}, true)
	var inUse *SocketInUseError
	if errors.As(err, &inUse) {
		log(fmt.Sprintf("已有 bridge 在运行或 socket 被占用（%s）；两个实例会分摊飞书事件并重复注入，先停掉它", inUse.Reason))
		return 1
	}
	if err != nil {
		log(err.Error())
		return 1
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sig)
	return runUntilStopped(served, sig)
}

// apiBase is whose Feishu the bridge talks to, or the stand-in on this machine REX_LARK_API_BASE names
// (`http://127.0.0.1[:port]` or `http://localhost[:port]`): the only way to run the real binary against a
// fake. Nothing else is taken, so no environment variable can send the bridge's credentials off this machine.
func apiBase(cfg config.Config, log func(string)) string {
	base := os.Getenv("REX_LARK_API_BASE")
	if base == "" {
		return string(cfg.Domain)
	}
	if u, err := url.Parse(base); err == nil && u.Scheme == "http" && loopbackHost(u.Hostname()) &&
		(u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" && u.User == nil {
		return strings.TrimRight(base, "/")
	}
	log("REX_LARK_API_BASE 只接受 http://127.0.0.1 或 http://localhost（可带端口），已忽略：" + base)
	return string(cfg.Domain)
}

func loopbackHost(host string) bool { return host == "127.0.0.1" || host == "localhost" }

func resolveCLI(cfg config.Config) (*rex.Cli, error) {
	bin, err := rex.ResolveRexBin(cfg.RexBin, os.Getenv, exec.LookPath, homeDir())
	if err != nil {
		return nil, err
	}
	return &rex.Cli{Bin: bin}, nil
}

func homeDir() string {
	home, _ := os.UserHomeDir()
	return home
}

func mustStored() []string {
	names, _ := profiles.Stored(config.Dir())
	return names
}
