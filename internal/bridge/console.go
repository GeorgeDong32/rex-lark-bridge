package bridge

import (
	"context"
	"fmt"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
)

// The dry-run console: a transport that prints what it would have sent, for `rex-lark start --dry-run`.
type Console struct {
	profile string
	print   func(string)
}

func NewConsole(profile string, print func(string)) *Console {
	if print == nil {
		print = func(s string) { fmt.Println(s) }
	}
	return &Console{profile: profile, print: print}
}

func (c *Console) tag() string { return "[dry-run " + c.profile + "]" }

func (c *Console) card(head string, spec lark.CardSpec) {
	c.print("\n" + c.tag() + " " + head + "\n" + SpecToText(spec) + "\n")
}

func (c *Console) withReply(replyTo string) string {
	if replyTo != "" {
		return " (reply to " + replyTo + ")"
	}
	return ""
}

func (c *Console) Start(context.Context) error {
	c.print(c.tag() + " bridge 启动（不连飞书）")
	return nil
}

func (c *Console) Stop() { c.print("[dry-run] bridge 停止") }

func (c *Console) ChatLabel(_ context.Context, chatID string) string { return chatID }

func (c *Console) PostCard(_ context.Context, chatID string, spec lark.CardSpec, replyTo string) error {
	c.card("CARD → chat "+chatID+c.withReply(replyTo), spec)
	return nil
}

func (c *Console) PostText(_ context.Context, chatID, text, replyTo string) error {
	c.print(c.tag() + " TEXT → chat " + chatID + c.withReply(replyTo) + ": " + text)
	return nil
}

func (c *Console) React(_ context.Context, chatID, messageID, emoji string) error {
	c.print(c.tag() + " REACT " + emoji + " on " + messageID + " (" + chatID + ")")
	return nil
}

func (c *Console) RemoveReact(_ context.Context, chatID, messageID, emoji string) error {
	c.print(c.tag() + " UNREACT " + emoji + " on " + messageID + " (" + chatID + ")")
	return nil
}

func (c *Console) OnMessage(func(context.Context, *lark.InboundMessage) error) {}

func (c *Console) BotName(context.Context) (string, error) { return "", nil }

func (c *Console) BotOpenID(context.Context) (string, error) { return "", nil }

var _ Namer = (*Console)(nil)
var _ Transport = (*Console)(nil)
