package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// The CLI's side of the bridge's Unix socket: `rex-lark status / reply / notify / monitor` run in another
// process (often inside an agent's tab) and hand the work to the running bridge.

type Client struct {
	sockPath string
	timeout  time.Duration
}

func NewClient(sockPath string, timeout time.Duration) *Client {
	return &Client{sockPath: sockPath, timeout: timeout}
}

func (c *Client) do(ctx context.Context, method, route string, body []byte, timeout time.Duration) (*http.Response, error) {
	dialer := net.Dialer{Timeout: timeout}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", c.sockPath)
		},
		DisableKeepAlives: true,
	}
	client := &http.Client{Transport: transport}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://rex-lark"+route, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	res, err := client.Do(req)
	transport.CloseIdleConnections()
	return res, err
}

// Status answers nil when nothing on the socket is a bridge (the bridge is not running).
func (c *Client) Status(ctx context.Context) (*StatusResponse, error) {
	out, _ := c.probeStatus(ctx)
	return out, nil
}

// probeStatus is Status with the reason nobody answered kept, for whoever has to tell a dead socket from a stuck bridge.
func (c *Client) probeStatus(ctx context.Context) (*StatusResponse, error) {
	res, err := c.do(ctx, http.MethodGet, RouteStatus, nil, c.timeout)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, nil
	}
	var out StatusResponse
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil || !out.OK {
		return nil, nil
	}
	return &out, nil
}

// Send returns an error when nothing answers; a refusal from the bridge comes back as `ok: false`.
func (c *Client) Send(ctx context.Context, req SendRequest) (SendResponse, error) {
	res, err := c.do(ctx, http.MethodPost, RouteSend, mustJSON(req), 0)
	if err != nil {
		return SendResponse{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode == http.StatusOK {
		var out SendResponse
		if err := json.Unmarshal(raw, &out); err == nil {
			return out, nil
		}
	}
	reason := trimSpace(string(raw))
	var out SendResponse
	if json.Unmarshal(raw, &out) == nil && !out.OK {
		return out, nil
	}
	if reason == "" {
		reason = "bridge 回了 " + strconv.Itoa(res.StatusCode)
	}
	return SendResponse{Reason: reason}, nil
}

type MonitorOutcome struct {
	Reached   bool
	Broadcast *MonitorBroadcast
}

// Monitor: `reached` is false when nothing answers or the call failed; the broadcast may take a while (one
// injection per terminal).
func (c *Client) Monitor(ctx context.Context, on bool) MonitorOutcome {
	res, err := c.do(ctx, http.MethodPost, RouteMonitor, mustJSON(map[string]bool{"on": on}), 120*time.Second)
	if err != nil {
		return MonitorOutcome{}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return MonitorOutcome{}
	}
	raw, _ := io.ReadAll(res.Body)
	var b MonitorBroadcast
	if json.Unmarshal(raw, &b) == nil && (b.Delivered != nil || b.Skipped != nil) {
		return MonitorOutcome{Reached: true, Broadcast: &b}
	}
	return MonitorOutcome{Reached: true}
}

// Inbound is `rex-lark listen`: a refusal comes back as a status with its message and a nil body. An
// error means nothing answers.
func (c *Client) Inbound(ctx context.Context, profile string, chats []string) (status int, body io.ReadCloser, message string, err error) {
	q := "?profile=" + url.QueryEscape(profile)
	for _, chat := range chats {
		q += "&chat=" + url.QueryEscape(chat)
	}
	res, err := c.do(ctx, http.MethodGet, RouteInbound+q, nil, 0)
	if err != nil {
		return 0, nil, "", err
	}
	if res.StatusCode != http.StatusOK {
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, nil, trimSpace(string(raw)), nil
	}
	return res.StatusCode, res.Body, "", nil
}

// Unbind is `rex-lark bindings rm` with the bridge up: the chat's `unbind` without the chat reply.
func (c *Client) Unbind(ctx context.Context, profile, chatID string) SendResponse {
	res, err := c.do(ctx, http.MethodPost, RouteUnbind, mustJSON(map[string]string{"profile": profile, "chatId": chatID}), 10*time.Second)
	if err != nil {
		return SendResponse{Reason: "bridge 没有应答"}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return SendResponse{Reason: "bridge 没有应答"}
	}
	var out SendResponse
	if json.NewDecoder(res.Body).Decode(&out) != nil {
		return SendResponse{Reason: "bridge 没有应答"}
	}
	return out
}

// BridgeIsRunning fails here, before a second Feishu connection is opened; `StartLocalServer` is the
// authority on the socket itself.
func BridgeIsRunning(ctx context.Context, sockPath string) bool {
	s, _ := NewClient(sockPath, 1500*time.Millisecond).Status(ctx)
	return s != nil
}

func trimSpace(s string) string { return JSTrim(s) }
