package bridge

import (
	"context"
	"errors"
	"regexp"
	"unicode/utf16"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/db"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/jstext"
	"github.com/GeorgeDong32/rex-lark-bridge/internal/rex"
)

// BindTTLMS: how long a bind id waits to be redeemed.
const BindTTLMS = 10 * 60 * 1000

type BindRequest struct {
	Code      string
	Profile   string
	Path      string
	Label     string
	ExpiresAt int64
}

// RequestBind is `rex-lark bind`: mint a one-time code for this tab. The chat that redeems it becomes
// bound to exactly this tab, which is what makes "deliver to the designated tab" unambiguous.
func RequestBind(ctx context.Context, store *Store, term *rex.Terminal, blockID, sessionID, profile string, ttlMS int64, home bool, nowMS int64) (BindRequest, error) {
	if ttlMS <= 0 {
		ttlMS = BindTTLMS
	}
	ws, err := term.Workspace(ctx, blockID, sessionID)
	if err != nil {
		return BindRequest{}, err
	}
	label := ws.Label
	store.PendingBindsPurgeExpired(ctx, nowMS)
	code := NewBindCode(6)
	req := BindRequest{Code: code, Profile: profile, Path: ws.Path, Label: label, ExpiresAt: nowMS + ttlMS}
	if err := store.PendingBindAdd(ctx, db.PendingBind{Code: code, Profile: profile, Mode: "inject", BlockID: &blockID, SessionID: &sessionID, Path: ws.Path, Label: &label, CreatedAt: nowMS, ExpiresAt: req.ExpiresAt}); err != nil {
		return BindRequest{}, err
	}
	if home {
		if err := store.PendingBindSetWantsHome(ctx, code); err != nil {
			return BindRequest{}, err
		}
	}
	return req, nil
}

// StreamLabelMax bounds a stream binding's name.
const StreamLabelMax = 64

var (
	labelControls = regexp.MustCompile(`[\x00-\x1f\x7f]`)
	spaceRun      = regexp.MustCompile(jstext.SpaceRun)
)

// CleanStreamLabel is what a stream binding is called in `rex-lark status`: one line, at most 64 characters.
func CleanStreamLabel(raw string) (string, error) {
	cleaned := jstext.Trim(spaceRun.ReplaceAllString(labelControls.ReplaceAllString(raw, " "), " "))
	units := utf16.Encode([]rune(cleaned))
	if len(units) > StreamLabelMax {
		cleaned = string(utf16.Decode(units[:StreamLabelMax]))
	}
	if cleaned == "" {
		return "", errors.New("stream 绑定需要 --label <名字>（显示在 rex-lark status 里）")
	}
	return cleaned, nil
}

type StreamBindRequest struct {
	Code      string
	Profile   string
	Label     string
	ExpiresAt int64
}

// RequestStreamBind mints a code for a chat that no terminal serves: its messages go to `rex-lark listen`.
func RequestStreamBind(ctx context.Context, store *Store, profile, label string, ttlMS, nowMS int64) (StreamBindRequest, error) {
	if ttlMS <= 0 {
		ttlMS = BindTTLMS
	}
	clean, err := CleanStreamLabel(label)
	if err != nil {
		return StreamBindRequest{}, err
	}
	store.PendingBindsPurgeExpired(ctx, nowMS)
	code := NewBindCode(6)
	expiresAt := nowMS + ttlMS
	if err := store.PendingBindAdd(ctx, db.PendingBind{Code: code, Profile: profile, Mode: "stream", Path: "", Label: &clean, CreatedAt: nowMS, ExpiresAt: expiresAt}); err != nil {
		return StreamBindRequest{}, err
	}
	return StreamBindRequest{Code: code, Profile: profile, Label: clean, ExpiresAt: expiresAt}, nil
}
