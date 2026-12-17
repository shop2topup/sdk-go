package shop2topup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	bodySnippet  = 500
	maxBodyBytes = 16 << 20
)

// core holds the key and the HTTP settings. It never prints them (see Format).
type core struct {
	apiKey        string
	secretPart    string
	keyID         string
	baseURL       string
	timeout       time.Duration
	maxRetries    int
	maxRetryWait  time.Duration
	webhookSecret string
	userAgent     string
	http          *http.Client
	now           func() time.Time
	sleep         func(context.Context, time.Duration) error
	// lists is nil when WithCatalogCache(0).
	lists *listCache
}

// Format keeps the key and the webhook secret out of every fmt verb.
func (c *core) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte("shop2topup.core(keyId=" + c.keyID + ", apiKey=****)"))
}

// GoString is masked like Format.
func (c *core) GoString() string { return "shop2topup.core(keyId=" + c.keyID + ", apiKey=****)" }

func runtimeTag() string {
	return "go/" + strings.TrimPrefix(runtime.Version(), "go")
}

func (c *core) clock() time.Time {
	if c.now == nil {
		return time.Now()
	}
	return c.now()
}

// redact replaces the key, its secret part and the configured webhook secret with **** in
// text that leaves the SDK (SDK_CONTRACT.md §10.9, §10.18).
func (c *core) redact(text string) string {
	if c.apiKey != "" {
		text = strings.ReplaceAll(text, c.apiKey, "****")
	}
	if len(c.secretPart) >= 4 {
		text = strings.ReplaceAll(text, c.secretPart, "****")
	}
	if len(c.webhookSecret) >= 4 {
		text = strings.ReplaceAll(text, c.webhookSecret, "****")
	}
	return text
}

// uncertainOutcome: the attempt may have reached the server and created an order
// (SDK_CONTRACT.md §10.17): a transport error, TIMEOUT, UNEXPECTED_RESPONSE or any 5xx.
func uncertainOutcome(e *Error) bool {
	switch e.Code {
	case CodeConnectionError, CodeTimeout, CodeUnexpectedResponse:
		return true
	}
	return e.Status >= 500
}

type request struct {
	method string
	path   string
	query  url.Values
	// body is serialised once by the caller so every attempt sends the same bytes.
	body []byte
	// noRetry429: inside Wait / WaitMany / ListAll a 429 goes back to the poll loop at once.
	noRetry429 bool
	// once: a single attempt, whatever maxRetries says.
	once bool
	// sawUncertain, when set, is turned true as soon as one attempt has an uncertain outcome
	// (uncertainOutcome). Buy reads it to apply SDK_CONTRACT.md §10.17.
	sawUncertain *bool
}

// do sends the request with the retry rules of SDK_CONTRACT.md §5 and returns the parsed
// JSON object of a 2xx answer.
func (c *core) do(ctx context.Context, r request) (object, []byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	target := c.baseURL + r.path
	if len(r.query) > 0 {
		target += "?" + r.query.Encode()
	}
	retries := 0
	for {
		obj, raw, err := c.attempt(ctx, target, r)
		if err == nil {
			return obj, raw, nil
		}
		var e *Error
		if !errors.As(err, &e) {
			return nil, nil, err
		}
		if r.sawUncertain != nil && uncertainOutcome(e) {
			*r.sawUncertain = true
		}
		delay, ok := c.retryDelay(e, retries+1, !r.noRetry429)
		if !ok || r.once || retries >= c.maxRetries {
			return nil, nil, e
		}
		retries++
		if serr := c.sleep(ctx, delay); serr != nil {
			return nil, nil, serr
		}
	}
}

// retryDelay: how long to wait before retry n (1-based), or false when not retried.
//   - transport failure / TIMEOUT → 0.5 s × 2^(n-1) + up to 250 ms jitter;
//   - any 3xx (UNEXPECTED_RESPONSE, §10.18) → never;
//   - UNEXPECTED_RESPONSE below 500 → never, except a 429 with a Retry-After (§10.18);
//   - a RetryAfter above maxRetryWait → never;
//   - HTTP 5xx → the server's RetryAfter when given, else the back-off;
//   - Retryable with a RetryAfter → RetryAfter + jitter (429 buckets, PLAYER_BUSY);
//   - everything else → never.
func (c *core) retryDelay(e *Error, n int, allow429 bool) (time.Duration, bool) {
	if e.Status == 429 && !allow429 {
		return 0, false
	}
	if e.Code == CodeConnectionError || e.Code == CodeTimeout {
		return backoff(n), true
	}
	if e.Status >= 300 && e.Status < 400 {
		return 0, false
	}
	// §10.18 (amended): UNEXPECTED_RESPONSE below 500 is never retried, except a 429 (a proxy
	// rate limit without our envelope) whose Retry-After is within maxRetryWait (checked below).
	if e.Code == CodeUnexpectedResponse && e.Status < 500 && e.Status != 429 {
		return 0, false
	}
	if e.RetryAfter != nil && *e.RetryAfter > c.maxRetryWait {
		return 0, false
	}
	if e.Status >= 500 {
		if e.RetryAfter != nil {
			return *e.RetryAfter + jitter(), true
		}
		return backoff(n), true
	}
	if e.Retryable && e.RetryAfter != nil {
		return *e.RetryAfter + jitter(), true
	}
	return 0, false
}

func backoff(n int) time.Duration {
	return 500*time.Millisecond*time.Duration(1<<uint(n-1)) + jitter()
}

func jitter() time.Duration { return time.Duration(rand.IntN(251)) * time.Millisecond }

func (c *core) attempt(ctx context.Context, target string, r request) (object, []byte, error) {
	actx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(actx, r.method, target, body)
	if err != nil {
		return nil, nil, sdkError(CodeConnectionError, "Could not build the request: "+c.redact(err.Error()))
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if r.method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	where := r.method + " " + r.path

	res, err := c.http.Do(req)
	var text []byte
	redirected := false
	if err == nil {
		// §10.18: a 3xx is decided from the status alone. Its body is only a diagnostic snippet,
		// so a failed read of it is still UNEXPECTED_RESPONSE (never a retried transport error).
		redirected = res.StatusCode >= 300 && res.StatusCode < 400
		var rerr error
		text, rerr = io.ReadAll(io.LimitReader(res.Body, maxBodyBytes))
		_ = res.Body.Close()
		if !redirected {
			err = rerr
		} else if ctx.Err() != nil {
			// The caller's ctx ended: same answer as on every other path (Buy makes it CANCELLED).
			return nil, nil, ctx.Err()
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if errors.Is(actx.Err(), context.DeadlineExceeded) {
			e := sdkError(CodeTimeout, fmt.Sprintf("No answer from the Shop2Topup API within %s (%s).", c.timeout, where))
			e.cause = context.DeadlineExceeded
			return nil, nil, e
		}
		safeErr := c.redact(err.Error())
		e := sdkError(CodeConnectionError, "Could not reach the Shop2Topup API ("+where+"): "+safeErr)
		// Never the original: a transport's text can quote the request (and its key).
		e.cause = &redactedError{msg: safeErr, orig: err}
		return nil, nil, e
	}

	status := res.StatusCode
	headerRetryAfter := parseRetryAfterHeader(res.Header.Get("Retry-After"), c.clock())

	// Any 3xx is UNEXPECTED_RESPONSE whatever its body (§10.7, §10.18): a JSON envelope inside
	// a redirect is never read as an API refusal (e.g. a DUPLICATE_ORDER that would trigger a read).
	if redirected {
		return nil, nil, c.unexpected(status, c.redact(string(text)), headerRetryAfter,
			fmt.Sprintf("the API answered a redirect (HTTP %d), which the SDK does not follow; check the base URL", status))
	}

	// The body is parsed from the exact bytes received: redaction never alters a body parsed into
	// models (§10.18) — a secret-looking substring inside an order UUID must come back unchanged.
	var obj object
	parsed := false
	trimmed := strings.TrimSpace(string(text))
	if trimmed != "" && json.Valid([]byte(trimmed)) {
		parsed = true
		if o, ok := asObject(json.RawMessage(trimmed)); ok {
			obj = o
		}
	}
	if status >= 200 && status < 300 && obj != nil {
		if v, ok := asBool(obj["success"]); !ok || v {
			return obj, []byte(trimmed), nil
		}
	}
	// Error path only: everything that goes into the error is redacted.
	if obj != nil {
		if e := errorFromBody(obj, []byte(trimmed), status, headerRetryAfter); e != nil {
			c.redactError(e)
			return nil, nil, e
		}
	}
	why := "the body is not JSON"
	if parsed {
		why = "the JSON is not the documented shape"
	}
	return nil, nil, c.unexpected(status, c.redact(string(text)), headerRetryAfter, why)
}

// redactError redacts an error built from a server body: Message, every string in Details
// (keys included) and Raw. Raw stays valid JSON: the text-redacted bytes when they still parse,
// else the redacted decoded value re-encoded.
func (c *core) redactError(e *Error) {
	e.Message = c.redact(e.Message)
	if d, ok := c.redactAny(e.Details).(map[string]any); ok {
		e.Details = d
	}
	if len(e.Raw) == 0 {
		return
	}
	if safe := []byte(c.redact(string(e.Raw))); json.Valid(safe) {
		e.Raw = json.RawMessage(safe)
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c.redactAny(decodeAny(e.Raw))); err != nil {
		e.Raw = nil
		return
	}
	e.Raw = json.RawMessage(bytes.TrimSpace(buf.Bytes()))
}

// redactAny applies redact to every string (map keys included) of a decoded JSON value.
func (c *core) redactAny(v any) any {
	switch t := v.(type) {
	case string:
		return c.redact(t)
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = c.redactAny(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[c.redact(k)] = c.redactAny(x)
		}
		return out
	}
	return v
}

// unexpected is UNEXPECTED_RESPONSE with the first 500 characters of the body; the caller
// passes it already redacted.
func (c *core) unexpected(status int, safeText string, retryAfter *time.Duration, why string) *Error {
	e := sdkError(CodeUnexpectedResponse, fmt.Sprintf("Unexpected answer from the Shop2Topup API (HTTP %d): %s.", status, why))
	e.Status = status
	e.RetryAfter = retryAfter
	e.Details = map[string]any{"body": firstRunes(safeText, bodySnippet)}
	return e
}

// shapeError is UNEXPECTED_RESPONSE for a 2xx body without the documented shape. raw is the
// exact body (§10.18): only the snippet put into the error is redacted.
func (c *core) shapeError(raw []byte, why string) *Error {
	return c.unexpected(200, c.redact(string(raw)), nil, why)
}

func firstRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// parseRetryAfterHeader reads delta-seconds or an HTTP date.
func parseRetryAfterHeader(v string, now time.Time) *time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	if d := parseSeconds(v); d != nil {
		return d
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return nil
	}
	d := at.Sub(now)
	if d < 0 {
		d = 0
	}
	d = d.Round(time.Second)
	return &d
}
