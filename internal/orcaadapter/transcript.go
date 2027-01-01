package orcaadapter

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"
)

type transcriptRecord struct {
	Type    string
	Payload struct {
		Type, Role      string
		Turn            string `json:"turn_id"`
		Answer          string `json:"last_agent_message"`
		Content, Output json.RawMessage
	}
}

func (p pendingReply) codexAnswer(path string) string {
	if p.receipt == "" || p.sender == "" || p.terminal == "" || p.tag == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err = f.Seek(p.offset, io.SeekStart); err != nil {
		return ""
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 2<<20)
	var turn string
	var notified, matched bool
	for scanner.Scan() {
		var r transcriptRecord
		if json.Unmarshal(scanner.Bytes(), &r) != nil {
			return ""
		}
		m := r.Payload
		if r.Type == "event_msg" && m.Type == "task_started" {
			turn, notified, matched = m.Turn, false, false
			continue
		}
		if turn == "" {
			continue
		}
		if r.Type == "response_item" && m.Type == "message" && m.Role == "user" {
			var parts []struct{ Text string }
			if notified || json.Unmarshal(m.Content, &parts) != nil || len(parts) != 1 {
				turn = ""
				continue
			}
			text := parts[0].Text
			if !strings.HasPrefix(text, "You have 1 orchestration message. Run ") || !strings.Contains(text, "orca orchestration check ") || !strings.HasSuffix(strings.TrimRight(text, "` ."), "--terminal "+p.terminal) {
				turn = ""
				continue
			}
			notified = true
		}
		if notified && r.Type == "response_item" && (m.Type == "custom_tool_call_output" || m.Type == "function_call_output") {
			var parts []struct{ Text string }
			if json.Unmarshal(m.Output, &parts) != nil {
				continue
			}
			for _, part := range parts {
				if strings.HasPrefix(part.Text, p.receipt+" question from "+p.sender+"\n") && strings.Count(part.Text, "【rex-lark 飞书投递·") == 1 && strings.Contains(part.Text, "【飞书回复 "+p.tag+"】") {
					matched = true
				}
			}
		}
		if r.Type == "event_msg" && m.Type == "task_complete" {
			if matched && m.Turn == turn {
				answer := strings.TrimSpace(m.Answer)
				if strings.Contains(answer, "【飞书回复") || strings.Contains(answer, "【回复结束】") || strings.Contains(answer, "【不回群】") || strings.Contains(answer, p.tag) {
					return ""
				}
				return answer
			}
			turn = ""
		}
		if r.Type == "event_msg" && m.Type == "turn_aborted" {
			turn = ""
		}
	}
	return ""
}
