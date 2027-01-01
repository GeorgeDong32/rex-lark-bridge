package orcaadapter

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
)

type pendingReply struct {
	tag, id                   string
	receipt, terminal, sender string
	offset                    int64
	expires                   time.Time
}

type history struct {
	Result struct {
		OrcaSessionID string
		State         string
		Entries       []struct{ Kind, Role, Text string }
	}
}

func (h history) answer(session, tag string) string {
	if h.Result.OrcaSessionID != strings.TrimPrefix(session, "orca_session_id:") || h.Result.State != "done" || tag == "" {
		return ""
	}
	start := "【飞书回复 " + tag + "】\n"
	const end = "\n【回复结束】"
	for i := len(h.Result.Entries) - 1; i >= 0; i-- {
		e := h.Result.Entries[i]
		if e.Kind != "message" || e.Role != "assistant" {
			continue
		}
		text := strings.TrimSpace(strings.ReplaceAll(e.Text, "\r\n", "\n"))
		body, ok := strings.CutPrefix(text, start)
		if !ok {
			continue
		}
		body, ok = strings.CutSuffix(body, end)
		if !ok || strings.Contains(body, "【飞书回复 ") || strings.Contains(body, "【回复结束】") {
			return ""
		}
		return strings.TrimSpace(body)
	}
	return ""
}

func (a *adapter) collectReplies(ctx context.Context, pending []pendingReply) []pendingReply {
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res := runCommand(readCtx, a.opts.Orca, "agent", "read", a.opts.Terminal, "--limit", "50", "--json")
	var h history
	if res.code != 0 || json.Unmarshal([]byte(res.out), &h) != nil {
		logf("读取 Orca 会话失败，稍后重试")
		return pending
	}
	remaining := pending[:0]
	for _, p := range pending {
		answer := h.answer(a.opts.Terminal, p.tag)
		if answer == "" && a.opts.Transcript != "" && p.offset >= 0 && h.Result.State == "done" && h.Result.OrcaSessionID == strings.TrimPrefix(a.opts.Terminal, "orca_session_id:") {
			answer = p.codexAnswer(a.opts.Transcript)
		}
		if answer == "" {
			remaining = append(remaining, p)
			continue
		}
		sendCtx, stop := context.WithTimeout(ctx, 30*time.Second)
		resp, err := bridge.NewClient(config.SockPath(), 0).Send(sendCtx, bridge.SendRequest{
			Kind: "reply", Profile: a.opts.Profile, ChatID: a.opts.Chat, PendingID: p.id, Text: answer,
		})
		stop()
		if err != nil {
			logf("自动回复结果未知，避免重复发送（%s）：%v", p.id, err)
		} else if !resp.OK {
			logf("未自动回复（%s）：%s", p.id, resp.Reason)
		} else {
			logf("已自动回复原消息（%s）", p.id)
		}
	}
	return remaining
}

func (a *adapter) watchReplies(ctx context.Context) {
	var pending []pendingReply
	var tick <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-a.replies:
			if len(pending) >= bridge.StreamBufferMax {
				logf("待回复队列已满，放弃最早记录（%s）", pending[0].id)
				pending = pending[1:]
			}
			pending = append(pending, p)
		case now := <-tick:
			tick = nil
			for len(pending) > 0 && !now.Before(pending[0].expires) {
				logf("未收到带标记的最终答复（%s）", pending[0].id)
				pending = pending[1:]
			}
			if len(pending) > 0 {
				pending = a.collectReplies(ctx, pending)
			}
		}
		if len(pending) > 0 && tick == nil {
			tick = time.After(5 * time.Second)
		}
	}
}
