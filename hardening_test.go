package shop2topup_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

// Fixes of money review B (SDK_CONTRACT.md §10.18, §10.19).

type fakeNetTimeout struct{ msg string }

func (e *fakeNetTimeout) Error() string   { return e.msg }
func (e *fakeNetTimeout) Timeout() bool   { return true }
func (e *fakeNetTimeout) Temporary() bool { return true }

// Item 3: fails if the original transport error (holding the key) is reachable through Unwrap.
func TestTransportCauseIsRedactedThroughUnwrap(t *testing.T) {
	leak := &fakeNetTimeout{msg: "i/o timeout talking to proxy with Authorization: Bearer " + testKey}
	ft := newFake(repeat(func(*call, *http.Request) (*http.Response, error) { return nil, leak }, 3)...)
	c := newClient(t, ft, nil)
	_, err := c.Account.Get(ctx)
	wantCode(t, err, shop2topup.CodeConnectionError)
	n := 0
	for cur := err; cur != nil; cur = errors.Unwrap(cur) {
		n++
		for _, d := range []string{cur.Error(), fmt.Sprintf("%v|%+v|%#v", cur, cur, cur)} {
			if strings.Contains(d, testSecret) {
				t.Fatalf("key reachable through Unwrap (link %d, %T): %s", n, cur, d)
			}
		}
	}
	// net timeout checks still work, on the redacted cause.
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("errors.As(err, *net.Error) with Timeout() true: got %v", ne)
	}
	if strings.Contains(ne.Error(), testSecret) {
		t.Fatalf("net.Error text leaks the key: %s", ne.Error())
	}
	var orig *fakeNetTimeout
	if errors.As(err, &orig) {
		t.Fatal("the unredacted transport error is reachable with errors.As")
	}
}

// Item 4: fails if a configured webhook secret echoed in a response body reaches the error.
func TestWebhookSecretRedactedFromResponseText(t *testing.T) {
	const wh = "whsec_do_not_print_0123"
	ft := newFake(
		jsonR(400, errBody("INVALID_PARAMETER_FORMAT", map[string]any{"message": "bad value " + wh, "details": map[string]any{"seen": wh}})),
		textR(400, "proxy said "+wh),
	)
	c := newClient(t, ft, nil, shop2topup.WithWebhookSecret(wh))
	for i := 0; i < 2; i++ {
		_, err := c.Account.Get(ctx)
		e := asErr(t, err)
		for _, d := range []string{e.Error(), e.Message, string(e.Raw), fmt.Sprint(e.Details), fmt.Sprintf("%v|%+v|%#v", e, *e, e)} {
			if strings.Contains(d, wh) {
				t.Fatalf("webhook secret leaked (%s): %s", e.Code, d)
			}
		}
	}
}

// Item 7: fails if a correctly signed event far in the future passes (time.Sub saturation).
func TestWebhookFarFutureTimestampRefused(t *testing.T) {
	const secret = "whsec_test_far_future"
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	for _, ts := range []string{"2500-01-01T00:00:00.000Z", "2026-12-02T10:06:00.000Z", "1700-01-01T00:00:00.000Z"} {
		body := `{"event":"webhook.test","timestamp":"` + ts + `","data":{"message":"hi"}}`
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		_, err := shop2topup.VerifyWebhook([]byte(body), sig, &shop2topup.VerifyOptions{Secret: secret, Now: now})
		wantCode(t, err, shop2topup.CodeWebhookTimestampTooOld)
	}
	body := `{"event":"webhook.test","timestamp":"2026-12-02T10:04:00.000Z","data":{"message":"hi"}}`
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	if _, err := shop2topup.VerifyWebhook([]byte(body), "sha256="+hex.EncodeToString(mac.Sum(nil)), &shop2topup.VerifyOptions{Secret: secret, Now: now}); err != nil {
		t.Fatalf("4 min ahead is inside the 5 min tolerance: %v", err)
	}
}

// Item 8: fails if Wait / WaitMany poll again when Retry-After reaches past the deadline.
func TestWaitEndsWhenRetryAfterPassesTheDeadline(t *testing.T) {
	ft := newFake(limited(60))
	clk := newClock()
	c := newClient(t, ft, clk, shop2topup.WithMaxRetryWait(65*time.Second))
	_, err := c.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{Timeout: 7 * time.Second})
	e := wantCode(t, err, shop2topup.CodeWaitTimeout)
	eq(t, e.OrderID, waitID, "orderId")
	eq(t, len(ft.Calls()), 1, "no read at the deadline")

	all := ids(3)
	ft2 := newFake(limited(60))
	c2 := newClient(t, ft2, newClock())
	res, err := c2.Orders.WaitMany(ctx, all, &shop2topup.WaitOptions{Timeout: 7 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(ft2.Calls()), 1, "no batch call at the deadline")
	eq(t, len(res.Unchecked), 3, "unchecked")
}

// §10.18: fails if an account answer without a wallet becomes a made-up zero balance.
func TestAccountWithoutWalletIsUnexpectedResponse(t *testing.T) {
	for _, acc := range []map[string]any{{"email": "a@b.c"}, {"email": "a@b.c", "wallet": nil}, {"email": "a@b.c", "wallet": "abc"}} {
		ft := newFake(jsonR(200, map[string]any{"success": true, "account": acc}))
		c := newClient(t, ft, nil)
		a, err := c.Account.Get(ctx)
		if err == nil {
			t.Fatalf("want UNEXPECTED_RESPONSE for %v, got balance %q", acc, a.Balance)
		}
		e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
		eq(t, e.Status, 200, "status")
		eq(t, len(ft.Calls()), 1, "not retried")
	}
}

// §10.18 (amended): UNEXPECTED_RESPONSE below 500 is never retried, except a 429 with a
// Retry-After header within maxRetryWait. Fails if a non-JSON 403/400 with Retry-After is retried.
func TestNonJSON4xxWithRetryAfterNotRetried(t *testing.T) {
	for _, status := range []int{403, 400} {
		ft := newFake(textR(status, "Forbidden by proxy", "Retry-After", "1"), jsonR(200, accountBody))
		clk := newClock()
		c := newClient(t, ft, clk)
		_, err := c.Account.Get(ctx)
		e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
		eq(t, e.Status, status, "status")
		eq(t, len(ft.Calls()), 1, "never retried")
		eq(t, len(clk.Sleeps()), 0, "no sleep")
	}
}

// Item 9: fails if a 3xx body is read as an API refusal, or a 3xx is retried.
func TestRedirectWithJSONEnvelopeIsUnexpectedResponseNotRetried(t *testing.T) {
	ft := newFake(jsonR(307, errBody("DUPLICATE_ORDER", map[string]any{"action": "CHECK_ORDER"}), "Location", "https://elsewhere.test/"))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 307, "status")
	eq(t, e.OrderID, myID, "orderId")
	eq(t, len(ft.Calls()), 1, "no read, no retry")

	ft2 := newFake(textR(302, "moved", "Retry-After", "1"), jsonR(200, accountBody))
	clk := newClock()
	c2 := newClient(t, ft2, clk)
	_, err = c2.Account.Get(ctx)
	e = wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 302, "status")
	eq(t, len(ft2.Calls()), 1, "a 3xx is never retried")
	eq(t, len(clk.Sleeps()), 0, "no sleep")
}
