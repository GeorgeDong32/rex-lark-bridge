package lark

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestFetcher(t *testing.T) {
	t.Run("Given a message with an image and a file / When fetched / Then each is a file only its owner can read, named after the message", func(t *testing.T) {
		f := startFakeFeishu(t)
		png := []byte("\x89PNG fake image bytes")
		f.resources["om_im/img_v3_abc"] = fakeResource{contentType: "image/png", data: png}
		f.resources["om_im/file_v3_x"] = fakeResource{contentType: "application/pdf", data: []byte("%PDF-1.4 fake")}
		inbox := filepath.Join(t.TempDir(), "inbox")
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), inbox, func(m string) { errors = append(errors, m) })
		got := fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "image", FileKey: "img_v3_abc"}, {Type: "file", FileKey: "file_v3_x"}})
		if errors != nil {
			t.Fatalf("%v", errors)
		}
		want := []FetchedResource{
			{Path: filepath.Join(inbox, "om_im-1-img_v3_abc.png"), Kind: "image", FileKey: "img_v3_abc"},
			{Path: filepath.Join(inbox, "om_im-2-file_v3_x.pdf"), Kind: "file", FileKey: "file_v3_x"},
		}
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("%+v", got)
		}
		for _, w := range want {
			data, err := os.ReadFile(w.Path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(data, f.resources["om_im/"+w.FileKey].data) {
				t.Fatalf("%s has %q", w.Path, data)
			}
			info, _ := os.Stat(w.Path)
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Fatalf("%s is %v", w.Path, mode)
			}
		}
		if entries := dirEntries(t, inbox); len(entries) != 2 {
			t.Fatalf("left behind: %v", entries)
		}
		reqs := f.take()
		if len(reqs) != 3 || reqs[1].Path != "/open-apis/im/v1/messages/om_im/resources/img_v3_abc" || Stringify(reqs[1].Query) != `{"type":"image"}` ||
			reqs[2].Path != "/open-apis/im/v1/messages/om_im/resources/file_v3_x" || Stringify(reqs[2].Query) != `{"type":"file"}` {
			t.Fatalf("%s", describe(reqs))
		}
	})

	t.Run("Given a resource Feishu declares too large / When fetched / Then it is skipped without being read", func(t *testing.T) {
		f := startFakeFeishu(t)
		var reads atomic.Int64
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/messages/om_im/resources/img_big" {
				return false
			}
			w.Header().Set("content-type", "image/png")
			w.Header().Set("Content-Length", strconv.Itoa(MaxResourceBytes+1))
			w.WriteHeader(200)
			reads.Add(1)
			return true
		}
		inbox := t.TempDir()
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), inbox, func(m string) { errors = append(errors, m) })
		got := fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "image", FileKey: "img_big"}})
		if got != nil || len(errors) != 1 || errors[0] != fmt.Sprintf("img_big 太大（%d 字节），跳过", MaxResourceBytes+1) {
			t.Fatalf("%+v %v", got, errors)
		}
		if entries := dirEntries(t, inbox); len(entries) != 0 {
			t.Fatalf("left behind: %v", entries)
		}
	})

	t.Run("Given a resource with no size, larger than the cap / When fetched / Then reading stops just past the cap, nothing is left on disk", func(t *testing.T) {
		f := startFakeFeishu(t)
		var written atomic.Int64
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/messages/om_im/resources/flood" {
				return false
			}
			w.Header().Set("content-type", "application/octet-stream")
			w.WriteHeader(200)
			// Small paced chunks, each flushed: what Feishu has been allowed to send beyond what the
			// bridge read is a few chunks of buffers, not a burst.
			chunk := make([]byte, 8<<10)
			for {
				n, err := w.Write(chunk)
				w.(http.Flusher).Flush()
				written.Add(int64(n))
				if err != nil {
					return true
				}
				time.Sleep(200 * time.Microsecond)
			}
		}
		inbox := t.TempDir()
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), inbox, func(m string) { errors = append(errors, m) })
		fetcher.rest.uploadMS = 3 * time.Second // a bridge that never noticed the cap would sit here until this
		started := time.Now()
		got := fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "file", FileKey: "flood"}})
		if got != nil || len(errors) != 1 || errors[0] != fmt.Sprintf("flood 超过 %d 字节，跳过", MaxResourceBytes) {
			t.Fatalf("%+v %v", got, errors)
		}
		if took := time.Since(started); took > 10*time.Second {
			t.Fatalf("the download took %v", took)
		}
		if w := written.Load(); w < MaxResourceBytes+1 || w > MaxResourceBytes+1+(512<<10) {
			t.Fatalf("Feishu was allowed to send %d bytes for a %d-byte cap", w, MaxResourceBytes)
		}
		if entries := dirEntries(t, inbox); len(entries) != 0 {
			t.Fatalf("left behind: %v", entries)
		}
	})

	t.Run("Given a resource exactly at the cap / When fetched / Then it is kept whole", func(t *testing.T) {
		f := startFakeFeishu(t)
		body := make([]byte, MaxResourceBytes)
		for i := range body {
			body[i] = byte(i)
		}
		f.resources["om_im/edge"] = fakeResource{contentType: "text/plain", data: body}
		inbox := t.TempDir()
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), inbox, func(m string) { errors = append(errors, m) })
		got := fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "file", FileKey: "edge"}})
		if errors != nil || len(got) != 1 {
			t.Fatalf("%+v %v", got, errors)
		}
		if info, err := os.Stat(got[0].Path); err != nil || info.Size() != MaxResourceBytes {
			t.Fatalf("%v %v", info, err)
		}
	})

	t.Run("Given a resource Feishu answers with an error / When fetched / Then the error is Feishu's status and words", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/open-apis/im/v1/messages/om_im/resources/img_gone" {
				return 404, map[string]any{"code": 234006, "msg": "resource not found"}, true
			}
			return 0, nil, false
		}
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), t.TempDir(), func(m string) { errors = append(errors, m) })
		fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "image", FileKey: "img_gone"}})
		if len(errors) != 1 || errors[0] != `下载 image img_gone 失败：404 {"code":234006,"msg":"resource not found"}` {
			t.Fatalf("%v", errors)
		}
	})

	t.Run("Given an error Feishu sends as a successful status / When fetched / Then it is not taken for the file", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/open-apis/im/v1/messages/om_im/resources/img_err" {
				return 200, map[string]any{"code": 234006, "msg": "resource not found"}, true
			}
			return 0, nil, false
		}
		var errors []string
		inbox := t.TempDir()
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), inbox, func(m string) { errors = append(errors, m) })
		got := fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "image", FileKey: "img_err"}})
		if got != nil || len(errors) != 1 || errors[0] != `下载 image img_err 失败：200 {"code":234006,"msg":"resource not found"}` {
			t.Fatalf("%+v %v", got, errors)
		}
		if entries := dirEntries(t, inbox); len(entries) != 0 {
			t.Fatalf("left behind: %v", entries)
		}
	})

	t.Run("Given a message with more attachments than the bridge takes / When fetched / Then the first ten are taken and the rest said", func(t *testing.T) {
		f := startFakeFeishu(t)
		var refs []ResourceRef
		for i := 0; i < 12; i++ {
			refs = append(refs, ResourceRef{Type: "file", FileKey: fmt.Sprintf("f_%d", i)})
		}
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), t.TempDir(), func(m string) { errors = append(errors, m) })
		got := fetcher.Fetch(context.Background(), "om_many", refs)
		if len(got) != 10 || got[9].FileKey != "f_9" {
			t.Fatalf("%d fetched", len(got))
		}
		if len(errors) != 1 || errors[0] != "一条消息带了 12 个附件，只取前 10 个" {
			t.Fatalf("%v", errors)
		}
	})

	t.Run("Given one attachment that fails among others / When fetched / Then the others still arrive and the failure is said", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/open-apis/im/v1/messages/om_mix/resources/bad" {
				return 500, map[string]any{"code": 99991400, "msg": "later"}, true
			}
			return 0, nil, false
		}
		var errors []string
		fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, RetryWaitsMS: []int64{1}}), t.TempDir(), func(m string) { errors = append(errors, m) })
		got := fetcher.Fetch(context.Background(), "om_mix", []ResourceRef{{Type: "file", FileKey: "good"}, {Type: "file", FileKey: "bad"}})
		if len(got) != 1 || got[0].FileKey != "good" || len(errors) != 1 {
			t.Fatalf("%+v %v", got, errors)
		}
	})
}

func TestInboxFileName(t *testing.T) {
	name := func(v string) *string { return &v }
	t.Run("Given ids, names and types / When a downloaded file is named / Then every part is reduced to letters, digits, _ . -, and the content type decides the extension", func(t *testing.T) {
		for _, c := range []struct {
			index       int
			ref         ResourceRef
			contentType string
			want        string
		}{
			{1, ResourceRef{Type: "image", FileKey: "img_v1", FileName: name("shot 1.png")}, "image/png; charset=utf-8", "om_abc123-1-shot_1.png"},
			{2, ResourceRef{Type: "file", FileKey: "file_v2"}, "application/octet-stream", "om_abc123-2-file_v2.bin"},
			{3, ResourceRef{Type: "file", FileKey: "f", FileName: name("report.final.pdf")}, "application/json", "om_abc123-3-report.final.pdf"},
		} {
			if got := InboxFileName("om_abc123", c.index, c.ref, c.contentType); got != c.want {
				t.Errorf("got %s want %s", got, c.want)
			}
		}
	})
	t.Run("Given an id, name or extension that is not tame / When a downloaded file is named / Then it cannot travel or execute", func(t *testing.T) {
		got := InboxFileName("../../etc/passwd", 1, ResourceRef{Type: "image", FileKey: "img_x", FileName: name("../../x.sh")}, "image/png")
		if got != "_etc_passwd-1-.._.._x.png" { // a run of stray characters folds into one _
			t.Errorf("%s", got)
		}
		if got := InboxFileName("om_x", 1, ResourceRef{Type: "file", FileKey: "k", FileName: name("a.b?c*d")}, "text/x-evil;.."); got != "om_x-1-a.bcd" {
			t.Errorf("%s", got) // unknown type: the name's last segment, letters and digits only
		}
		if got := InboxFileName(string(bytes.Repeat([]byte("x"), 100)), 1, ResourceRef{Type: "file", FileKey: "k", FileName: name(string(bytes.Repeat([]byte("n"), 100)))}, "text/plain"); got != string(bytes.Repeat([]byte("x"), 64))+"-1-"+string(bytes.Repeat([]byte("n"), 60))+".txt" {
			t.Errorf("%s", got)
		}
	})
}
