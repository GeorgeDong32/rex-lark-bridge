package lark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The one adapter that talks to Feishu's REST API: its token, its retries, its timeouts, against a fake Feishu.

// newRest: a Rest whose waits are recorded instead of slept, so a retry schedule is read, not waited for.
func newRest(f *fakeFeishu, mutate func(o *RestOptions)) (*Rest, *[]time.Duration) {
	o := RestOptions{AppID: "cli_test", AppSecret: "sec", Domain: f.domain}
	if mutate != nil {
		mutate(&o)
	}
	r := NewRest(o)
	sleeps := &[]time.Duration{}
	r.sleep = func(d time.Duration) { *sleeps = append(*sleeps, d) }
	return r, sleeps
}

func count(reqs []recordedRequest, method, path string) int {
	n := 0
	for _, r := range reqs {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

const (
	tokenPath = "/open-apis/auth/v3/tenant_access_token/internal"
	chatPath  = "/open-apis/im/v1/chats/oc_x"
)

func within(base, got time.Duration) bool {
	return got >= time.Duration(float64(base)*0.8) && got <= time.Duration(float64(base)*1.2)
}

// form is a multipart body that has nothing to open first: its parts are written from memory.
func form(write func(*multipart.Writer) error) func() (func(*multipart.Writer) error, func(), error) {
	return func() (func(*multipart.Writer) error, func(), error) { return write, func() {}, nil }
}

func describe(reqs []recordedRequest) string {
	out := ""
	for _, r := range reqs {
		out += fmt.Sprintf("\n  %s %s %s", r.Method, r.Path, Stringify(r.Body))
	}
	return out
}

func bodyCode(t *testing.T, res *http.Response) int {
	t.Helper()
	defer res.Body.Close()
	var body struct {
		Code *int `json:"code"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Code == nil {
		t.Fatalf("no code in %v", res)
	}
	return *body.Code
}

func TestRest(t *testing.T) {
	t.Run("Given the default time bounds / When nothing is tuned / Then a request gets 15 s and an upload 60 s, with three growing waits", func(t *testing.T) {
		r := NewRest(RestOptions{AppID: "a", AppSecret: "b", Domain: "feishu"})
		if r.base != "https://open.feishu.cn" || r.requestMS != 15*time.Second || r.uploadMS != 60*time.Second {
			t.Fatalf("%s %s %s", r.base, r.requestMS, r.uploadMS)
		}
		if len(r.retryWaits) != 3 || r.retryWaits[0] != 500*time.Millisecond || r.retryWaits[1] != 1500*time.Millisecond || r.retryWaits[2] != 4*time.Second {
			t.Fatalf("%v", r.retryWaits)
		}
		if lark := NewRest(RestOptions{AppID: "a", AppSecret: "b", Domain: "lark"}); lark.base != "https://open.larksuite.com" {
			t.Fatalf("%s", lark.base)
		}
	})

	t.Run("Given no token yet / When ten calls start together / Then they share one token request", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == tokenPath {
				time.Sleep(200 * time.Millisecond) // long enough for all ten to be waiting
			}
			return 0, nil, false
		}
		r, _ := newRest(f, nil)
		var wg sync.WaitGroup
		errs := make([]error, 10)
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := r.Get(context.Background(), chatPath, 0)
				if err == nil {
					res.Body.Close()
				}
				errs[i] = err
			}()
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("call %d: %v", i, err)
			}
		}
		if n := count(f.take(), "POST", tokenPath); n != 1 {
			t.Fatalf("%d token requests", n)
		}
	})

	t.Run("Given a token with more than a minute left / When calls are made / Then it is not replaced", func(t *testing.T) {
		f := startFakeFeishu(t)
		r, _ := newRest(f, nil)
		now := time.Unix(1_000_000, 0)
		r.now = func() time.Time { return now }
		for i := 0; i < 2; i++ {
			res, err := r.Get(context.Background(), chatPath, 0)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
		}
		if n := count(f.take(), "POST", tokenPath); n != 1 {
			t.Fatalf("%d token requests for a token good for two hours", n)
		}
		now = now.Add(time.Hour*2 - 30*time.Second) // inside the safety margin, not yet expired
		res, err := r.Get(context.Background(), chatPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if n := count(f.take(), "POST", tokenPath); n != 1 {
			t.Fatalf("%d token requests at the margin", n)
		}
	})

	t.Run("Given Feishu fails to answer a call / When it is made / Then it is tried again with growing waits, at most three times", func(t *testing.T) {
		for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
			f := startFakeFeishu(t)
			var calls atomic.Int64
			f.answer = func(r *recordedRequest) (int, any, bool) {
				if r.Path == chatPath && calls.Add(1) <= 3 {
					return status, map[string]any{"msg": "later"}, true
				}
				return 0, nil, false
			}
			r, sleeps := newRest(f, nil)
			res, err := r.Get(context.Background(), chatPath, 0)
			if err != nil {
				t.Fatalf("status %d: %v", status, err)
			}
			if code := bodyCode(t, res); code != 0 {
				t.Fatalf("status %d: code %d", status, code)
			}
			want := []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond, 4000 * time.Millisecond}
			if len(*sleeps) != 3 {
				t.Fatalf("status %d: waits %v", status, *sleeps)
			}
			for i, d := range *sleeps {
				if !within(want[i], d) {
					t.Fatalf("status %d: wait %d is %v, not %v within twenty percent", status, i, d, want[i])
				}
			}
			if n := count(f.take(), "GET", chatPath); n != 4 {
				t.Fatalf("status %d: %d tries", status, n)
			}
		}
	})

	t.Run("Given Feishu keeps failing / When the fourth try fails too / Then its last answer is the call's, after exactly three waits", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == chatPath {
				return http.StatusServiceUnavailable, map[string]any{"code": 99991400, "msg": "down"}, true
			}
			return 0, nil, false
		}
		r, sleeps := newRest(f, nil)
		res, err := r.Get(context.Background(), chatPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status %d", res.StatusCode)
		}
		if code := bodyCode(t, res); code != 99991400 {
			t.Fatalf("code %d", code)
		}
		if len(*sleeps) != 3 {
			t.Fatalf("waits %v", *sleeps)
		}
		if n := count(f.take(), "GET", chatPath); n != 4 {
			t.Fatalf("%d tries", n)
		}
	})

	t.Run("Given a connection dropped without an answer / When a call is made / Then it is a failure Feishu is asked about again", func(t *testing.T) {
		f := startFakeFeishu(t)
		var drops atomic.Int64
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == chatPath && drops.Add(1) == 1 {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return true
			}
			return false
		}
		r, sleeps := newRest(f, nil)
		// Every request on a connection of its own: Go itself repeats a request that a reused connection
		// dropped, and what is measured here is this adapter's own repetition.
		r.client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		res, err := r.Get(context.Background(), chatPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		if code := bodyCode(t, res); code != 0 {
			t.Fatalf("code %d", code)
		}
		if len(*sleeps) != 1 || drops.Load() != 2 {
			t.Fatalf("waits %v, attempts %d", *sleeps, drops.Load())
		}
		f.take()
	})

	t.Run("Given a connection Feishu keeps dropping / When the fourth try is dropped too / Then the call fails, after three waits", func(t *testing.T) {
		f := startFakeFeishu(t)
		var drops atomic.Int64
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == chatPath {
				drops.Add(1)
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return true
			}
			return false
		}
		r, sleeps := newRest(f, nil)
		r.client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		_, err := r.Get(context.Background(), chatPath, 0)
		if err == nil || drops.Load() != 4 || len(*sleeps) != 3 {
			t.Fatalf("%v, attempts %d, waits %v", err, drops.Load(), *sleeps)
		}
	})

	t.Run("Given a call that stalls / When its time is up / Then it fails without another try", func(t *testing.T) {
		f := startFakeFeishu(t)
		release := make(chan struct{})
		var hits atomic.Int64
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == chatPath {
				hits.Add(1)
				<-release
				return true
			}
			return false
		}
		r, sleeps := newRest(f, func(o *RestOptions) { o.RequestMS = 80 })
		started := time.Now()
		_, err := r.Get(context.Background(), chatPath, 0)
		took := time.Since(started)
		close(release)
		if err == nil {
			t.Fatal("a stalled call came back")
		}
		if took < 80*time.Millisecond || took > 3*time.Second {
			t.Fatalf("the call took %v", took)
		}
		if len(*sleeps) != 0 || hits.Load() != 1 {
			t.Fatalf("a timeout was tried again: waits %v, attempts %d", *sleeps, hits.Load())
		}
	})

	t.Run("Given a body whose file cannot be opened / When posted / Then no request goes out", func(t *testing.T) {
		f := startFakeFeishu(t)
		var arrivals atomic.Int64 // counted as the request arrives, before anything of it is read
		f.handle = func(_ http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/open-apis/im/v1/files" {
				arrivals.Add(1)
			}
			return false
		}
		r, _ := newRest(f, nil)
		_, err := r.PostForm(context.Background(), "/open-apis/im/v1/files", func() (func(*multipart.Writer) error, func(), error) {
			return nil, nil, fs.ErrNotExist
		})
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%v", err)
		}
		time.Sleep(300 * time.Millisecond)
		if reqs := f.take(); arrivals.Load() != 0 || len(reqs) != 1 || reqs[0].Path != tokenPath {
			t.Fatalf("%d arrivals%s", arrivals.Load(), describe(reqs))
		}
	})

	t.Run("Given a body whose open never returns / When posted / Then it fails on the upload's own bound, with no request", func(t *testing.T) {
		f := startFakeFeishu(t)
		var arrivals atomic.Int64 // counted as the request arrives, before anything of it is read
		f.handle = func(_ http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/open-apis/im/v1/files" {
				arrivals.Add(1)
			}
			return false
		}
		r, _ := newRest(f, func(o *RestOptions) { o.UploadMS = 150 })
		never := make(chan struct{})
		type outcome struct {
			err  error
			took time.Duration
		}
		done := make(chan outcome, 1)
		started := time.Now()
		go func() {
			_, err := r.PostForm(context.Background(), "/open-apis/im/v1/files", func() (func(*multipart.Writer) error, func(), error) {
				<-never // a mount that has gone away, a FIFO no one writes to
				return nil, nil, nil
			})
			done <- outcome{err, time.Since(started)}
		}()
		select {
		case got := <-done:
			if !errors.Is(got.err, context.DeadlineExceeded) || got.took < 150*time.Millisecond || got.took > 5*time.Second {
				t.Fatalf("%v after %v", got.err, got.took)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the upload is held by an open that never returns")
		}
		time.Sleep(300 * time.Millisecond)
		if reqs := f.take(); arrivals.Load() != 0 || len(reqs) != 1 || reqs[0].Path != tokenPath {
			t.Fatalf("%d arrivals%s", arrivals.Load(), describe(reqs))
		}
	})

	t.Run("Given an upload / When Feishu fails to answer it / Then it is the sender's decision: no second try", func(t *testing.T) {
		f := startFakeFeishu(t)
		var uploads atomic.Int64
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == "/open-apis/im/v1/files" {
				uploads.Add(1)
				return http.StatusBadGateway, map[string]any{"msg": "later"}, true
			}
			return 0, nil, false
		}
		r, sleeps := newRest(f, nil)
		res, err := r.PostForm(context.Background(), "/open-apis/im/v1/files", form(func(w *multipart.Writer) error { return w.WriteField("file_type", "stream") }))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if len(*sleeps) != 0 || uploads.Load() != 1 {
			t.Fatalf("waits %v, uploads %d", *sleeps, uploads.Load())
		}
		f.take()
	})

	t.Run("Given an upload that stalls / When its minute is up / Then it fails on its own bound", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/open-apis/im/v1/files" {
				io.Copy(io.Discard, r.Body)
				return true
			}
			return false
		}
		r, _ := newRest(f, func(o *RestOptions) { o.UploadMS = 150 })
		started := time.Now()
		_, err := r.PostForm(context.Background(), "/open-apis/im/v1/files", form(func(w *multipart.Writer) error {
			if err := w.WriteField("file_type", "stream"); err != nil {
				return err
			}
			part, err := w.CreateFormFile("file", "endless.bin")
			if err != nil {
				return err
			}
			_, err = io.Copy(part, endlessReader{})
			return err
		}))
		took := time.Since(started)
		if err == nil {
			t.Fatal("a stalled upload came back")
		}
		if took < 150*time.Millisecond || took > 5*time.Second {
			t.Fatalf("the upload took %v", took)
		}
	})

	t.Run("Given a token Feishu no longer accepts / When a call is made / Then the token is replaced and the call made once more", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			code   any
		}{
			{"a 401", http.StatusUnauthorized, nil},
			{"code 99991663", http.StatusOK, 99991663},
			{"code 99991664", http.StatusOK, 99991664},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := startFakeFeishu(t)
				var tokens atomic.Int64
				f.answer = func(r *recordedRequest) (int, any, bool) {
					switch r.Path {
					case tokenPath:
						return 200, map[string]any{"code": 0, "msg": "ok", "tenant_access_token": fmt.Sprintf("t-%d", tokens.Add(1)), "expire": 7200}, true
					case chatPath:
						if tokens.Load() == 1 {
							return tc.status, map[string]any{"code": tc.code, "msg": "expired"}, true
						}
					}
					return 0, nil, false
				}
				r, sleeps := newRest(f, nil)
				res, err := r.Get(context.Background(), chatPath, 0)
				if err != nil {
					t.Fatal(err)
				}
				if code := bodyCode(t, res); code != 0 {
					t.Fatalf("code %d", code)
				}
				reqs := f.take()
				if len(reqs) != 4 || reqs[0].Path != tokenPath || reqs[1].Path != chatPath || reqs[2].Path != tokenPath || reqs[3].Path != chatPath {
					t.Fatalf("%s", describe(reqs))
				}
				if len(*sleeps) != 0 {
					t.Fatalf("a dead token was waited out: %v", *sleeps)
				}
			})
		}
	})

	t.Run("Given a token that is still rejected the second time / When the call is retried / Then the answer is given as it is, not chased", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == chatPath {
				return http.StatusUnauthorized, map[string]any{"code": 99991663}, true
			}
			return 0, nil, false
		}
		r, _ := newRest(f, nil)
		res, err := r.Get(context.Background(), chatPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status %d", res.StatusCode)
		}
		reqs := f.take()
		if count(reqs, "POST", tokenPath) != 2 || count(reqs, "GET", chatPath) != 2 {
			t.Fatalf("%s", describe(reqs))
		}
	})

	t.Run("Given Feishu refuses the token itself / When a call is made / Then it fails with Feishu's code and nothing else is asked", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.answer = func(r *recordedRequest) (int, any, bool) {
			if r.Path == tokenPath {
				return 200, map[string]any{"code": 10003, "msg": "invalid app_secret"}, true
			}
			return 0, nil, false
		}
		r, _ := newRest(f, nil)
		_, err := r.Get(context.Background(), chatPath, 0)
		if err == nil || err.Error() != "取 tenant_access_token 失败：10003" {
			t.Fatalf("%v", err)
		}
		if reqs := f.take(); len(reqs) != 1 {
			t.Fatalf("%s", describe(reqs))
		}
	})

	t.Run("Given a call whose context is ended / When the answer never comes / Then the call ends with it and is not tried again", func(t *testing.T) {
		f := startFakeFeishu(t)
		r, sleeps := newRest(f, nil)
		res, err := r.Get(context.Background(), chatPath, 0) // the token is in hand; the call below is what is cut
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		f.take()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var hits atomic.Int64
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == chatPath {
				hits.Add(1)
				cancel()
			}
			return false
		}
		_, err = r.Get(ctx, chatPath, 0)
		if err == nil || len(*sleeps) != 0 || hits.Load() != 1 {
			t.Fatalf("%v, waits %v, attempts %d", err, *sleeps, hits.Load())
		}
	})

	t.Run("Given a download that stalls after its first bytes / When its bound is up / Then reading the body ends with the deadline", func(t *testing.T) {
		f := startFakeFeishu(t)
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/open-apis/im/v1/messages/om_x/resources/k" {
				return false
			}
			w.Header().Set("content-type", "application/octet-stream")
			w.WriteHeader(200)
			w.Write([]byte("first bytes"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return true
		}
		r, _ := newRest(f, nil)
		res, err := r.Get(context.Background(), "/open-apis/im/v1/messages/om_x/resources/k?type=file", 150)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err == nil || string(data) != "first bytes" {
			t.Fatalf("%q, %v", data, err)
		}
	})
}

type endlessReader struct{}

func (endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(i)
	}
	return len(p), nil
}

func TestRestBodyClose(t *testing.T) {
	t.Run("Given a JSON answer longer than its code is peeked from / When the caller closes the body without reading the rest / Then Feishu watches that connection close at once, not when the call's time is up", func(t *testing.T) {
		f := startFakeFeishu(t)
		long := `{"code":0,"pad":"` + strings.Repeat("x", 200<<10) + `"}`
		var remote string
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != "GET" || r.URL.Path != chatPath {
				return false
			}
			remote = r.RemoteAddr
			w.Header().Set("content-type", "application/json; charset=utf-8")
			w.WriteHeader(200)
			_, _ = w.Write([]byte(long))
			return true
		}
		r, _ := newRest(f, func(o *RestOptions) { o.RequestMS = 10_000 }) // as long as the connection would be held
		res, err := r.Get(context.Background(), chatPath, 0)
		if err != nil {
			t.Fatal(err)
		}
		head := make([]byte, len(`{"code":0`))
		if _, err := io.ReadFull(res.Body, head); err != nil || string(head) != `{"code":0` {
			t.Fatalf("%q %v", head, err)
		}
		if err := res.Body.Close(); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for !f.sawClose(remote) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if !f.sawClose(remote) {
			t.Fatalf("the connection %s is still Feishu's to hold %s after the body was closed", remote, r.requestMS)
		}
	})
	t.Run("Given JSON answers read to their end / When the next call is made / Then it rides the connection the last one left", func(t *testing.T) {
		f := startFakeFeishu(t)
		var reused []bool
		r, _ := newRest(f, nil)
		for i := 0; i < 3; i++ {
			trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { reused = append(reused, info.Reused) }}
			res, err := r.Get(httptrace.WithClientTrace(context.Background(), trace), chatPath, 0)
			if err != nil {
				t.Fatal(err)
			}
			if code := bodyCode(t, res); code != 0 {
				t.Fatalf("call %d: code %d", i, code)
			}
		}
		if len(reused) != 4 || reused[0] || !reused[1] || !reused[2] || !reused[3] { // the first connection is the token's own
			t.Fatalf("connections reused: %v", reused)
		}
		if reqs := f.take(); count(reqs, "POST", tokenPath) != 1 || count(reqs, "GET", chatPath) != 3 {
			t.Fatalf("%s", describe(reqs))
		}
	})
}
