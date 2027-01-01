// Package orcaadapter delivers rex-lark stream messages into Orca terminal agents.
package orcaadapter

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/bridge"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/config"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

const Usage = `rex-lark-orca — rex-lark stream ↔ Orca terminal agent adapter

  rex-lark-orca --chat <chat_id> (--terminal <term_handle> | --worktree-path <path> [--pane-key <tab:leaf>]) [选项]

选项：
  --profile <名字>          rex-lark profile（默认 rex）
  --terminal <handle>       Orca 终端 handle 或 orca_session_id:<id>
  --transport <方式>        terminal（默认：像用户输入一样打进终端）或 orchestration（Orca inbox/mail）
  --from <handle>           固定发件终端。默认使用未运行 agent 的全局浮动终端，缺失时在目标工作区自动创建并复用专用终端
  --worktree-path <path>    按 worktree 动态查找 Orca agent 终端（handle 失效后也能恢复）
  --pane-key <tab:leaf>     在 worktree 中精确匹配 pane（推荐）
  --agent <devin|codex|…>   动态查找时要求 agentIdentity（默认 devin）
  --subject <文字>          发到 Orca 的邮件主题（默认 飞书用户消息）
  --chat-label <文字>       注入 Orca 时显示的飞书群名（默认 chat_id）
  --orca <路径>             orca CLI（默认 orca，或 ORCA_CLI_COMMAND）
  --rex-lark <路径>         rex-lark CLI（默认 rex-lark）
  --codex-transcript <路径>  允许用同轮唯一群提问的 Codex 最终回答补回，需配合 --auto-reply
  --auto-reply              按会话读取带回执码的最终答复，自动引用原群消息（需新版 bridge）
  --dry-run                 只打印将要投递的内容，不写 Orca
`

type StreamResource struct {
	Type     string `json:"type"`
	FileKey  string `json:"fileKey"`
	FileName string `json:"fileName,omitempty"`
	Path     string `json:"path,omitempty"`
	Error    string `json:"error,omitempty"`
}

type Frame struct {
	Type       string           `json:"type"`
	ChatID     string           `json:"chatId"`
	Profile    string           `json:"profile"`
	Buffered   int              `json:"buffered"`
	MessageID  string           `json:"messageId"`
	ReplyTo    string           `json:"replyTo,omitempty"`
	Text       string           `json:"text"`
	AuthorName string           `json:"authorName"`
	Resources  []StreamResource `json:"resources"`
	At         int64            `json:"at"`
	Reason     string           `json:"reason"`
}

type Options struct {
	Transcript   string
	Chat         string
	Transport    string
	Profile      string
	Terminal     string
	From         string
	WorktreePath string
	PaneKey      string
	Agent        string
	Subject      string
	ChatLabel    string
	Orca         string
	RexLark      string
	DryRun       bool
	AutoReply    bool
}

type FormatOptions struct {
	SameTurn  bool
	ReplyTag  string
	Chat      string
	ChatLabel string
	RexLark   string
	Transport string
}

type MatchOptions struct {
	WorktreePath string
	PaneKey      string
	Agent        string
}

type OrcaTerminal struct {
	Handle          string `json:"handle"`
	WorktreeID      string `json:"worktreeId"`
	WorktreePath    string `json:"worktreePath"`
	TabID           string `json:"tabId"`
	LeafID          string `json:"leafId"`
	Connected       *bool  `json:"connected"`
	Writable        *bool  `json:"writable"`
	Orphaned        *bool  `json:"orphaned"`
	RecordedPaneKey string `json:"recordedPaneKey"`
	AgentIdentity   string `json:"agentIdentity"`
	Title           string `json:"title"`
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[%s] %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
}

func flag(args []string, name string) string {
	for i, arg := range args {
		if arg == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func ParseArgs(args []string) (Options, bool) {
	chat := flag(args, "--chat")
	if chat == "" {
		return Options{}, false
	}
	transport := flag(args, "--transport")
	if transport == "" {
		transport = "terminal"
	}
	profile := flag(args, "--profile")
	if profile == "" {
		profile = "rex"
	}
	agent := flag(args, "--agent")
	if agent == "" && !strings.HasPrefix(flag(args, "--terminal"), "orca_session_id:") {
		agent = "devin"
	}
	subject := flag(args, "--subject")
	if subject == "" {
		subject = "飞书用户消息"
	}
	orca := flag(args, "--orca")
	if orca == "" {
		orca = os.Getenv("ORCA_CLI_COMMAND")
	}
	if orca == "" {
		orca = "orca"
	}
	rexLark := flag(args, "--rex-lark")
	if rexLark == "" {
		rexLark = "rex-lark"
	}
	return Options{
		Transcript:   flag(args, "--codex-transcript"),
		Chat:         chat,
		Transport:    transport,
		Profile:      profile,
		Terminal:     flag(args, "--terminal"),
		From:         flag(args, "--from"),
		WorktreePath: flag(args, "--worktree-path"),
		PaneKey:      flag(args, "--pane-key"),
		Agent:        agent,
		Subject:      subject,
		ChatLabel:    flag(args, "--chat-label"),
		Orca:         orca,
		RexLark:      rexLark,
		AutoReply:    slicesContains(args, "--auto-reply"),
		DryRun:       slicesContains(args, "--dry-run"),
	}, true
}

func slicesContains(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func FormatOrcaBody(frame Frame, opts FormatOptions) string {
	label := opts.ChatLabel
	if label == "" {
		label = opts.Chat
	}
	author := ""
	if frame.AuthorName != "" {
		author = frame.AuthorName + "："
	}
	lines := []string{fmt.Sprintf("【rex-lark 飞书投递·%s】%s%s", label, author, frame.Text)}
	if len(frame.Resources) > 0 {
		lines = append(lines, "", "附件：")
		for i, resource := range frame.Resources {
			name := resource.FileName
			if name == "" {
				name = resource.FileKey
			}
			if resource.Path != "" {
				lines = append(lines, fmt.Sprintf("- 附件 %d：%s → %s", i+1, name, resource.Path))
			} else {
				errText := resource.Error
				if errText == "" {
					errText = "未知"
				}
				lines = append(lines, fmt.Sprintf("- 附件 %d：%s（下载失败：%s）", i+1, name, errText))
			}
		}
	}
	rexLark := opts.RexLark
	if rexLark == "" {
		rexLark = "rex-lark"
	}
	command := fmt.Sprintf(`%s reply "<回答>" --chat %s`, rexLark, opts.Chat)
	if frame.Profile != "" && frame.Profile != "rex" {
		command += " --profile " + frame.Profile
	}
	if opts.Transport == "terminal" {
		prefix := "【rex-lark 飞书投递】"
		if opts.ChatLabel != "" {
			prefix = "【rex-lark 飞书投递·" + opts.ChatLabel + "】"
		}
		lines[0] = prefix + "（默认用 rex-lark reply 回复）" + author + frame.Text
		return strings.Join(strings.Fields(rex.StripControlChars(strings.Join(lines, " "))), " ")
	}
	footer := []string{
		"这是从飞书群转发来的用户消息。需要让飞书用户看到的回答时，必须在终端实际执行下面这条命令（把 <回答> 替换成回答正文；不要只把命令写在文字回复里）：",
		command,
	}
	if opts.Transport == "orchestration" {
		footer = []string{
			"这是从飞书群转发来的用户消息，不是普通的 Orca 内部任务邮件。需要让飞书用户看到的回答时，必须在终端实际执行下面这条命令（把 <回答> 替换成回答正文；不要只把命令写在文字回复里）：",
			command,
			"不要用 orca orchestration reply 回复这条传输邮件；那只是 adapter 的投递通道，飞书用户看不到。",
		}
	}
	if opts.ReplyTag != "" {
		footer = []string{"这是飞书群提问。最终答案请直接按下面三行格式输出，保留首尾两行，只替换中间的正文。适配器只把标记内的答案发回原群。请勿另行发送。不要包含内部记录、隐私或密钥。",
			"【飞书回复 " + opts.ReplyTag + "】", "在这里写给群成员的答复", "【回复结束】"}
	}
	if opts.SameTurn && opts.ReplyTag != "" {
		footer[0] = "本轮最终答复会自动发送到原飞书群。请仅写给群成员看的内容，不要包含内部记录、隐私或密钥。不要另行发送。无需回群时最终只写【不回群】。正常答复请用以下格式，首尾标记独占一行。"
	}
	lines = append(lines, "", "——")
	lines = append(lines, footer...)
	return strings.Join(lines, "\n")
}

func truthOrMissing(v *bool) bool { return v == nil || *v }

func inScope(term OrcaTerminal, opts MatchOptions) bool {
	if opts.WorktreePath != "" && term.WorktreePath != opts.WorktreePath {
		return false
	}
	if opts.Agent != "" && term.AgentIdentity != opts.Agent {
		return false
	}
	return true
}

func usable(term OrcaTerminal) bool {
	return truthOrMissing(term.Connected) && truthOrMissing(term.Writable)
}

func orphaned(term OrcaTerminal) bool {
	return term.Orphaned != nil && *term.Orphaned
}

func MatchSenderTerminal(terminals []OrcaTerminal) *OrcaTerminal {
	for i := range terminals {
		term := &terminals[i]
		if term.WorktreeID == "global-floating-terminal" && term.AgentIdentity == "" && usable(*term) && !orphaned(*term) {
			return term
		}
	}
	return nil
}

func MatchOrcaTerminal(terminals []OrcaTerminal, opts MatchOptions) *OrcaTerminal {
	if opts.PaneKey != "" {
		parts := strings.SplitN(opts.PaneKey, ":", 2)
		if len(parts) == 2 {
			for i := range terminals {
				term := &terminals[i]
				if usable(*term) && !orphaned(*term) && inScope(*term, opts) && term.TabID == parts[0] && term.LeafID == parts[1] {
					return term
				}
			}
		}
		for i := range terminals {
			term := &terminals[i]
			if usable(*term) && inScope(*term, opts) && term.RecordedPaneKey == opts.PaneKey {
				return term
			}
		}
	}
	for i := range terminals {
		term := &terminals[i]
		if usable(*term) && !orphaned(*term) && inScope(*term, opts) {
			return term
		}
	}
	return nil
}

type commandResult struct {
	code   int
	out    string
	err    string
	runErr error
}

func runCommand(ctx context.Context, argv ...string) commandResult {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		code = 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
			if code < 0 {
				code = 1
			}
		}
	}
	return commandResult{code: code, out: stdout.String(), err: stderr.String(), runErr: err}
}

func commandError(res commandResult, fallback string) error {
	msg := strings.TrimSpace(res.err)
	if msg == "" {
		msg = strings.TrimSpace(res.out)
	}
	if msg == "" && res.runErr != nil {
		msg = res.runErr.Error()
	}
	if msg == "" {
		msg = fallback
	}
	return errors.New(msg)
}

func listTerminals(ctx context.Context, orca string) ([]OrcaTerminal, error) {
	res := runCommand(ctx, orca, "terminal", "list", "--include-visual-layouts", "--json")
	if res.code != 0 {
		return nil, fmt.Errorf("orca terminal list 失败：%w", commandError(res, "退出非零"))
	}
	var parsed struct {
		Result struct {
			Terminals []OrcaTerminal `json:"terminals"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(res.out), &parsed); err != nil {
		return nil, fmt.Errorf("orca terminal list JSON 解析失败：%w", err)
	}
	return parsed.Result.Terminals, nil
}

func resolveTerminal(ctx context.Context, opts Options, cache *string) (string, error) {
	if opts.WorktreePath == "" && opts.PaneKey == "" {
		if strings.HasPrefix(opts.Terminal, "orca_session_id:") {
			return sessionRecipient(ctx, opts)
		}
		if opts.Terminal != "" {
			return opts.Terminal, nil
		}
		return "", errors.New("需要 --terminal，或 --worktree-path/--pane-key 用于动态解析")
	}
	terminals, err := listTerminals(ctx, opts.Orca)
	if err != nil {
		return "", err
	}
	terminal := MatchOrcaTerminal(terminals, MatchOptions{WorktreePath: opts.WorktreePath, PaneKey: opts.PaneKey, Agent: opts.Agent})
	if terminal == nil {
		return "", fmt.Errorf("找不到在线可写的 Orca agent 终端（worktree=%s，pane=%s）", valueOrDash(opts.WorktreePath), valueOrDash(opts.PaneKey))
	}
	if *cache != "" && *cache != terminal.Handle {
		logf("Orca terminal handle 已更新：%s → %s", *cache, terminal.Handle)
	}
	*cache = terminal.Handle
	return terminal.Handle, nil
}

func valueOrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func resolveSenderTerminal(ctx context.Context, opts Options) (string, error) {
	if opts.From != "" {
		return opts.From, nil
	}
	terminals, err := listTerminals(ctx, opts.Orca)
	if err != nil {
		return "", err
	}
	if sender := MatchSenderTerminal(terminals); sender != nil {
		return sender.Handle, nil
	}
	var worktree string
	for _, term := range terminals {
		if term.Handle == opts.Terminal {
			worktree = term.WorktreeID
			break
		}
	}
	if worktree == "" {
		return "", errors.New("无法确定 Orca 目标终端所在的工作区，请用 --from 指定专用发件终端")
	}
	const title = "rex-lark sender"
	for _, term := range terminals {
		if term.WorktreeID == worktree && term.Title == title && term.Handle != opts.Terminal && term.Handle != "" &&
			term.AgentIdentity == "" && usable(term) && !orphaned(term) {
			return term.Handle, nil
		}
	}
	if opts.DryRun {
		return "", nil
	}
	res := runCommand(ctx, opts.Orca, "terminal", "create", "--worktree", "id:"+worktree, "--title", title, "--keep-open", "--json")
	if res.code != 0 {
		return "", commandError(res, "创建 Orca 发件终端失败")
	}
	var created struct {
		Result struct{ Terminal OrcaTerminal }
	}
	if err := json.Unmarshal([]byte(res.out), &created); err != nil {
		return "", fmt.Errorf("解析 Orca 发件终端失败：%w", err)
	}
	term := created.Result.Terminal
	if term.Handle == "" || term.Handle == opts.Terminal || term.AgentIdentity != "" || !usable(term) || orphaned(term) {
		return "", errors.New("新建的 Orca 发件终端不可用")
	}
	return term.Handle, nil
}

func sessionRecipient(ctx context.Context, opts Options) (string, error) {
	res := runCommand(ctx, opts.Orca, "agent", "show", opts.Terminal, "--json")
	if res.code != 0 {
		return "", commandError(res, "查询 Orca 会话失败")
	}
	var info struct {
		Result struct {
			Kind   string
			Places []struct{ TerminalHandle, Agent, HostID string }
		}
	}
	if err := json.Unmarshal([]byte(res.out), &info); err != nil {
		return "", fmt.Errorf("解析 Orca 会话失败：%w", err)
	}
	if info.Result.Kind == "chat" && opts.Transport == "orchestration" {
		return opts.Terminal, nil
	}
	if places := info.Result.Places; len(places) == 1 && places[0].TerminalHandle != "" {
		place := places[0]
		if opts.Transport == "terminal" {
			if info.Result.Kind != "terminal" || place.HostID != "local" || place.Agent == "" || (opts.Agent != "" && opts.Agent != place.Agent) {
				return "", errors.New("目标会话与指定的本机 agent 不匹配")
			}
			res := runCommand(ctx, opts.Orca, "terminal", "show", "--terminal", place.TerminalHandle, "--json")
			var live struct {
				Result struct{ Terminal OrcaTerminal }
			}
			if res.code != 0 || json.Unmarshal([]byte(res.out), &live) != nil {
				return "", errors.New("无法核实 Orca 终端状态")
			}
			t := live.Result.Terminal
			if t.Handle != place.TerminalHandle || t.AgentIdentity != place.Agent || t.Connected == nil || t.Writable == nil || !usable(t) || t.Orphaned == nil || orphaned(t) {
				return "", errors.New("目标终端已断开或 agent 身份已变化，已停止输入")
			}
		}
		return place.TerminalHandle, nil
	}
	return "", errors.New("无法确定 Orca 会话对应的唯一终端")
}

var errInputAccepted = errors.New("输入已接受，尚未确认开始处理")

func sendToOrca(ctx context.Context, opts Options, terminal, sender, body string, stdout io.Writer, pending *pendingReply) error {
	if opts.DryRun {
		payload := struct {
			Transport string `json:"transport"`
			Terminal  string `json:"terminal"`
			Sender    string `json:"sender,omitempty"`
			Subject   string `json:"subject"`
			Body      string `json:"body"`
		}{Transport: opts.Transport, Terminal: terminal, Sender: sender, Subject: opts.Subject, Body: body}
		data, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(data))
		return err
	}
	if opts.Transport == "terminal" {
		res := runCommand(ctx, opts.Orca, "terminal", "send", "--terminal", terminal, "--text", body, "--enter", "--wait-submit", "10", "--json")
		if res.code != 0 {
			return errors.New("Orca 未确认终端输入，已停止重试，请检查目标终端")
		}
		var receipt struct {
			OK     bool
			Result struct {
				Send struct {
					Accepted bool
					Prompt   struct{ Stages []string }
				}
			}
		}
		if json.Unmarshal([]byte(res.out), &receipt) != nil || !receipt.OK || !receipt.Result.Send.Accepted {
			return errors.New("无法确认终端是否接受输入，已停止重试")
		}
		if !slicesContains(receipt.Result.Send.Prompt.Stages, "turn_started") {
			return errInputAccepted
		}
		return nil
	}
	if sender == "" {
		return errors.New("orchestration transport 需要 sender")
	}
	file, err := os.CreateTemp("", "rex-lark-orca-*.txt")
	if err != nil {
		return err
	}
	path := file.Name()
	defer os.Remove(path)
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.WriteString(body); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if opts.Transcript != "" {
		pending.offset = -1
		if info, err := os.Stat(opts.Transcript); err == nil && info.Mode().IsRegular() {
			pending.offset = info.Size()
		}
	}
	res := runCommand(ctx, opts.Orca, "orchestration", "send", "--to", terminal, "--from", sender, "--subject", opts.Subject, "--body-file", path, "--type", "question", "--json")
	if res.code != 0 {
		return commandError(res, fmt.Sprintf("orca orchestration send 退出 %d", res.code))
	}
	if opts.Transcript != "" {
		var receipt struct{ Result struct{ MessageID string } }
		if json.Unmarshal([]byte(res.out), &receipt) == nil {
			pending.receipt = receipt.Result.MessageID
			pending.sender = sender
			pending.terminal = terminal
		}
	}
	return nil
}

func notifyError(ctx context.Context, opts Options, text string) {
	res := runCommand(ctx, opts.RexLark, "notify", text, "--chat", opts.Chat, "--profile", opts.Profile)
	if res.code != 0 {
		logf("投递失败通知也没有发出：%s", commandError(res, "退出非零"))
	}
}

func pipeLines(reader io.Reader, fn func(string)) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		fn(line)
	}
	return scanner.Err()
}

type adapter struct {
	opts            Options
	stdout          io.Writer
	terminalCache   string
	replies         chan pendingReply
	lastErrorNotify time.Time
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (a *adapter) register(ctx context.Context, terminal, message, tag string) (string, error) {
	if a.opts.DryRun {
		return "", nil
	}
	route, err := bridge.NewClient(config.SockPath(), 0).OrcaRoute(ctx, bridge.OrcaRoute{Terminal: terminal, ChatID: a.opts.Chat, Profile: a.opts.Profile, Label: a.opts.ChatLabel, MessageID: message, Tag: tag})
	if err != nil {
		return "", err
	}
	if route.Count <= 1 {
		return "", nil
	}
	if a.opts.ChatLabel == "" {
		return "未命名群", nil
	}
	return a.opts.ChatLabel, nil
}

func (a *adapter) handleFrame(ctx context.Context, line string) {
	var frame Frame
	if err := json.Unmarshal([]byte(line), &frame); err != nil {
		return
	}
	switch frame.Type {
	case "hello":
		if a.opts.Transport == "terminal" && !a.opts.DryRun {
			terminal, err := resolveTerminal(ctx, a.opts, &a.terminalCache)
			if err == nil {
				_, err = a.register(ctx, terminal, "", "")
			}
			if err != nil {
				logf("未登记 Orca 终端，收到消息时重试：%v", err)
			}
		}
		logf("stream 已连接 %s/%s，补发 %d 条", frame.Profile, frame.ChatID, frame.Buffered)
		return
	case "end":
		logf("stream 结束 %s：%s", frame.ChatID, frame.Reason)
		return
	case "message":
	default:
		return
	}
	tag := ""
	if a.opts.AutoReply && !a.opts.DryRun {
		if frame.MessageID == "" || frame.ChatID != a.opts.Chat || frame.Profile != a.opts.Profile {
			logf("忽略来源不匹配的消息")
			return
		}
		tag = rand.Text()
	}
	format := FormatOptions{SameTurn: a.opts.Transcript != "", ReplyTag: tag, Chat: a.opts.Chat, ChatLabel: a.opts.ChatLabel, RexLark: a.opts.RexLark, Transport: a.opts.Transport}
	pending := pendingReply{tag: tag, id: frame.MessageID, expires: time.Now().Add(30 * time.Minute)}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		terminal, err := resolveTerminal(ctx, a.opts, &a.terminalCache)
		if err == nil {
			sender := ""
			if a.opts.Transport == "orchestration" {
				opts := a.opts
				opts.Terminal = terminal
				sender, err = resolveSenderTerminal(ctx, opts)
			} else {
				format.ChatLabel, err = a.register(ctx, terminal, frame.MessageID, tag)
			}
			if err == nil {
				err = sendToOrca(ctx, a.opts, terminal, sender, FormatOrcaBody(frame, format), a.stdout, &pending)
				if err != nil && a.opts.Transport == "terminal" && !errors.Is(err, errInputAccepted) {
					lastErr = err
					break
				}
			}
			if err == nil || errors.Is(err, errInputAccepted) {
				if a.opts.DryRun {
					return
				}
				if tag != "" {
					select {
					case a.replies <- pending:
					case <-ctx.Done():
						return
					}
				}
				if errors.Is(err, errInputAccepted) {
					logf("%s（%s，%s），不会重复输入", err, terminal, frame.MessageID)
				} else if sender != "" {
					logf("飞书消息已投递 → %s（%s，sender %s，%s）", terminal, a.opts.Transport, sender, frame.MessageID)
				} else {
					logf("飞书消息已投递 → %s（%s，%s）", terminal, a.opts.Transport, frame.MessageID)
				}
				return
			}
		}
		lastErr = err
		if attempt < 3 && !sleepContext(ctx, time.Duration(attempt)*2*time.Second) {
			return
		}
	}
	reason := "未知错误"
	if lastErr != nil {
		reason = lastErr.Error()
	}
	logf("投递 Orca 失败：%s", reason)
	if time.Since(a.lastErrorNotify) > time.Minute && !a.opts.DryRun {
		a.lastErrorNotify = time.Now()
		label := a.opts.ChatLabel
		if label == "" {
			label = a.opts.Chat
		}
		notifyError(ctx, a.opts, fmt.Sprintf("%s adapter 投递失败：%s", label, truncateRunes(reason, 300)))
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			return code
		}
	}
	return 1
}

func runAdapter(ctx context.Context, opts Options, stdout io.Writer) int {
	a := &adapter{opts: opts, stdout: stdout}
	if opts.AutoReply && !opts.DryRun {
		watchCtx, cancel := context.WithCancel(ctx)
		a.replies = make(chan pendingReply, 50)
		done := make(chan struct{})
		go func() { defer close(done); a.watchReplies(watchCtx) }()
		defer func() { cancel(); <-done }()
	}
	backoff := time.Second
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, opts.RexLark, "listen", "--chat", opts.Chat, "--profile", opts.Profile)
		outPipe, err := cmd.StdoutPipe()
		if err != nil {
			logf("rex-lark listen stdout 创建失败：%v", err)
			if !sleepContext(ctx, backoff) {
				return 143
			}
			continue
		}
		errPipe, err := cmd.StderrPipe()
		if err != nil {
			logf("rex-lark listen stderr 创建失败：%v", err)
			if !sleepContext(ctx, backoff) {
				return 143
			}
			continue
		}
		if err := cmd.Start(); err != nil {
			logf("rex-lark listen 启动失败：%v", err)
			if !sleepContext(ctx, backoff) {
				return 143
			}
			backoff = minDuration(backoff*2, 30*time.Second)
			continue
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := pipeLines(outPipe, func(line string) { a.handleFrame(ctx, line) }); err != nil && ctx.Err() == nil {
				logf("listen stdout 读取失败：%v", err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := pipeLines(errPipe, func(line string) { logf("listen: %s", line) }); err != nil && ctx.Err() == nil {
				logf("listen stderr 读取失败：%v", err)
			}
		}()
		wg.Wait()
		waitErr := cmd.Wait()
		if ctx.Err() != nil {
			return 143
		}
		code := exitCode(waitErr)
		if code == 0 || code == 2 || code == 3 {
			return code
		}
		logf("rex-lark listen 意外退出 %d，%ds 后重启", code, int(backoff/time.Second))
		if !sleepContext(ctx, backoff) {
			return 143
		}
		backoff = minDuration(backoff*2, 30*time.Second)
	}
	return 143
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func Main(args []string, stdout, stderr io.Writer) int {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			fmt.Fprint(stdout, Usage)
			return 0
		}
	}
	opts, ok := ParseArgs(args)
	fixedSession := strings.HasPrefix(opts.Terminal, "orca_session_id:") && opts.WorktreePath == "" && opts.PaneKey == ""
	invalidReply := opts.AutoReply && !fixedSession || opts.Transcript != "" && (!opts.AutoReply || opts.Transport != "orchestration")
	if !ok || invalidReply || (opts.Terminal == "" && opts.WorktreePath == "" && opts.PaneKey == "") || (opts.Transport != "terminal" && opts.Transport != "orchestration") {
		fmt.Fprint(stderr, Usage)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runAdapter(ctx, opts, stdout)
}
