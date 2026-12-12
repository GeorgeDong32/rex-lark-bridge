package bridge

import (
	"context"
	"strconv"
	"time"
)

type Channel struct {
	ChatID string
	// The group's name, or 私聊 for a direct message.
	Label   string
	Home    bool
	BoundAt int64
}

// A label lookup never holds up a message: past the cap the chat id stands in.
const LabelTimeoutMS = 3000

// WithinMS: the first of the lookup or the wait. The lookup goes on in its own goroutine until it returns
// (the REST adapter bounds it), so a fast answer never keeps anything waiting for the timer.
func WithinMS(ctx context.Context, lookup func(context.Context) string, ms int64, fallback string) string {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
	defer cancel()
	type answer struct{ label string }
	done := make(chan answer, 1)
	go func() {
		done <- answer{lookup(ctx)}
	}()
	select {
	case a := <-done:
		return a.label
	case <-ctx.Done():
		return fallback
	}
}

func DescribeChannels(channels []Channel) string {
	out := make([]string, len(channels))
	for i, c := range channels {
		home := ""
		if c.Home {
			home = "（主渠道）"
		}
		out[i] = c.Label + home + "（" + c.ChatID + "）"
	}
	return join(out, "、")
}

// PickChannel: where a message goes. `to` is a chat id (exactly as `rex-lark status` prints it) or "home".
// Labels are for people reading, never for addressing: names collide and change, ids do not. Without `to`,
// a tab with one channel goes there and a tab with several goes home; several channels and no home is
// refused, not guessed.
func PickChannel(channels []Channel, to string, homeChatID string) (Channel, string) {
	return pickChannel(channels, to, homeChatID, DescribeChannels)
}

func pickChannel(channels []Channel, to string, homeChatID string, describe func([]Channel) string) (Channel, string) {
	home := -1
	for i, c := range channels {
		if c.ChatID == homeChatID {
			home = i
		}
	}
	if to == "" {
		if len(channels) == 1 {
			return channels[0], ""
		}
		if home >= 0 {
			return channels[home], ""
		}
		return Channel{}, "这个终端绑了 " + strconv.Itoa(len(channels)) + " 个渠道，还没设主渠道：在主渠道里发 home，或用 --to <chat_id> 指定（" + describe(channels) + "）"
	}
	want := JSTrim(to)
	if want == "home" {
		if home >= 0 {
			return channels[home], ""
		}
		return Channel{}, "还没设主渠道：在主渠道里发 home（这个终端绑了：" + describe(channels) + "）"
	}
	for _, c := range channels {
		if c.ChatID == want {
			return c, ""
		}
	}
	return Channel{}, "「" + want + "」不是这个终端的渠道 chat_id：这个终端绑了 " + describe(channels) + "（--to 填 chat_id 或 home）"
}
