package shop2topup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

// specPath is the path of a spec file: spec/ sits next to the module in the public sdk-go repo,
// one level up in the source repo.
func specPath(name string) string {
	local := filepath.Join("spec", name)
	if _, err := os.Stat(local); err == nil {
		return local
	}
	return filepath.Join("..", "spec", name)
}

const (
	testBase   = "https://api.test/endpoints/v1"
	testKeyID  = "kid_test01"
	testSecret = "S3cretPart_9f8e7d6c5b4a3210"
	testKey    = testKeyID + "." + testSecret
)

// call is one request seen by the fake transport.
type call struct {
	Method string
	URL    string
	Path   string
	Header http.Header
	Body   string
}

// responder answers one call: a response, a transport error, or a hang until the request's
// context ends.
type responder func(c *call, req *http.Request) (*http.Response, error)

// fakeTransport replays scripted responders in order and records every call.
type fakeTransport struct {
	mu    sync.Mutex
	calls []*call
	queue []responder
}

func newFake(rs ...responder) *fakeTransport { return &fakeTransport{queue: rs} }

func (f *fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		_ = req.Body.Close()
	}
	c := &call{Method: req.Method, URL: req.URL.String(), Header: req.Header.Clone(), Body: string(body)}
	c.Path = strings.TrimPrefix(strings.SplitN(c.URL, "?", 2)[0], testBase)
	f.mu.Lock()
	f.calls = append(f.calls, c)
	if len(f.queue) == 0 {
		f.mu.Unlock()
		return nil, fmt.Errorf("fake transport: unexpected call %s %s", req.Method, req.URL)
	}
	r := f.queue[0]
	f.queue = f.queue[1:]
	f.mu.Unlock()
	return r(c, req)
}

func (f *fakeTransport) Calls() []*call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*call(nil), f.calls...)
}

func resp(req *http.Request, status int, body string, headers map[string]string) *http.Response {
	h := http.Header{}
	for k, v := range headers {
		h.Set(k, v)
	}
	return &http.Response{
		StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, ContentLength: int64(len(body)),
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// jsonR answers status with body as JSON.
func jsonR(status int, body any, headers ...string) responder {
	return func(_ *call, req *http.Request) (*http.Response, error) {
		h := map[string]string{"Content-Type": "application/json"}
		for i := 0; i+1 < len(headers); i += 2 {
			h[headers[i]] = headers[i+1]
		}
		return resp(req, status, mustJSON(body), h), nil
	}
}

// textR answers status with a text body.
func textR(status int, body string, headers ...string) responder {
	return func(_ *call, req *http.Request) (*http.Response, error) {
		h := map[string]string{}
		for i := 0; i+1 < len(headers); i += 2 {
			h[headers[i]] = headers[i+1]
		}
		return resp(req, status, body, h), nil
	}
}

// fnR builds the response from the call.
func fnR(fn func(c *call) responder) responder {
	return func(c *call, req *http.Request) (*http.Response, error) { return fn(c)(c, req) }
}

func netErr(msg string) responder {
	return func(*call, *http.Request) (*http.Response, error) { return nil, errors.New(msg) }
}

func hang() responder {
	return func(_ *call, req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
}

func repeat(r responder, n int) []responder {
	out := make([]responder, n)
	for i := range out {
		out[i] = r
	}
	return out
}

// fakeClock: Sleep advances Now at once and records each duration.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)}
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	f.mu.Lock()
	f.sleeps = append(f.sleeps, d)
	f.now = f.now.Add(d)
	f.mu.Unlock()
	return ctx.Err()
}

func (f *fakeClock) Sleeps() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]time.Duration(nil), f.sleeps...)
}

func newClient(t *testing.T, ft *fakeTransport, clk *fakeClock, opts ...shop2topup.Option) *shop2topup.Client {
	t.Helper()
	if clk == nil {
		clk = newClock()
	}
	all := append([]shop2topup.Option{
		shop2topup.WithBaseURL(testBase),
		shop2topup.WithHTTPClient(&http.Client{Transport: ft}),
		shop2topup.WithClock(clk.Now),
		shop2topup.WithSleep(clk.Sleep),
	}, opts...)
	c := shop2topup.New(testKey, all...)
	if err := c.Err(); err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// errBody is a server error body; extra keys go inside error.
func errBody(code string, extra map[string]any) map[string]any {
	e := map[string]any{"code": code, "message": code + " message", "action": "FIX_INPUT", "retryable": false, "retry_after": nil}
	for k, v := range extra {
		e[k] = v
	}
	return map[string]any{"success": false, "error": e}
}

func orderRaw(over map[string]any) map[string]any {
	o := map[string]any{
		"order_id": "0b6f3c2e-6a51-4d7e-9a43-1f2d3c4b5a69", "status": "pending", "player_id": "123456789",
		"player_name": "ProGamer99", "subcategory_name": "FF 100 Diamonds", "quantity": 1,
		"charged_amount": "0.950000", "currency": "USD", "created_at": "2026-12-02T10:00:00Z", "completed_at": nil,
	}
	for k, v := range over {
		o[k] = v
	}
	return o
}

// asErr asserts err is a *shop2topup.Error and returns it.
func asErr(t *testing.T, err error) *shop2topup.Error {
	t.Helper()
	var e *shop2topup.Error
	if !errors.As(err, &e) {
		t.Fatalf("want *shop2topup.Error, got %T: %v", err, err)
	}
	return e
}

func wantCode(t *testing.T, err error, code string) *shop2topup.Error {
	t.Helper()
	if err == nil {
		t.Fatalf("want error %s, got nil", code)
	}
	e := asErr(t, err)
	if e.Code != code {
		t.Fatalf("want code %s, got %s (%v)", code, e.Code, e)
	}
	return e
}

func eq[T comparable](t *testing.T, got, want T, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func between(t *testing.T, d, lo, hi time.Duration) {
	t.Helper()
	if d < lo || d > hi {
		t.Fatalf("duration %v not in [%v, %v]", d, lo, hi)
	}
}

func bodyMap(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	return m
}
