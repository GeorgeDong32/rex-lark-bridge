package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
)

// LaunchdLabel is the launchd user agent's name.
const LaunchdLabel = "rex-lark-bridge"

func launchdPlist() string {
	return filepath.Join(homeDir(), "Library", "LaunchAgents", LaunchdLabel+".plist")
}

// sh runs a command and answers its exit code with whatever it printed, stdout and stderr together.
func sh(cmd ...string) (int, string) {
	var b bytes.Buffer
	c := exec.Command(cmd[0], cmd[1:]...)
	c.Stdout, c.Stderr = &b, &b
	err := c.Run()
	code := 0
	if err != nil {
		code = 1
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		}
		if code <= 0 {
			code = 1
		}
	}
	return code, strings.TrimSpace(b.String())
}

func cmdLaunchd(ctx context.Context, sub string, out *output) int {
	uid := os.Getuid()
	if uid < 0 {
		fmt.Fprintln(out.stderr, "launchd 只在 macOS 上可用")
		return 1
	}
	domain := fmt.Sprintf("gui/%d", uid)
	if sub == "uninstall" {
		code, text := sh("launchctl", "bootout", domain+"/"+LaunchdLabel)
		_ = os.Remove(launchdPlist())
		if code == 0 {
			fmt.Fprintln(out.stdout, "已停止并移除 launchd 代理（env.sh 保留，密钥未动）")
		} else {
			if text == "" {
				text = "未加载"
			}
			fmt.Fprintf(out.stdout, "launchctl: %s；plist 已移除（如存在）\n", text)
		}
		return 0
	}
	if sub == "status" || sub == "restart" {
		if sub == "restart" {
			askedAt := nowMS()
			code, text := sh("launchctl", "kickstart", "-k", domain+"/"+LaunchdLabel)
			if code != 0 {
				fmt.Fprintf(out.stderr, "重启失败：%s\n", text)
				return 1
			}
			fmt.Fprintln(out.stdout, "已重启 launchd 代理")
			client := bridge.NewClient(config.SockPath(), 0)
			WaitForFreshBridge(func() (*bridge.StatusResponse, error) { return client.Status(ctx) }, askedAt, 150, func() { time.Sleep(100 * time.Millisecond) })
		}
		live, _ := bridge.NewClient(config.SockPath(), 0).Status(ctx)
		fmt.Fprintln(out.stdout, bridgeStatus(live))
		if _, err := os.Stat(launchdPlist()); err == nil {
			fmt.Fprintf(out.stdout, "launchd：已安装（%s）\n日志：%s\n", launchdPlist(), config.LogPath())
		} else {
			fmt.Fprintln(out.stdout, "launchd：未安装")
		}
		return 0
	}
	if sub != "install" {
		fmt.Fprintln(out.stdout, usage())
		return 1
	}
	creds, ok := config.ReadCredentials(os.Getenv)
	if !ok {
		fmt.Fprintln(out.stderr, "当前 shell 里没有 LARK_APP_ID / LARK_APP_SECRET，无法写 env.sh。\n它们在 ~/.zshrc 里（只对交互式 zsh 生效）：在终端 tab 里先 `source ~/.zshrc` 或新开一个 tab，再运行。")
		return 1
	}
	bin, err := os.Executable()
	if err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	if real, err := filepath.EvalSymlinks(bin); err == nil {
		bin = real
	}
	// Two bridges would split the Feishu event stream between them and double-inject.
	if bridge.BridgeIsRunning(ctx, config.SockPath()) && !slices.Contains(os.Args, "--force") {
		fmt.Fprintln(out.stderr, "已有 bridge 在运行（比如 Rex 窗格里的 rex-lark start）。先停掉它再 install，或加 --force。")
		return 1
	}
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	envSh := config.EnvShPath()
	if err := os.WriteFile(envSh, []byte(fmt.Sprintf("# sourced by ~/.config/rex-lark/launchd.sh (launchd) and optionally by ~/.zshrc\nexport LARK_APP_ID=%s\nexport LARK_APP_SECRET=%s\n", creds.AppID, creds.AppSecret)), 0o600); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	_ = os.Chmod(envSh, 0o600)
	home := homeDir()
	wrapper := config.WrapperPath()
	if err := os.WriteFile(wrapper, []byte(launchdWrapper(envSh, bin)), 0o700); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	agents := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	if err := os.WriteFile(launchdPlist(), []byte(launchdAgent(home, wrapper)), 0o644); err != nil {
		fmt.Fprintln(out.stderr, err.Error())
		return 1
	}
	sh("launchctl", "bootout", domain+"/"+LaunchdLabel)
	// launchd finishes a bootout asynchronously; bootstrapping before the old service is gone fails with
	// "Input/output error" and leaves nothing running, so wait for it to go and retry the bootstrap.
	for i := 0; i < 50; i++ {
		if code, _ := sh("launchctl", "print", domain+"/"+LaunchdLabel); code != 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	code, text := sh("launchctl", "bootstrap", domain, launchdPlist())
	for i := 0; code != 0 && i < 3; i++ {
		time.Sleep(time.Second)
		code, text = sh("launchctl", "bootstrap", domain, launchdPlist())
	}
	if code != 0 {
		fmt.Fprintf(out.stderr, "launchctl bootstrap 失败：%s\n", text)
		return 1
	}
	for i := 0; i < 100 && !bridge.BridgeIsRunning(ctx, config.SockPath()); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if !bridge.BridgeIsRunning(ctx, config.SockPath()) {
		fmt.Fprintf(out.stderr, "launchd 代理已装上但 bridge 没有应答；看日志 %s\n", config.LogPath())
		return 1
	}
	live, _ := bridge.NewClient(config.SockPath(), 0).Status(ctx)
	fmt.Fprintf(out.stdout, `已安装并启动 launchd 代理 %s
  plist：%s
  密钥：%s（600）
  日志：%s
%s
之后：rex-lark launchd restart 重启（更新代码后）；rex-lark launchd uninstall 卸载。
~/.zshrc 里的两行 export 可以换成 source %s
`, LaunchdLabel, launchdPlist(), envSh, config.LogPath(), bridgeStatus(live), envSh)
	return 0
}

// launchdWrapper is the agent's entry script: it sources the credentials and execs this binary, from the
// directory the binary lives in (launchd's own working directory is "/").
func launchdWrapper(envSh, bin string) string {
	return fmt.Sprintf(`#!/bin/zsh
# launchd entry for rex-lark: credentials live in env.sh (600), never in the plist.
set -a; source "%s"; set +a
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
cd "%s"
exec "%s" start >> "%s" 2>&1
`, envSh, filepath.Dir(bin), bin, config.LogPath())
}

// launchdAgent is the user agent: started at login, kept alive, its log inside the owner-only config dir
// (launchd creates the file before any umask of ours applies).
func launchdAgent(home, wrapper string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array><string>/bin/zsh</string><string>%s</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>10</integer>
  <key>WorkingDirectory</key><string>%s</string>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, LaunchdLabel, wrapper, home, config.LogPath(), config.LogPath())
}
