package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
)

func TestLaunchdFiles(t *testing.T) {
	t.Run("Given where the binary and the credentials are / When the agent's files are written / Then the wrapper execs the binary with its credentials and no runtime's PATH, and the plist keeps it alive with its log inside the config dir", func(t *testing.T) {
		startHarness(t, harnessOptions{})
		envSh, bin := config.EnvShPath(), "/opt/rex-lark/bin/rex-lark"
		wrapper := launchdWrapper(envSh, bin)
		for _, want := range []string{
			"#!/bin/zsh\n",
			`set -a; source "` + envSh + `"; set +a`,
			`export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"`,
			`cd "/opt/rex-lark/bin"`,
			`exec "` + bin + `" start >> "` + config.LogPath() + `" 2>&1`,
		} {
			if !strings.Contains(wrapper, want) {
				t.Fatalf("wrapper lacks %q:\n%s", want, wrapper)
			}
		}
		if strings.Contains(wrapper, ".bun") {
			t.Fatalf("the wrapper still leans on bun's PATH:\n%s", wrapper)
		}
		plist := launchdAgent("/Users/someone", config.WrapperPath())
		for _, want := range []string{
			"<key>Label</key><string>" + LaunchdLabel + "</string>",
			"<array><string>/bin/zsh</string><string>" + config.WrapperPath() + "</string></array>",
			"<key>RunAtLoad</key><true/>",
			"<key>KeepAlive</key><true/>",
			"<key>ThrottleInterval</key><integer>10</integer>",
			"<key>WorkingDirectory</key><string>/Users/someone</string>",
			"<key>StandardOutPath</key><string>" + config.LogPath() + "</string>",
			"<key>StandardErrorPath</key><string>" + config.LogPath() + "</string>",
		} {
			if !strings.Contains(plist, want) {
				t.Fatalf("plist lacks %q:\n%s", want, plist)
			}
		}
		if filepath.Dir(config.LogPath()) != config.Dir() {
			t.Fatalf("%s is outside the owner-only config dir %s", config.LogPath(), config.Dir())
		}
	})
}
