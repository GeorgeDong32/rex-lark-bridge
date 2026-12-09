package lark

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The direct transport against a fake Feishu, on the outbound scripts of `fixtures/lark-golden.json`: every call
// the bridge makes, compared request for request with what the Bun version sent, and its result and outcome.
func TestGoldenOutbound(t *testing.T) {
	golden := loadGolden(t)
	var scripts map[string][]struct {
		Name  string `json:"name"`
		Call  []any  `json:"call"`
		Event any    `json:"event"`
	}
	if err := json.Unmarshal(readFixture(t, "lark-golden-inputs.json"), &scripts); err != nil {
		t.Fatal(err)
	}
	const appID = "cli_test"
	for _, script := range []string{"outbound: text, cards, replies", "outbound: reactions, identity, labels, files, downloads"} {
		t.Run(script, func(t *testing.T) {
			fake := startFakeFeishu(t)
			fake.chats["oc_p2p"] = map[string]any{"name": "", "chat_mode": "p2p"}
			fake.chats["oc_err"] = map[string]any{"code": 99991663, "msg": "no permission"}
			note := filepath.Join(t.TempDir(), "note.txt")
			if err := os.WriteFile(note, []byte("file body"), 0o600); err != nil {
				t.Fatal(err)
			}
			inbox := t.TempDir()
			var mu sync.Mutex
			var got []*InboundMessage
			d := NewDirect(Options{AppID: appID, AppSecret: "sec", Domain: fake.domain, UserName: "fake-bot", InboxDir: inbox})
			d.OnMessage(func(_ context.Context, m *InboundMessage) error {
				mu.Lock()
				defer mu.Unlock()
				got = append(got, m)
				return nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := d.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer d.Stop()
			recorded := golden(script)
			cmpRequests(t, script+"/handshake", fake.take(), list(obj(recorded.get("handshake")).get("requests")), appID)
			for _, step := range scripts[script][1:] { // the handshake is compared above
				if step.Event != nil {
					t.Fatalf("%s: an event in an outbound script", step.Name)
				}
				var result any
				var callErr error
				if step.Call != nil {
					result, callErr = invoke(ctx, t, d, step.Call, note)
				}
				want := obj(recorded.get(step.Name))
				cmpRequests(t, script+"/"+step.Name, fake.take(), list(want.get("requests")), appID)
				gotResult, gotOutcome := "undefined", "ok"
				switch {
				case callErr != nil:
					gotResult, gotOutcome = "null", "error"
				case result != nil:
					data, err := json.Marshal(result)
					if err != nil {
						t.Fatal(err)
					}
					gotResult = strings.ReplaceAll(string(data), inbox, "<inbox>")
				}
				wantResult := "null"
				if want.get("result") != nil {
					wantResult = str(want.get("result"))
				}
				if gotResult != wantResult {
					t.Errorf("%s: result\n got %s\nwant %s", step.Name, gotResult, wantResult)
				}
				if gotOutcome != str(want.get("outcome")) {
					t.Errorf("%s: outcome got %q want %q (%v)", step.Name, gotOutcome, str(want.get("outcome")), callErr)
				}
			}
		})
	}
}

// loadGolden reads `fixtures/lark-golden.json` as script → step → what the Bun version observed.
func loadGolden(t *testing.T) func(script string) *Obj {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "test", "fixtures", "lark-golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	root := obj(parsed)
	return func(script string) *Obj { return obj(root.get(script)) }
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "test", "fixtures", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// cmpRequests compares the method, the path, the query and the body of every request, in order. The app id is
// the run's own. The Go SDK's handshake carries an empty `ClientAssertion` field the Bun one did not send.
func cmpRequests(t *testing.T, where string, got []recordedRequest, want []any, appID string) {
	t.Helper()
	gotJSON := make([]string, len(got))
	for i, r := range got {
		s := Stringify(newObj2("method", r.Method, "path", r.Path, "query", r.Query, "body", r.Body))
		gotJSON[i] = strings.ReplaceAll(strings.ReplaceAll(s, appID, "<app id>"), `,"ClientAssertion":""`, "")
	}
	if len(gotJSON) != len(want) {
		t.Errorf("%s: %d requests, the golden has %d\n got %s", where, len(gotJSON), len(want), strings.Join(gotJSON, "\n  "))
		return
	}
	for i, w := range want {
		if gotJSON[i] != Stringify(w) {
			t.Errorf("%s: request %d\n got %s\nwant %s", where, i, gotJSON[i], Stringify(w))
		}
	}
}

func invoke(ctx context.Context, t *testing.T, d *Direct, call []any, note string) (any, error) {
	t.Helper()
	name := str(call[0])
	var args []any
	if len(call) > 1 {
		args = list(call[1])
	}
	at := func(i int) string {
		if i < len(args) {
			return str(args[i])
		}
		return ""
	}
	switch name {
	case "postText":
		return nil, d.PostText(ctx, at(0), at(1), at(2))
	case "postCard":
		var spec CardSpec
		if err := json.Unmarshal([]byte(Stringify(args[1])), &spec); err != nil {
			t.Fatal(err)
		}
		return nil, d.PostCard(ctx, at(0), spec, at(2))
	case "react":
		return nil, d.React(ctx, at(0), at(1), at(2))
	case "removeReact":
		return nil, d.RemoveReact(ctx, at(0), at(1), at(2))
	case "botName":
		return d.BotName(ctx)
	case "botOpenId":
		return d.BotOpenID(ctx)
	case "chatLabel":
		return d.ChatLabel(ctx, at(0)), nil
	case "postFile":
		return d.PostFile(ctx, at(0), note, nil) // the recorded path was the Bun run's own temporary file
	case "fetchResources":
		var refs []ResourceRef
		if err := json.Unmarshal([]byte(Stringify(args[1])), &refs); err != nil {
			t.Fatal(err)
		}
		return d.FetchResources(ctx, at(0), refs), nil
	}
	t.Fatalf("unknown call %q", name)
	return nil, nil
}
