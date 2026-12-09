package bridge

import (
	"context"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/lark"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// What the bridge needs from a chat platform: implemented by the Lark transport and the dry-run console.

type Transport interface {
	Start(ctx context.Context) error
	Stop()
	// PostCard: card in the group, top-level, or nested under `replyTo` (a message id) when answering a specific message.
	PostCard(ctx context.Context, chatID string, spec lark.CardSpec, replyTo string) error
	// PostText: short reply in the group, nested under `replyTo` when given (command confirmations, failures).
	PostText(ctx context.Context, chatID, text, replyTo string) error
	// React: acknowledgement on a message; RemoveReact takes it off again once the agent has answered.
	React(ctx context.Context, chatID, messageID, emoji string) error
	RemoveReact(ctx context.Context, chatID, messageID, emoji string) error
	// OnMessage takes every message in a group the bot is in (the channel is configured not to require @mentions).
	OnMessage(func(context.Context, *lark.InboundMessage) error)
}

// The rest is optional: a transport without one of these is simply not asked.

type ResourceFetcher interface {
	// FetchResources downloads a message's resources to local files.
	FetchResources(ctx context.Context, messageID string, refs []lark.ResourceRef) []lark.FetchedResource
}

type FilePoster interface {
	// PostFile: `rex-lark reply --file`, an upload posted as an image / file message.
	PostFile(ctx context.Context, chatID, path string, meta *lark.UploadMeta) (lark.UploadMeta, error)
}

type HealthReporter interface {
	Health() lark.TransportHealth
}

type Namer interface {
	// ChatLabel is what to call a chat in agent-facing text: the group's name, or 私聊 for a direct message.
	ChatLabel(ctx context.Context, chatID string) string
	BotName(ctx context.Context) (string, error)
	BotOpenID(ctx context.Context) (string, error)
}

// RexCLI is everything the bridge asks of the `rex` CLI.
type RexCLI interface {
	rex.RexAPI
	rex.EventSource
	ListSessions(ctx context.Context) (rex.SessionList, error)
	ListBlocks(ctx context.Context, sessionID string) (rex.BlockList, error)
}

type Store = db.Store
