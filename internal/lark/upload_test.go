package lark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// `rex-lark reply --file`: what a path is sent as, and that a large one travels as a stream, not as memory.

func makeFile(t *testing.T, dir, name string, size int64, fill bool) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if fill {
		buf := make([]byte, 1<<20)
		for i := range buf {
			buf[i] = byte(i*7 + i>>8)
		}
		for left := size; left > 0; {
			n := int64(len(buf))
			if left < n {
				n = left
			}
			if _, err := f.Write(buf[:n]); err != nil {
				t.Fatal(err)
			}
			left -= n
		}
	} else if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return path
}

func fileSum(t *testing.T, path string) (int64, string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		t.Fatal(err)
	}
	return n, hex.EncodeToString(h.Sum(nil))
}

func TestClassifyUpload(t *testing.T) {
	dir := t.TempDir()
	t.Run("Given images and documents / When classified / Then each is what Feishu's endpoints take", func(t *testing.T) {
		for path, want := range map[string]UploadMeta{
			makeFile(t, dir, "shot.png", 100, true):     {Kind: "image", Name: "shot.png"},
			makeFile(t, dir, "photo.JPEG", 100, true):   {Kind: "image", Name: "photo.JPEG"},
			makeFile(t, dir, "paper.docx", 100, true):   {Kind: "file", FileType: "doc", Name: "paper.docx"},
			makeFile(t, dir, "clip.mp4", 100, true):     {Kind: "file", FileType: "mp4", Name: "clip.mp4"},
			makeFile(t, dir, "notes.tar.gz", 100, true): {Kind: "file", FileType: "stream", Name: "notes.tar.gz"},
			makeFile(t, dir, ".profile", 100, true):     {Kind: "file", FileType: "stream", Name: ".profile"},
		} {
			got, err := ClassifyUpload(path, -1)
			if err != nil || got != want {
				t.Fatalf("%s: %+v %v", filepath.Base(path), got, err)
			}
		}
	})
	t.Run("Given a file over an image's limit / When classified / Then it is refused by name, before any request", func(t *testing.T) {
		_, err := ClassifyUpload(makeFile(t, dir, "big.png", MaxImageBytes+1, false), -1)
		if err == nil || err.Error() != "big.png 超过 10 MiB（图片上限）" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("Given a file over the file limit / When classified / Then it is refused by name, before any request", func(t *testing.T) {
		_, err := ClassifyUpload(makeFile(t, dir, "big.zip", MaxFileBytes+1, false), -1)
		if err == nil || err.Error() != "big.zip 超过 30 MiB（文件上限）" {
			t.Fatalf("%v", err)
		}
	})
	t.Run("Given exactly the limit / When classified / Then it is accepted", func(t *testing.T) {
		if _, err := ClassifyUpload(makeFile(t, dir, "edge.png", MaxImageBytes, false), -1); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("Given a path that cannot be sent / When classified / Then the reason is the user's to read", func(t *testing.T) {
		for path, want := range map[string]string{
			"relative.png":                    "路径必须是绝对路径",
			filepath.Join(dir, "missing.png"): "文件不存在",
			dir:                               "文件不存在",
		} {
			if _, err := ClassifyUpload(path, -1); err == nil || err.Error() != want {
				t.Fatalf("%s: %v", path, err)
			}
		}
	})
}

func TestUpload(t *testing.T) {
	t.Run("Given a 15 MiB file / When posted / Then Feishu receives it whole, and the bridge never holds it in memory", func(t *testing.T) {
		f := startFakeFeishu(t)
		path := makeFile(t, t.TempDir(), "blob.bin", 15<<20, true)
		size, sum := fileSum(t, path)
		var gotSize int64
		var gotSum string
		var fields []string
		var partType, partName string
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/files" {
				return false
			}
			_, params, _ := mime.ParseMediaType(r.Header.Get("content-type"))
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}
				if part.FileName() == "" {
					data, _ := io.ReadAll(part)
					fields = append(fields, part.FormName()+"="+string(data))
					continue
				}
				partName, partType = part.FileName(), part.Header.Get("content-type")
				h := sha256.New()
				gotSize, _ = io.Copy(h, part)
				gotSum = hex.EncodeToString(h.Sum(nil))
			}
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"file_key": "file_key_1"}})
			return true
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})

		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		meta, err := d.PostFile(context.Background(), "oc_chat", path, nil)
		if err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)

		if gotSize != size || gotSum != sum {
			t.Fatalf("Feishu received %d bytes %s, the file is %d bytes %s", gotSize, gotSum, size, sum)
		}
		// TotalAlloc counts every byte ever allocated: a file read into memory shows here even after it is freed.
		if allocated := int64(after.TotalAlloc) - int64(before.TotalAlloc); allocated > 4<<20 {
			t.Fatalf("posting a %d-byte file allocated %d bytes: it was read into memory", size, allocated)
		}
		if meta != (UploadMeta{Kind: "file", FileType: "stream", Name: "blob.bin"}) {
			t.Fatalf("%+v", meta)
		}
		if partName != "blob.bin" || partType != "application/octet-stream" {
			t.Fatalf("part %q type %q", partName, partType)
		}
		if len(fields) != 2 || fields[0] != "file_type=stream" || fields[1] != "file_name=blob.bin" {
			t.Fatalf("fields %v", fields)
		}
		reqs := f.take()
		if len(reqs) != 2 || reqs[0].Path != tokenPath || reqs[1].Path != "/open-apis/im/v1/messages" { // the upload itself went to the handler above
			t.Fatalf("%s", describe(reqs))
		}
		if body := Stringify(reqs[1].Body); body != `{"receive_id":"oc_chat","msg_type":"file","content":"{\"file_key\":\"file_key_1\"}"}` {
			t.Fatalf("%s", body)
		}
	})

	t.Run("Given a file / When posted / Then Feishu receives a well-formed multipart body, ending boundary included", func(t *testing.T) {
		f := startFakeFeishu(t)
		path := makeFile(t, t.TempDir(), "blob.bin", 3<<20, true)
		size, sum := fileSum(t, path)
		var gotSize int64
		var gotSum string
		var partType, partName string
		var parseErr error
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/files" {
				return false
			}
			// ParseMultipartForm is strict: a body that stops without its closing boundary, or with a part cut short, is an error.
			if parseErr = r.ParseMultipartForm(64 << 20); parseErr != nil {
				http.Error(w, parseErr.Error(), http.StatusBadRequest)
				return true
			}
			value := func(key string) string {
				if v := r.MultipartForm.Value[key]; len(v) > 0 {
					return v[0]
				}
				return ""
			}
			if value("file_type") != "stream" || value("file_name") != "blob.bin" || len(r.MultipartForm.Value) != 2 {
				parseErr = fmt.Errorf("fields %v", r.MultipartForm.Value)
			}
			files := r.MultipartForm.File["file"]
			if len(files) != 1 {
				parseErr = fmt.Errorf("%d file parts", len(files))
			} else {
				partName, partType = files[0].Filename, files[0].Header.Get("content-type")
				part, err := files[0].Open()
				if err != nil {
					parseErr = err
				} else {
					h := sha256.New()
					gotSize, _ = io.Copy(h, part)
					gotSum = hex.EncodeToString(h.Sum(nil))
				}
			}
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"file_key": "file_key_1"}})
			return true
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		if _, err := d.PostFile(context.Background(), "oc_chat", path, nil); err != nil {
			t.Fatal(err)
		}
		if parseErr != nil {
			t.Fatalf("Feishu could not read the body: %v", parseErr)
		}
		if gotSize != size || gotSum != sum {
			t.Fatalf("Feishu received %d bytes %s, the file is %d bytes %s", gotSize, gotSum, size, sum)
		}
		if partName != "blob.bin" || partType != "application/octet-stream" {
			t.Fatalf("part %q type %q", partName, partType)
		}
	})

	t.Run("Given a token Feishu no longer accepts when the upload arrives / When the upload is made once more / Then the file is read from its start again", func(t *testing.T) {
		f := startFakeFeishu(t)
		path := makeFile(t, t.TempDir(), "blob.bin", 1<<20, true)
		size, sum := fileSum(t, path)
		var tokens atomic.Int64
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == tokenPath {
				return 200, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": fmt.Sprintf("t-%d", tokens.Add(1)), "expire": 7200}, true
			}
			return 0, nil, false
		}
		type upload struct {
			size int64
			sum  string
		}
		var uploads []upload
		var parseErr error
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/files" {
				return false
			}
			if parseErr = r.ParseMultipartForm(64 << 20); parseErr != nil {
				http.Error(w, parseErr.Error(), http.StatusBadRequest)
				return true
			}
			part, _ := r.MultipartForm.File["file"][0].Open()
			h := sha256.New()
			n, _ := io.Copy(h, part)
			uploads = append(uploads, upload{n, hex.EncodeToString(h.Sum(nil))})
			if len(uploads) == 1 {
				w.WriteHeader(http.StatusUnauthorized) // the first token has died
				return true
			}
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"file_key": "file_key_1"}})
			return true
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		meta, err := d.PostFile(context.Background(), "oc_chat", path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if parseErr != nil {
			t.Fatalf("Feishu could not read a body: %v", parseErr)
		}
		want := upload{size, sum}
		if len(uploads) != 2 || uploads[0] != want || uploads[1] != want {
			t.Fatalf("uploads %v, the file is %+v", uploads, want)
		}
		if tokens.Load() != 2 || meta.Name != "blob.bin" {
			t.Fatalf("%d tokens, meta %+v", tokens.Load(), meta)
		}
	})

	t.Run("Given a file that cannot be opened / When posted / Then the failure names it, and Feishu is asked for nothing but the token", func(t *testing.T) {
		f := startFakeFeishu(t)
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		gone := filepath.Join(t.TempDir(), "gone.bin")
		_, err := d.PostFile(context.Background(), "oc_chat", gone, &UploadMeta{Kind: "file", FileType: "stream", Name: "gone.bin"})
		if err == nil || !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%v", err)
		}
		if reqs := f.take(); len(reqs) != 1 || reqs[0].Path != tokenPath {
			t.Fatalf("%s", describe(reqs))
		}
	})

	t.Run("Given a file whose open has not returned / When posted / Then Feishu is asked for nothing but the token until it does", func(t *testing.T) {
		f := startFakeFeishu(t)
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		// A FIFO opens for reading only once its write end is open: until the test opens that end, the
		// uploader's open of the file has not returned.
		fifo := filepath.Join(t.TempDir(), "pending.bin")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
		var tokens, uploads atomic.Int64 // seen as they arrive, before their bodies are read
		f.handle = func(_ http.ResponseWriter, r *http.Request) bool {
			switch r.URL.Path {
			case tokenPath:
				tokens.Add(1)
			case "/open-apis/im/v1/files":
				uploads.Add(1)
			}
			return false
		}
		posted := make(chan error, 1)
		go func() {
			_, err := d.PostFile(context.Background(), "oc_chat", fifo, &UploadMeta{Kind: "file", FileType: "stream", Name: "pending.bin"})
			posted <- err
		}()
		deadline := time.Now().Add(10 * time.Second)
		for tokens.Load() == 0 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if tokens.Load() == 0 {
			t.Fatal("the token was never asked for")
		}
		// The token is in hand, so the upload is the next request, if one is made before the file is open.
		time.Sleep(500 * time.Millisecond)
		if n := uploads.Load(); n != 0 {
			t.Fatalf("%d upload request(s) reached Feishu while the file was still being opened", n)
		}
		// The open returns once the write end is there, and what it writes is what Feishu receives.
		w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("pending")); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-posted:
			if err != nil {
				t.Fatalf("%v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the upload never finished")
		}
		reqs := f.take()
		if count(reqs, "POST", "/open-apis/im/v1/files") != 1 {
			t.Fatalf("%s", describe(reqs))
		}
		for _, r := range reqs {
			if r.Path != "/open-apis/im/v1/files" {
				continue
			}
			if body := Stringify(r.Body); !strings.Contains(body, `"name":"pending.bin"`) || !strings.Contains(body, `"size":7`) || !strings.Contains(body, `"text":"pending"`) {
				t.Fatalf("Feishu received %s", body)
			}
		}
	})

	t.Run("Given an image / When posted / Then it is an image message, as Feishu's type for a png", func(t *testing.T) {
		f := startFakeFeishu(t)
		var partType string
		var fields []string
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/images" {
				return false
			}
			_, params, _ := mime.ParseMediaType(r.Header.Get("content-type"))
			mr := multipart.NewReader(r.Body, params["boundary"])
			for {
				part, err := mr.NextPart()
				if err != nil {
					break
				}
				if part.FileName() == "" {
					data, _ := io.ReadAll(part)
					fields = append(fields, part.FormName()+"="+string(data))
				} else {
					partType = part.Header.Get("content-type")
				}
			}
			writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"image_key": "img_key_1"}})
			return true
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		path := makeFile(t, t.TempDir(), "shot.png", 1024, true)
		meta, err := d.PostFile(context.Background(), "oc_chat", path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if meta != (UploadMeta{Kind: "image", Name: "shot.png"}) {
			t.Fatalf("%+v", meta)
		}
		if partType != "image/png" || len(fields) != 1 || fields[0] != "image_type=message" {
			t.Fatalf("type %q, fields %v", partType, fields)
		}
		reqs := f.take()
		if len(reqs) != 2 || reqs[1].Path != "/open-apis/im/v1/messages" { // the upload itself went to the handler above
			t.Fatalf("%s", describe(reqs))
		}
		if body := Stringify(reqs[1].Body); body != `{"receive_id":"oc_chat","msg_type":"image","content":"{\"image_key\":\"img_key_1\"}"}` {
			t.Fatalf("%s", body)
		}
	})

	t.Run("Given a file over the limit / When posted / Then Feishu is never asked", func(t *testing.T) {
		f := startFakeFeishu(t)
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		_, err := d.PostFile(context.Background(), "oc_chat", makeFile(t, t.TempDir(), "big.png", MaxImageBytes+1, false), nil)
		if err == nil || err.Error() != "big.png 超过 10 MiB（图片上限）" {
			t.Fatalf("%v", err)
		}
		if reqs := f.take(); len(reqs) != 0 {
			t.Fatalf("%s", describe(reqs))
		}
	})

	t.Run("Given Feishu refuses the upload / When posted / Then the failure is Feishu's code and words", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/open-apis/im/v1/files" {
				io.Copy(io.Discard, r.Body)
				writeJSON(w, 400, map[string]any{"code": 234006, "msg": "file too large"})
				return true
			}
			return false
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		_, err := d.PostFile(context.Background(), "oc_chat", makeFile(t, t.TempDir(), "n.txt", 3, true), nil)
		if err == nil || err.Error() != "上传 n.txt 失败：234006 file too large" {
			t.Fatalf("%v", err)
		}
	})

	t.Run("Given Feishu accepts the upload but refuses the message / When posted / Then the message's refusal is the error", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Method == "POST" && r.Path == "/open-apis/im/v1/messages" {
				return 400, map[string]any{"code": 230001, "msg": "chat not found"}, true
			}
			return 0, nil, false
		}
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		_, err := d.PostFile(context.Background(), "oc_missing", makeFile(t, t.TempDir(), "n.txt", 3, true), nil)
		if err == nil || err.Error() != "发送 n.txt 失败：230001 chat not found" {
			t.Fatalf("%v", err)
		}
	})
}
