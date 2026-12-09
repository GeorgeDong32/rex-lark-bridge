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
	"os/exec"
	"runtime"
	"strconv"
	"strings"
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

// currentRSS is what the kernel keeps resident of this process right now, in bytes, as `ps` counts it.
func currentRSS() int64 {
	out, err := os.ReadFile("/proc/self/statm")
	if err == nil {
		var pages [8]int64
		if _, err := fmt.Sscanf(string(out), "%d %d", &pages[0], &pages[1]); err == nil {
			return pages[1] * int64(os.Getpagesize())
		}
	}
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		// ru_maxrss is the peak; the current figure is what `ps` prints for rss.
		out, _ := exec.Command("ps", "o", "rss=", "-p", strconv.Itoa(os.Getpid())).Output()
		kb, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		return kb * 1024
	}
	return ru.Maxrss * 1024
}

func TestConnectedRSS(t *testing.T) {
	t.Run("Given the SDK's long connection up to a Feishu that answers / When a few cards are posted / Then the connection's share of resident memory is measured", func(t *testing.T) {
		if os.Getenv("REX_LARK_RSS") != "1" {
			t.Skip("a measurement, not a check: set REX_LARK_RSS=1")
		}
		before := currentRSS()
		f := startFakeFeishu(t)
		f.pingMS = 120_000 // Feishu's own interval; the fake's zero would have the SDK ping without pause
		step := func(what string) {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			t.Logf("  after %-34s RSS %6.2f MiB   heapSys %5.2f MiB   heapInuse %5.2f MiB   sys %5.2f MiB   goroutines %d", what, float64(currentRSS())/1048576, float64(m.HeapSys)/1048576, float64(m.HeapInuse)/1048576, float64(m.Sys)/1048576, runtime.NumGoroutine())
		}
		step("start")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		d := NewDirect(Options{AppID: "cli_test", AppSecret: "sec", Domain: f.domain, UserName: "fake-bot", InboxDir: t.TempDir()})
		step("NewDirect")
		if _, err := d.rest.tenantToken(ctx); err != nil {
			t.Fatal(err)
		}
		step("first REST call (token)")
		if err := d.Start(ctx); err != nil {
			t.Fatal(err)
		}
		step("Start (long connection up)")
		deadline := time.Now().Add(5 * time.Second)
		for !d.Health().Connected && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		for i := 0; i < 5; i++ {
			if err := d.PostCard(ctx, "oc_chat", CardSpec{Title: "t"}, ""); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(500 * time.Millisecond)
		after := currentRSS()
		t.Logf("connected over the long connection, five cards posted: RSS %d → %d (+%d bytes = %.2f MiB)", before, after, after-before, float64(after-before)/1048576)
		d.Stop()
	})
}

// TestFakeFeishuServe keeps a fake Feishu up for a real `rex-lark` process to connect to, and writes its
// address to the file REX_LARK_FAKE_ADDR names; it ends when that file is removed.
func TestFakeFeishuServe(t *testing.T) {
	addrFile := os.Getenv("REX_LARK_FAKE_ADDR")
	if addrFile == "" {
		t.Skip("only for measuring the daemon: set REX_LARK_FAKE_ADDR")
	}
	f := startFakeFeishu(t)
	f.pingMS = 120_000 // Feishu's own interval; the fake's zero would have the SDK ping without pause
	if err := os.WriteFile(addrFile, []byte(f.domain), 0o600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(addrFile); err != nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}
