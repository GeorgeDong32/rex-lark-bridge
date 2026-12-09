package lark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// peakRSS is the process's high-water mark of resident memory, in bytes, as `ps` would count it.
func peakRSS() int64 {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		return ru.Maxrss
	}
	return ru.Maxrss * 1024
}

func floodHandler(written *atomic.Int64) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/open-apis/im/v1/messages/om_im/resources/flood" {
			return false
		}
		w.Header().Set("content-type", "application/octet-stream")
		w.WriteHeader(200)
		chunk := make([]byte, 64<<10)
		for {
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return true
			}
		}
	}
}

// streaming20MiB posts a 20 MiB file and takes a download Feishu never ends: both go through the bridge
// a chunk at a time. It answers how many bytes the process allocated altogether while doing so, and
// how far its resident memory's high-water mark moved.
func streaming20MiB(t *testing.T) (allocated, rssGrew int64) {
	t.Helper()
	f := startFakeFeishu(t)
	path := makeFile(t, t.TempDir(), "blob.bin", 20<<20, true)
	size, sum := fileSum(t, path)
	var gotSize int64
	var gotSum string
	var written atomic.Int64
	f.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/open-apis/im/v1/files" {
			return floodHandler(&written)(w, r)
		}
		_, params, _ := mime.ParseMediaType(r.Header.Get("content-type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			if part.FileName() == "" {
				continue
			}
			h := sha256.New()
			gotSize, _ = io.Copy(h, part)
			gotSum = hex.EncodeToString(h.Sum(nil))
		}
		writeJSON(w, 200, map[string]any{"code": 0, "msg": "ok", "data": map[string]any{"file_key": "file_key_1"}})
		return true
	}
	d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
	d.fetcher.rest.uploadMS = 10 * time.Second

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	rssBefore := peakRSS()
	if _, err := d.PostFile(context.Background(), "oc_chat", path, nil); err != nil {
		t.Fatal(err)
	}
	var errors []string
	fetcher := NewFetcher(NewRest(RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}), t.TempDir(), func(m string) { errors = append(errors, m) })
	fetcher.rest.uploadMS = 10 * time.Second
	if got := fetcher.Fetch(context.Background(), "om_im", []ResourceRef{{Type: "file", FileKey: "flood"}}); got != nil || len(errors) != 1 || errors[0] != fmt.Sprintf("flood 超过 %d 字节，跳过", MaxResourceBytes) {
		t.Fatalf("%+v %v", got, errors)
	}
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if gotSize != size || gotSum != sum {
		t.Fatalf("Feishu received %d bytes %s, the file is %d bytes %s", gotSize, gotSum, size, sum)
	}
	// How far past the cap Feishu is read depends on the buffers between it and the bridge; the paced
	// test in resources_test.go bounds that. Here it only has to have stopped at all.
	if w := written.Load(); w < MaxResourceBytes+1 {
		t.Fatalf("Feishu was allowed to send only %d bytes for a %d-byte cap", w, MaxResourceBytes)
	}
	return int64(after.TotalAlloc) - int64(before.TotalAlloc), peakRSS() - rssBefore
}

func TestStreamingMemory(t *testing.T) {
	t.Run("Given a 20 MiB upload and a download Feishu never ends / When both are streamed / Then the bridge allocates well under 5 MiB for the two, and its resident memory's high-water mark moves by less than that", func(t *testing.T) {
		if os.Getenv("REX_LARK_RSS") != "1" {
			t.Skip("a measurement, not a check: set REX_LARK_RSS=1")
		}
		allocated, rssGrew := streaming20MiB(t)
		t.Logf("20 MiB up and 20 MiB + 1 down: allocated %d bytes in all, peak RSS grew %d bytes", allocated, rssGrew)
		if allocated >= 5<<20 || (!raceDetectorOn && rssGrew >= 5<<20) {
			t.Fatalf("allocated %d, peak RSS grew %d: over the 5 MiB budget", allocated, rssGrew)
		}
	})
}
