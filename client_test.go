package shop2topup_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	shop2topup "github.com/shop2topup/sdk-go"
	"github.com/shop2topup/sdk-go/internal/errgen"
)

func TestNewBadKeyIsInvalidAPIKeyFormatBeforeAnyRequest(t *testing.T) {
	ft := newFake()
	for _, bad := range []string{"not-a-key", "a.b.c", ".secret", "keyid.", "key id.secret"} {
		c := shop2topup.New(bad, shop2topup.WithHTTPClient(&http.Client{Transport: ft}))
		e := wantCode(t, c.Err(), shop2topup.CodeInvalidAPIKeyFormat)
		eq(t, e.Action, shop2topup.ActionFixInput, "action")
		eq(t, e.Retryable, false, "retryable")
		eq(t, e.Status, 0, "status")
		if len(bad) > 3 && strings.Contains(e.Message, bad) {
			t.Fatal("message echoes the key")
		}
		_, err := c.Account.Get(ctx)
		wantCode(t, err, shop2topup.CodeInvalidAPIKeyFormat)
		_, err = c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000"})
		wantCode(t, err, shop2topup.CodeInvalidAPIKeyFormat)
		it := c.Orders.ListAll(ctx, nil)
		eq(t, it.Next(), false, "iterator stops")
		wantCode(t, it.Err(), shop2topup.CodeInvalidAPIKeyFormat)
		if strings.Contains(fmt.Sprintf("%v %+v %#v %s", c, c, c, c), "key id") {
			t.Fatal("bad key printed")
		}
	}
	eq(t, len(ft.Calls()), 0, "no HTTP request")
}

func TestNewBadOptionIsPlainError(t *testing.T) {
	c := shop2topup.New(testKey, shop2topup.WithTimeout(0))
	if c.Err() == nil {
		t.Fatal("want error")
	}
	var e *shop2topup.Error
	eq(t, errors.As(c.Err(), &e), false, "not a *shop2topup.Error")
	c2 := shop2topup.New(testKey, shop2topup.WithBaseURL("ftp://x"))
	if c2.Err() == nil {
		t.Fatal("want base URL error")
	}
}

func TestNewEnvKeyAndBaseURLTrimmedDefault(t *testing.T) {
	t.Setenv("SHOP2TOPUP_API_KEY", testKey)
	t.Setenv("SHOP2TOPUP_BASE_URL", "")
	a := shop2topup.New("")
	if a.Err() != nil {
		t.Fatal(a.Err())
	}
	eq(t, a.KeyID(), testKeyID, "keyId")
	eq(t, a.BaseURL(), shop2topup.DefaultBaseURL, "default base")
	eq(t, shop2topup.DefaultBaseURL, "https://shop2topup.com/api/endpoints/v1", "default value")
	t.Setenv("SHOP2TOPUP_BASE_URL", "http://127.0.0.1:5402/endpoints/v1///")
	eq(t, shop2topup.New("").BaseURL(), "http://127.0.0.1:5402/endpoints/v1", "env base trimmed")
	eq(t, shop2topup.New(testKey, shop2topup.WithBaseURL("https://x.test/v1/")).BaseURL(), "https://x.test/v1", "option base trimmed")
	eq(t, shop2topup.New("  "+testKey+"\n").Err() == nil, true, "key trimmed")
}

func TestHeadersOnEveryRequest(t *testing.T) {
	ft := newFake(
		jsonR(200, map[string]any{"success": true, "account": map[string]any{"email": "a@b.c", "wallet": "1.000000"}}),
		jsonR(200, map[string]any{"success": true, "data": map[string]any{"player_id": "1", "player_name": "P"}}),
	)
	c := newClient(t, ft, nil, shop2topup.WithUserAgent("my-shop/2.1"))
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1, PlayerID: "1"}); err != nil {
		t.Fatal(err)
	}
	get, post := ft.Calls()[0], ft.Calls()[1]
	eq(t, get.Header.Get("Authorization"), "Bearer "+testKey, "authorization")
	eq(t, get.Header.Get("Accept"), "application/json", "accept")
	if !regexp.MustCompile(`^shop2topup-go/1\.0\.0 \(go/[0-9][^)]*\) my-shop/2\.1$`).MatchString(get.Header.Get("User-Agent")) {
		t.Fatalf("user agent %q", get.Header.Get("User-Agent"))
	}
	eq(t, get.Header.Get("Content-Type"), "", "no content type on GET")
	eq(t, post.Header.Get("Content-Type"), "application/json", "content type on POST")
	eq(t, post.Header.Get("Authorization"), "Bearer "+testKey, "authorization on POST")
}

func TestRedirectIsNeverFollowed(t *testing.T) {
	var evilHits atomic.Int32
	evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { evilHits.Add(1) }))
	defer evil.Close()
	var apiHits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits.Add(1)
		http.Redirect(w, r, evil.URL+"/steal", http.StatusFound)
	}))
	defer api.Close()

	// Default client and an injected client that would follow redirects: both refuse.
	for _, opts := range [][]shop2topup.Option{nil, {shop2topup.WithHTTPClient(&http.Client{})}} {
		c := shop2topup.New(testKey, append(opts, shop2topup.WithBaseURL(api.URL+"/v1"))...)
		_, err := c.Account.Get(ctx)
		e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
		eq(t, e.Status, 302, "status")
	}
	eq(t, apiHits.Load(), int32(2), "one call per client")
	eq(t, evilHits.Load(), int32(0), "the redirect target was never called")
}

func TestKeyNeverLeaksFromClientDumps(t *testing.T) {
	c := newClient(t, newFake(), nil, shop2topup.WithWebhookSecret("whsec_do_not_print_0123"))
	dumps := []string{
		c.String(), fmt.Sprint(c), fmt.Sprintf("%v|%+v|%#v|%s|%q", c, c, c, c, c), fmt.Sprintf("%v %+v %#v", *c, *c, *c),
		fmt.Sprintf("%v %+v %#v", c.Orders, c.Catalog, c.Webhooks), fmt.Sprintf("%+v %#v", *c.Orders, *c.Webhooks),
		fmt.Sprintf("%+v %#v", *c.Account, *c.Players),
	}
	for _, d := range dumps {
		if strings.Contains(d, testSecret) || strings.Contains(d, "whsec_do_not_print_0123") {
			t.Fatalf("secret leaked in: %s", d)
		}
	}
	if !strings.Contains(c.String(), testKeyID) || !strings.Contains(c.String(), "****") {
		t.Fatalf("String: %s", c.String())
	}
}

func TestKeyNeverLeaksIntoErrorText(t *testing.T) {
	echo := "upstream said: Authorization: Bearer " + testKey + " (secret " + testSecret + ")"
	ft := newFake(
		textR(400, echo),
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "INVALID_API_KEY", "message": "bad key " + testKey, "action": "FIX_INPUT", "retryable": false, "retry_after": nil, "details": map[string]any{"seen": testSecret}}}),
		netErr("dial failed for "+testKey), netErr("dial failed for "+testKey), netErr("dial failed for "+testKey),
	)
	c := newClient(t, ft, nil)
	var errs []*shop2topup.Error
	for i := 0; i < 3; i++ {
		_, err := c.Account.Get(ctx)
		errs = append(errs, asErr(t, err))
	}
	codes := []string{errs[0].Code, errs[1].Code, errs[2].Code}
	eq(t, strings.Join(codes, ","), "UNEXPECTED_RESPONSE,INVALID_API_KEY,CONNECTION_ERROR", "codes")
	for _, e := range errs {
		dumps := []string{e.Error(), e.Message, fmt.Sprintf("%v|%+v|%#v|%s", e, e, e, e), fmt.Sprintf("%+v", *e), string(e.Raw), fmt.Sprint(e.Details)}
		for _, d := range dumps {
			if strings.Contains(d, testSecret) {
				t.Fatalf("secret leaked (%s): %s", e.Code, d)
			}
		}
	}
	if !strings.Contains(errs[0].Details["body"].(string), "****") {
		t.Fatal("body not masked")
	}
}

func TestNewOrderIDIsUUIDv4(t *testing.T) {
	a, b := shop2topup.NewOrderID(), shop2topup.NewOrderID()
	if !uuidV4.MatchString(a) || !uuidV4.MatchString(b) {
		t.Fatalf("not UUID v4: %s %s", a, b)
	}
	if a == b {
		t.Fatal("ids repeat")
	}
	eq(t, shop2topup.Version, "1.0.0", "version")
}

func TestErrorCodesFileMatchesCatalog(t *testing.T) {
	in, err := os.ReadFile(specPath("error-catalog.json"))
	if err != nil {
		t.Skipf("spec/error-catalog.json not found next to the module (%v)", err)
	}
	want, err := errgen.Generate(in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("error_codes.go")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("error_codes.go is out of date with spec/error-catalog.json: run go generate ./...")
	}
	// Every SDK-made code carries the contract's action and retryable.
	for code, wantAction := range map[string]string{
		shop2topup.CodeConnectionError: "RETRY_SOON", shop2topup.CodeTimeout: "RETRY_SOON", shop2topup.CodeUnexpectedResponse: "RETRY_LATER",
		shop2topup.CodeWaitTimeout: "CHECK_ORDER", shop2topup.CodeWebhookSecretMissing: "FIX_INPUT",
	} {
		e, ok := shop2topup.LookupCode(code)
		eq(t, ok, true, code)
		eq(t, e.Action, wantAction, code)
		eq(t, e.SDK, true, code+" sdk")
	}
	eq(t, len(shop2topup.ErrorCatalog()), 53, "catalog size")
}

func TestClientConcurrentUse(t *testing.T) {
	ok := jsonR(200, accountBody)
	ft := newFake(repeat(ok, 20)...)
	c := newClient(t, ft, nil)
	done := make(chan error, 20)
	for i := 0; i < 20; i++ {
		go func() { _, err := c.Account.Get(ctx); done <- err }()
	}
	for i := 0; i < 20; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}
