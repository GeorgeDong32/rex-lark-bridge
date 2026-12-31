package rex

import (
	"context"
	"strings"
	"testing"
)

func FuzzInjectTextIsOnePrintableLine(f *testing.F) {
	f.Add("a\nb")
	f.Add("\x03\x1b\n\t")
	f.Add("hello 世界")
	f.Add("k7q2xf\x00\r\nnext")
	f.Add("tab\tand\x7fdel and and nbsp")
	f.Add("")
	f.Add(strings.Repeat("long ", 200))
	f.Fuzz(func(t *testing.T, text string) {
		api := newFakeRexAPI()
		api.screen = func() string { return "❯ " }
		term := newTestTerminal(api, 30)
		r, err := term.Inject(context.Background(), fakeBlock, fakeSession, text)
		if err != nil {
			t.Fatalf("%v", err)
		}
		sent := api.sentTexts()
		if !r.OK {
			if r.Reason != "没有可注入的文字" || len(sent) != 0 {
				t.Fatalf("%+v %v", r, sent)
			}
			return
		}
		if len(sent) == 0 {
			t.Fatal("ok but nothing typed")
		}
		line := sent[len(sent)-1]
		if line == "" {
			t.Fatalf("typed an empty line: %+v", r)
		}
		for _, ch := range line {
			if ch <= 0x1f || (ch >= 0x7f && ch <= 0x9f) {
				t.Fatalf("control character %U reached the terminal: %q", ch, line)
			}
		}
	})
}
