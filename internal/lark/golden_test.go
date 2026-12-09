package lark

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

const (
	goldenPath = "../../test/fixtures/lark-golden.json"
	inputsPath = "../../test/fixtures/lark-golden-inputs.json"
)

func loadOrdered(t *testing.T, path string) *Obj {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return obj(v)
}

// eventMessageID finds `message.message_id` in either shape the event comes in.
func eventMessageID(ev *Obj) string {
	msg := obj(ev.get("message"))
	if msg == nil {
		if inner := obj(ev.get("event")); inner != nil {
			msg = obj(inner.get("message"))
		}
	}
	return str(msg.get("message_id"))
}

func TestGoldenInbound(t *testing.T) {
	golden := loadOrdered(t, goldenPath)
	inputs := loadOrdered(t, inputsPath)
	total := 0
	for _, script := range inputs.Keys() {
		steps := list(inputs.get(script))
		bot := str(obj(steps[0]).get("botOpenId"))
		forwards := map[string][]any{}
		records := obj(golden.get(script))
		seen := map[string]bool{}
		t.Run(script, func(t *testing.T) {
			for _, s := range steps[1:] {
				step := obj(s)
				name := str(step.get("name"))
				forwardList := list(step.get("forwards"))
				for _, f := range forwardList {
					pair := list(f)
					forwards[jsString(pair[0])] = list(pair[1])
				}
				ev := step.get("event")
				want := obj(records.get(name)).get("inbound")
				if ev == nil {
					continue
				}
				total++
				var got any = "<none>"
				id := eventMessageID(obj(ev))
				if !seen[id] {
					seen[id] = true
					msg, err := ToInboundMessage(ev, InboundOptions{BotOpenID: bot, FetchSubMessages: func(_ context.Context, messageID string) ([]any, error) {
						return forwards[messageID], nil
					}})
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if msg != nil {
						raw, _ := json.Marshal(msg)
						got, _ = Parse(raw)
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s:\n got %s\nwant %s", name, Stringify(got), Stringify(want))
				}
			}
		})
	}
	if total < 200 {
		t.Fatalf("only %d inbound steps replayed", total)
	}
}

func TestGoldenOutboundContent(t *testing.T) {
	inputs := loadOrdered(t, inputsPath)
	golden := loadOrdered(t, goldenPath)
	type cardSpec struct {
		Title      string   `json:"title"`
		Paragraphs []string `json:"paragraphs"`
		Code       *string  `json:"code"`
		Footer     string   `json:"footer"`
	}
	n := 0
	for _, script := range inputs.Keys() {
		steps := list(inputs.get(script))
		records := obj(golden.get(script))
		for _, s := range steps[1:] {
			step := obj(s)
			call := list(step.get("call"))
			if len(call) == 0 {
				continue
			}
			method := str(call[0])
			args := list(call[1])
			name := str(step.get("name"))
			var content string
			switch method {
			case "postText":
				content = PostMessageContent(str(args[1]))
			case "postCard":
				raw, _ := stringify(args[1])
				var spec cardSpec
				if err := json.Unmarshal(raw, &spec); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				content = CardMessage(CardSpec(spec)).Content
			default:
				continue
			}
			// The wire body of the step's one message request carries the content, as the Bun version wrote it.
			var wire string
			for _, r := range list(obj(records.get(name)).get("requests")) {
				body := obj(obj(r).get("body"))
				if c := str(body.get("content")); c != "" {
					wire = c
				}
			}
			if wire == "" {
				continue // refused before the wire (an unknown chat, for one)
			}
			n++
			if content != wire {
				t.Errorf("%s:\n got %s\nwant %s", name, content, wire)
			}
		}
	}
	if n < 12 {
		t.Fatalf("only %d outbound contents replayed", n)
	}
}
