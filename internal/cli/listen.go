package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/profiles"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// A stream that ended within this long was never really up: the next try waits, and waits longer each time.
const ListenStableMS = 10_000

// ListenBackoff: the first wait after a stream that ended at once, and the longest.
const (
	ListenBackoffFirstMS = 1000
	ListenBackoffMaxMS   = 30_000
)

// ListenPause: how long to wait before asking for the stream again, and the wait after that one.
func ListenPause(backoffMS, lastedMS int64) (pauseMS, nextBackoffMS int64) {
	if lastedMS > ListenStableMS {
		return 0, ListenBackoffFirstMS
	}
	next := backoffMS * 2
	if next > ListenBackoffMaxMS {
		next = ListenBackoffMaxMS
	}
	return backoffMS, next
}

// cmdListen is `rex-lark listen`: frames to stdout, one JSON per line, notes to stderr. Exits 0 when the
// binding ends, 2 when the binding is not a stream's, 3 when another listener holds it; when the bridge
// goes away it reconnects with backoff, so the process survives a restart.
func cmdListen(args []string, out *output) int {
	var chats []string
	for i, a := range args {
		if i > 0 && args[i-1] == "--chat" {
			chats = append(chats, a)
		}
	}
	if len(chats) == 0 {
		fmt.Fprintln(out.stderr, "listen 需要 --chat <chat_id>（可重复）")
		return 2
	}
	profile := profiles.DefaultProfile
	if p := flag(args, "--profile"); p != "" {
		profile = p
	}
	client := bridge.NewClient(config.SockPath(), 0)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	backoff := int64(ListenBackoffFirstMS)
	stderr := out.stderr
	for ctx.Err() == nil {
		status, body, message, err := client.Inbound(ctx, profile, chats)
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			fmt.Fprintf(stderr, "bridge 不可达（%v），%d s 后重试\n", err, backoff/1000)
			if !sleepUnlessStopped(ctx, backoff) {
				return 0
			}
			backoff = min(backoff*2, ListenBackoffMaxMS)
			continue
		}
		if status != 200 || body == nil {
			what := "不是 stream 绑定"
			switch status {
			case 409:
				what = "已有监听者"
			case 404:
				what = "没有 stream 绑定"
			}
			fmt.Fprintf(stderr, "%s：%s\n", what, message)
			if status == 409 {
				return 3
			}
			return 2
		}
		upAt := time.Now()
		fmt.Fprintf(stderr, "listen：profile %s，%d 个会话\n", profile, len(chats))
		ended := false
		lines := rex.NewLineSplitter(64 * 1024)
		buf := make([]byte, 32*1024)
		var readErr error
	read:
		for !ended {
			n, err := body.Read(buf)
			for _, line := range lines.Push(buf[:n]) {
				var frame bridge.InboundFrame
				if json.Unmarshal([]byte(line), &frame) != nil {
					continue
				}
				if frame.Type == "end" {
					if frame.Reason != "unbind" {
						fmt.Fprintf(stderr, "listen：%s 的流结束（%s），重连\n", frame.ChatID, frame.Reason)
						break // the connection is closing: the outer loop reconnects
					}
					fmt.Fprintf(stderr, "listen：%s 的绑定已解除\n", frame.ChatID)
					ended = true
					stop()
					break
				}
				fmt.Fprintln(out.stdout, line)
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					break read
				}
				readErr = err
				break read
			}
		}
		body.Close()
		if ended || ctx.Err() != nil {
			return 0
		}
		if readErr != nil {
			fmt.Fprintf(stderr, "listen：连接断开（%v），重连\n", readErr)
		}
		pauseMS, next := ListenPause(backoff, time.Since(upAt).Milliseconds())
		backoff = next
		if pauseMS > 0 {
			fmt.Fprintf(stderr, "listen：%d s 后重连\n", pauseMS/1000)
			if !sleepUnlessStopped(ctx, pauseMS) {
				return 0
			}
		}
	}
	return 0
}

// sleepUnlessStopped waits, unless the signal ends it first: false when it did.
func sleepUnlessStopped(ctx context.Context, ms int64) bool {
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
