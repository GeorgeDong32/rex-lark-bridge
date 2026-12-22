package lark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Rest is the one adapter that talks to Feishu's REST API directly. `appSecret` is seen by this package and
// nowhere else. Calls that start together while the token is missing share one token request; a call Feishu
// fails to answer (no connection, 429, 5xx) is tried again with growing waits; a token Feishu no longer accepts
// is replaced and the call made once more. A call that stalls is not retried: its timeout is the caller's answer.
type Rest struct {
	base      string
	appID     string
	appSecret string
	client    *http.Client

	requestMS  time.Duration
	uploadMS   time.Duration
	retryWaits []time.Duration
	sleep      func(time.Duration)
	now        func() time.Time

	mu       sync.Mutex
	token    *tenantToken
	fetching *tokenFlight
}

type RestOptions struct {
	AppID     string
	AppSecret string
	// Domain is "feishu", "lark", or a base URL (the tests' fake).
	Domain       string
	RequestMS    int64
	UploadMS     int64
	RetryWaitsMS []int64
}

// Feishu answers well inside these; without a bound, one stalled call would hold a card, a reply or an upload
// for ever.
const (
	RestRequestMS = 15_000
	RestUploadMS  = 60_000
)

// RestRetryWaitsMS are the waits before the second, third and fourth try of a call Feishu failed to answer.
var RestRetryWaitsMS = []int64{500, 1500, 4000}

func domainBase(domain string) string {
	if strings.HasPrefix(domain, "http://") || strings.HasPrefix(domain, "https://") {
		return strings.TrimRight(domain, "/")
	}
	if domain == "lark" {
		return "https://open.larksuite.com"
	}
	return "https://open.feishu.cn"
}

func NewRest(o RestOptions) *Rest {
	waits := o.RetryWaitsMS
	if len(waits) == 0 {
		waits = RestRetryWaitsMS
	}
	durations := make([]time.Duration, len(waits))
	for i, v := range waits {
		durations[i] = time.Duration(v) * time.Millisecond
	}
	return &Rest{
		base:       domainBase(o.Domain),
		appID:      o.AppID,
		appSecret:  o.AppSecret,
		client:     &http.Client{},
		requestMS:  time.Duration(orDefault(o.RequestMS, RestRequestMS)) * time.Millisecond,
		uploadMS:   time.Duration(orDefault(o.UploadMS, RestUploadMS)) * time.Millisecond,
		retryWaits: durations,
		sleep:      time.Sleep,
		now:        time.Now,
	}
}

func orDefault(v, def int64) int64 {
	if v > 0 {
		return v
	}
	return def
}

type tenantToken struct {
	value     string
	expiresAt time.Time
}

type tokenFlight struct {
	done  chan struct{}
	value string
	err   error
}

// The tenant token, with a one-minute safety margin; one request serves everyone waiting for it.
func (r *Rest) tenantToken(ctx context.Context) (string, error) {
	r.mu.Lock()
	if r.token != nil && r.token.expiresAt.After(r.now().Add(time.Minute)) {
		v := r.token.value
		r.mu.Unlock()
		return v, nil
	}
	if f := r.fetching; f != nil {
		r.mu.Unlock()
		select {
		case <-f.done:
			return f.value, f.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	f := &tokenFlight{done: make(chan struct{})}
	r.fetching = f
	r.mu.Unlock()
	f.value, f.err = r.fetchToken(ctx)
	close(f.done)
	r.mu.Lock()
	r.fetching = nil
	r.mu.Unlock()
	return f.value, f.err
}

func (r *Rest) fetchToken(ctx context.Context) (string, error) {
	body := Stringify(newObj2("app_id", r.appID, "app_secret", r.appSecret))
	res, err := r.roundTrip(ctx, http.MethodPost, "/open-apis/auth/v3/tenant_access_token/internal", staticBody("application/json", body), r.requestMS, "")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	var out struct {
		Code              *int64  `json:"code"`
		TenantAccessToken *string `json:"tenant_access_token"`
		Expire            *int64  `json:"expire"`
	}
	_ = json.Unmarshal(data, &out)
	if out.TenantAccessToken == nil || *out.TenantAccessToken == "" {
		var code any = res.StatusCode
		if out.Code != nil {
			code = *out.Code
		}
		return "", fmt.Errorf("取 tenant_access_token 失败：%v", code)
	}
	expire := int64(3600)
	if out.Expire != nil {
		expire = *out.Expire
	}
	r.mu.Lock()
	r.token = &tenantToken{value: *out.TenantAccessToken, expiresAt: r.now().Add(time.Duration(expire) * time.Second)}
	r.mu.Unlock()
	return *out.TenantAccessToken, nil
}

// A body that can be built again, with its content type: a request that meets a dead token is made once more.
type bodyFunc func() (io.Reader, string, error)

func staticBody(contentType, body string) bodyFunc {
	return func() (io.Reader, string, error) { return strings.NewReader(body), contentType, nil }
}

func (r *Rest) roundTrip(ctx context.Context, method, path string, body bodyFunc, timeout time.Duration, bearer string) (*http.Response, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	rd, contentType, err := body()
	if err != nil {
		cancel()
		return nil, err
	}
	req, err := http.NewRequestWithContext(reqCtx, method, r.base+path, rd)
	if err != nil {
		cancel()
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := r.client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	res.Body = &bodyWithCancel{Reader: res.Body, cancel: cancel}
	return res, nil
}

// bodyWithCancel keeps the request's deadline on the body: a download that stalls is cut off too.
type bodyWithCancel struct {
	io.Reader
	cancel context.CancelFunc
}

func (b *bodyWithCancel) Close() error {
	b.cancel()
	if c, ok := b.Reader.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// Feishu's codes for a tenant token it rejects: one it never issued, and one that ran out.
var deadTokenCodes = map[int64]bool{99991663: true, 99991664: true}

// transportFailure is a call that never got an answer; a timeout is not one, it is the caller's answer.
func transportFailure(err error) bool {
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) && ne.Timeout() {
		return false
	}
	return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// send makes the call. `retriable` is false for an upload: a second attempt at a large body is the sender's
// decision. A token Feishu rejects gets itself and the call one fresh try, and no more.
func (r *Rest) send(ctx context.Context, method, path string, body bodyFunc, timeout time.Duration, retriable, freshToken bool) (*http.Response, error) {
	for tries := 0; ; tries++ {
		bearer, err := r.tenantToken(ctx)
		if err != nil {
			return nil, err
		}
		res, err := r.roundTrip(ctx, method, path, body, timeout, bearer)
		if err != nil {
			if !retriable || tries >= len(r.retryWaits) || !transportFailure(err) {
				return nil, err
			}
			r.sleep(r.wait(tries))
			continue
		}
		if retriable && (res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500) && tries < len(r.retryWaits) {
			res.Body.Close()
			r.sleep(r.wait(tries))
			continue
		}
		if !freshToken {
			code, ok := r.peekCode(res)
			if res.StatusCode == http.StatusUnauthorized || (ok && deadTokenCodes[code]) {
				res.Body.Close()
				r.mu.Lock()
				r.token = nil
				r.mu.Unlock()
				return r.send(ctx, method, path, body, timeout, retriable, true)
			}
		}
		return res, nil
	}
}

// peekCode reads a JSON answer's `code`, leaving the body readable: all of it when it is short, the start when
// it is a long one (a download with a JSON content type).
func (r *Rest) peekCode(res *http.Response) (int64, bool) {
	if !strings.Contains(res.Header.Get("content-type"), "json") {
		return 0, false
	}
	limit := int64(64 * 1024)
	if res.StatusCode >= 300 {
		limit = 1 << 20
	}
	prefix, _ := io.ReadAll(io.LimitReader(res.Body, limit))
	var body struct {
		Code *int64 `json:"code"`
	}
	ok := json.Unmarshal(prefix, &body) == nil && body.Code != nil
	var code int64
	if ok {
		code = *body.Code
	}
	// The prefix reader is no io.Closer: closing it must still close the body it peeked from, which is what
	// releases the connection and the request's deadline.
	rest := res.Body
	res.Body = &bodyWithCancel{Reader: io.MultiReader(bytes.NewReader(prefix), rest), cancel: func() { _ = rest.Close() }}
	return code, ok
}

func (r *Rest) wait(tries int) time.Duration {
	jitter := 1 + (rand.Float64()-0.5)*0.4
	return time.Duration(math.Round(float64(r.retryWaits[tries]) * jitter))
}

// Get fetches `path` (it starts with "/open-apis/"; the base and the bearer are this adapter's, so a token can
// only ever be sent to Feishu). `timeoutMS` 0 is the request default. `ctx` ends the request early, body included.
func (r *Rest) Get(ctx context.Context, path string, timeoutMS int64) (*http.Response, error) {
	timeout := r.requestMS
	if timeoutMS > 0 {
		timeout = time.Duration(timeoutMS) * time.Millisecond
	}
	return r.send(ctx, http.MethodGet, path, staticBody("", ""), timeout, true, false)
}

// PostForm sends a multipart body that is written as the request goes out, not into memory first. `open`
// has the upload's own time to run, before each attempt's request: when it fails no request is made, and
// what it opened is released once that attempt's body has been written.
func (r *Rest) PostForm(ctx context.Context, path string, open func() (write func(w *multipart.Writer) error, release func(), err error)) (*http.Response, error) {
	build := func() (io.Reader, string, error) {
		write, release, err := openWithin(ctx, r.uploadMS, open)
		if err != nil {
			return nil, "", err
		}
		pr, pw := io.Pipe()
		w := multipart.NewWriter(pw)
		go func() {
			err := write(w)
			if err == nil {
				err = w.Close() // the ending boundary: without it Feishu reads a body that stops short
			}
			release()
			pw.CloseWithError(err)
		}()
		return pr, w.FormDataContentType(), nil
	}
	return r.send(ctx, http.MethodPost, path, build, r.uploadMS, false, false)
}

// openWithin gives open as long as the upload may take: a file on a mount that has gone away, a FIFO no one
// writes to, must not hold the upload for good. What open yields after that is released.
func openWithin(ctx context.Context, wait time.Duration, open func() (write func(w *multipart.Writer) error, release func(), err error)) (func(w *multipart.Writer) error, func(), error) {
	type outcome struct {
		write   func(w *multipart.Writer) error
		release func()
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		write, release, err := open()
		done <- outcome{write, release, err}
	}()
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	select {
	case got := <-done:
		return got.write, got.release, got.err
	case <-bounded.Done():
		go func() {
			if got := <-done; got.release != nil {
				got.release()
			}
		}()
		return nil, nil, bounded.Err()
	}
}

func (r *Rest) PostJSON(ctx context.Context, path string, body any) (*http.Response, error) {
	return r.send(ctx, http.MethodPost, path, staticBody("application/json", Stringify(body)), r.requestMS, true, false)
}

func (r *Rest) Delete(ctx context.Context, path string) (*http.Response, error) {
	return r.send(ctx, http.MethodDelete, path, staticBody("application/json", "{}"), r.requestMS, true, false)
}
