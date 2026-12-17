package shop2topup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// Version of this SDK.
const Version = "1.1.0"

// DefaultBaseURL is the production API.
const DefaultBaseURL = "https://shop2topup.com/api/endpoints/v1"

var (
	// <keyId>.<secret>: one dot, both parts non-empty, printable ASCII without spaces.
	apiKeyRe = regexp.MustCompile(`^[\x21-\x2D\x2F-\x7E]+\.[\x21-\x2D\x2F-\x7E]+$`)
	// Any UUID version (hex, 8-4-4-4-12).
	uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// Option configures New.
type Option func(*config) error

type config struct {
	baseURL       string
	baseURLSet    bool
	timeout       time.Duration
	maxRetries    int
	maxRetryWait  time.Duration
	catalogCache  time.Duration
	webhookSecret string
	userAgent     string
	httpClient    *http.Client
	now           func() time.Time
	sleep         func(context.Context, time.Duration) error
}

// WithBaseURL sets the API base URL. Default: env SHOP2TOPUP_BASE_URL, else DefaultBaseURL.
func WithBaseURL(u string) Option {
	return func(c *config) error { c.baseURL = u; c.baseURLSet = true; return nil }
}

// WithTimeout sets the limit of one HTTP attempt. Default 30 s.
func WithTimeout(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return errors.New("shop2topup: WithTimeout needs a positive duration")
		}
		c.timeout = d
		return nil
	}
}

// WithMaxRetries sets the extra attempts after the first. Default 2 (3 attempts at most).
func WithMaxRetries(n int) Option {
	return func(c *config) error {
		if n < 0 {
			return errors.New("shop2topup: WithMaxRetries needs n >= 0")
		}
		c.maxRetries = n
		return nil
	}
}

// WithMaxRetryWait sets the longest server retry_after the SDK sleeps through on its own;
// a longer one is returned at once. Default 30 s.
func WithMaxRetryWait(d time.Duration) Option {
	return func(c *config) error {
		if d < 0 {
			return errors.New("shop2topup: WithMaxRetryWait needs a duration >= 0")
		}
		c.maxRetryWait = d
		return nil
	}
}

// WithCatalogCache sets how long Catalog.Games, Categories, Packs and Find reuse a loaded list.
// Default 5 minutes. 0 = ask the API on every call (it allows 2 calls a minute per list).
// Catalog.Price is always live.
func WithCatalogCache(d time.Duration) Option {
	return func(c *config) error {
		if d < 0 {
			return errors.New("shop2topup: WithCatalogCache needs a duration >= 0")
		}
		c.catalogCache = d
		return nil
	}
}

// WithWebhookSecret sets the secret used by Client.Webhooks.Verify when none is passed.
func WithWebhookSecret(secret string) Option {
	return func(c *config) error { c.webhookSecret = secret; return nil }
}

// WithUserAgent appends text to the SDK's own User-Agent.
func WithUserAgent(ua string) Option {
	return func(c *config) error { c.userAgent = strings.TrimSpace(ua); return nil }
}

// WithHTTPClient sets the HTTP client (for proxies, tests, custom transports). The SDK uses a
// copy whose CheckRedirect refuses every redirect.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *config) error {
		if hc == nil {
			return errors.New("shop2topup: WithHTTPClient needs a non-nil client")
		}
		c.httpClient = hc
		return nil
	}
}

// WithClock replaces time.Now (for tests).
func WithClock(now func() time.Time) Option {
	return func(c *config) error {
		if now == nil {
			return errors.New("shop2topup: WithClock needs a function")
		}
		c.now = now
		return nil
	}
}

// WithSleep replaces the SDK's sleep (for tests). It must return ctx.Err() when ctx ends.
func WithSleep(sleep func(ctx context.Context, d time.Duration) error) Option {
	return func(c *config) error {
		if sleep == nil {
			return errors.New("shop2topup: WithSleep needs a function")
		}
		c.sleep = sleep
		return nil
	}
}

// Client is the Shop2Topup Reseller API client. It is safe for concurrent use.
type Client struct {
	Account  *AccountService
	Catalog  *CatalogService
	Players  *PlayersService
	Orders   *OrdersService
	Webhooks *WebhooksService

	core *core
	err  error
}

// New makes a client. apiKey is "<keyId>.<secret>" from the reseller panel; "" reads env
// SHOP2TOPUP_API_KEY. Server-side only.
//
// New never fails loudly so it can be used in one line: a bad key or option is kept and
// returned by Err() and by every call (a bad key is a *Error with CodeInvalidAPIKeyFormat,
// a bad option a plain error). No request is ever sent by a client with an error.
func New(apiKey string, opts ...Option) *Client {
	cl := &Client{}
	cl.core, cl.err = newCore(apiKey, opts)
	if cl.core == nil {
		cl.core = &core{}
	}
	cl.Account = &AccountService{c: cl.core, err: cl.err}
	cl.Catalog = &CatalogService{c: cl.core, err: cl.err}
	cl.Players = &PlayersService{c: cl.core, err: cl.err}
	cl.Orders = &OrdersService{c: cl.core, err: cl.err}
	cl.Webhooks = &WebhooksService{c: cl.core}
	return cl
}

func newCore(apiKey string, opts []Option) (*core, error) {
	if apiKey == "" {
		apiKey = os.Getenv("SHOP2TOPUP_API_KEY")
	}
	key := strings.TrimSpace(apiKey)
	if !apiKeyRe.MatchString(key) {
		msg := "The API key does not look like <keyId>.<secret> (one dot, both parts non-empty, no spaces)."
		if apiKey == "" {
			msg = "No API key: pass it to New or set SHOP2TOPUP_API_KEY. It looks like <keyId>.<secret>."
		}
		return nil, sdkError(CodeInvalidAPIKeyFormat, msg)
	}

	cfg := &config{timeout: 30 * time.Second, maxRetries: 2, maxRetryWait: 30 * time.Second, catalogCache: 5 * time.Minute}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(cfg); err != nil {
			return nil, err
		}
	}
	base := cfg.baseURL
	if !cfg.baseURLSet {
		base = os.Getenv("SHOP2TOPUP_BASE_URL")
	}
	if base == "" {
		base = DefaultBaseURL
	}
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("shop2topup: the base URL must be an http(s) URL")
	}

	hc := &http.Client{}
	if cfg.httpClient != nil {
		copied := *cfg.httpClient
		hc = &copied
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.sleep == nil {
		cfg.sleep = realSleep
	}
	ua := "shop2topup-go/" + Version + " (" + runtimeTag() + ")"
	if cfg.userAgent != "" {
		ua += " " + cfg.userAgent
	}
	dot := strings.IndexByte(key, '.')
	var lists *listCache
	if cfg.catalogCache > 0 {
		lists = newListCache(cfg.catalogCache)
	}
	return &core{
		lists:         lists,
		apiKey:        key,
		secretPart:    key[dot+1:],
		keyID:         key[:dot],
		baseURL:       base,
		timeout:       cfg.timeout,
		maxRetries:    cfg.maxRetries,
		maxRetryWait:  cfg.maxRetryWait,
		webhookSecret: cfg.webhookSecret,
		userAgent:     ua,
		http:          hc,
		now:           cfg.now,
		sleep:         cfg.sleep,
	}, nil
}

// Err returns the error kept by New (bad key or option), or nil.
func (c *Client) Err() error { return c.err }

// KeyID is the public half of the key (safe to log); "" when the key was refused.
func (c *Client) KeyID() string { return c.core.keyID }

// BaseURL is the API base URL in use.
func (c *Client) BaseURL() string { return c.core.baseURL }

// String is masked: the key never appears.
func (c *Client) String() string {
	if c == nil {
		return "shop2topup.Client(nil)"
	}
	if c.err != nil {
		return "shop2topup.Client(not usable: " + errorCode(c.err) + ")"
	}
	return "shop2topup.Client(keyId=" + c.core.keyID + ", apiKey=" + c.core.keyID + ".****, baseUrl=" + c.core.baseURL + ")"
}

// GoString is masked like String.
func (c *Client) GoString() string { return c.String() }

// Format prints String for every verb (%v, %+v, %#v, %s, ...).
func (c *Client) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) }

func errorCode(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return "invalid option"
}

// NewOrderID returns a new random order id (UUID v4). Save it in your database, then pass it
// to Orders.Buy; reuse it on every retry of that purchase.
func NewOrderID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("shop2topup: crypto/rand failed: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func realSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
