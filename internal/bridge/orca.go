package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const routeOrca = "/v1/orca-route"

type OrcaRoute struct {
	Terminal  string `json:"terminal"`
	Profile   string `json:"profile,omitempty"`
	ChatID    string `json:"chatId,omitempty"`
	Label     string `json:"label,omitempty"`
	MessageID string `json:"messageId,omitempty"`
	Tag       string `json:"tag,omitempty"`
	To        string `json:"to,omitempty"`
	Count     int    `json:"count,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (c *Client) OrcaRoute(ctx context.Context, req OrcaRoute) (OrcaRoute, error) {
	res, err := c.do(ctx, http.MethodPost, routeOrca, mustJSON(req), 3*time.Second)
	if err != nil {
		return OrcaRoute{}, err
	}
	defer res.Body.Close()
	var result OrcaRoute
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&result) != nil {
		return OrcaRoute{}, errors.New("bridge 不支持 Orca 终端路由，请更新并重启 bridge")
	}
	if result.Reason != "" {
		return OrcaRoute{}, errors.New(result.Reason)
	}
	return result, nil
}

func (b *Bridge) orcaRoute(req OrcaRoute) OrcaRoute {
	if req.Terminal == "" || len(req.Terminal) > 256 {
		return OrcaRoute{Reason: "缺少有效的 Orca 终端"}
	}
	r := b.streams
	r.mu.Lock()
	defer r.mu.Unlock()
	if req.ChatID != "" {
		slot := r.slots[streamKey(req.Profile, req.ChatID)]
		if slot == nil || slot.sink == nil {
			return OrcaRoute{Reason: "群监听已断开"}
		}
		slot.sink.orca = OrcaRoute{Terminal: req.Terminal, Profile: req.Profile, ChatID: req.ChatID, Label: req.Label, MessageID: req.MessageID, Tag: req.Tag}
	}
	var routes []OrcaRoute
	for _, s := range r.slots {
		if s.sink == nil || s.sink.orca.Terminal != req.Terminal {
			continue
		}
		rt := s.sink.orca
		if req.To != "" && req.To != rt.ChatID && req.To != rt.Label {
			continue
		}
		routes = append(routes, rt)
	}
	if req.ChatID != "" {
		return OrcaRoute{Count: len(routes)}
	}
	if len(routes) == 0 {
		return OrcaRoute{Reason: "当前 Orca 终端没有匹配的群监听"}
	}
	var selected OrcaRoute
	var latest int64
	for _, rt := range routes {
		m, ok := b.mark(profileKey(rt.Profile, rt.ChatID))
		if !ok || m.messageID != rt.MessageID || b.now()-m.at >= ReplyTargetTTLMS {
			continue
		}
		if m.at > latest {
			selected, latest = rt, m.at
		} else if m.at == latest {
			selected = OrcaRoute{}
		}
	}
	if len(routes) == 1 && selected.ChatID == "" {
		selected = routes[0]
		selected.MessageID = ""
		selected.Tag = ""
	}
	if selected.ChatID == "" || (req.To != "" && len(routes) > 1) {
		return OrcaRoute{Reason: "无法确定唯一来源群，请用 --to 指定群 ID"}
	}
	selected.Count = len(routes)
	return selected
}
