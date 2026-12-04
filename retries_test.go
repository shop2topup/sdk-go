package shop2topup_test

import (
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

var accountBody = map[string]any{"success": true, "account": map[string]any{"email": "a@b.c", "wallet": "5.000000"}}

const jit = 250 * time.Millisecond

func TestRetry5xxThenSuccessBackoff(t *testing.T) {
	ft := newFake(textR(502, "<html>Bad Gateway</html>"), jsonR(200, accountBody))
	clk := newClock()
	c := newClient(t, ft, clk)
	acc, err := c.Account.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, acc.Balance, shop2topup.Money("5.000000"), "balance")
	eq(t, len(ft.Calls()), 2, "calls")
	eq(t, len(clk.Sleeps()), 1, "sleeps")
	between(t, clk.Sleeps()[0], 500*time.Millisecond, 500*time.Millisecond+jit)
}

func TestRetryInternalErrorWaitsServerRetryAfter(t *testing.T) {
	ft := newFake(jsonR(500, errBody("INTERNAL_ERROR", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": 30}), "Retry-After", "30"), jsonR(200, accountBody))
	clk := newClock()
	c := newClient(t, ft, clk)
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	eq(t, len(ft.Calls()), 2, "calls")
	between(t, clk.Sleeps()[0], 30*time.Second, 30*time.Second+jit)
}

func TestRetryTransportBackoffDoubles(t *testing.T) {
	ft := newFake(netErr("reset"), netErr("reset"), jsonR(200, accountBody))
	clk := newClock()
	c := newClient(t, ft, clk)
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	eq(t, len(ft.Calls()), 3, "calls")
	between(t, clk.Sleeps()[0], 500*time.Millisecond, 500*time.Millisecond+jit)
	between(t, clk.Sleeps()[1], time.Second, time.Second+jit)
}

func TestRetryStopsAfterMaxRetries(t *testing.T) {
	ft := newFake(textR(503, "down"), textR(503, "down"), textR(503, "down"))
	c := newClient(t, ft, nil)
	_, err := c.Account.Get(ctx)
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 503, "status")
	eq(t, len(ft.Calls()), 3, "default 2 retries → 3 attempts")

	ft2 := newFake(textR(503, "down"))
	clk := newClock()
	c2 := newClient(t, ft2, clk, shop2topup.WithMaxRetries(0))
	_, err = c2.Account.Get(ctx)
	wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, len(ft2.Calls()), 1, "maxRetries 0 → 1 attempt")
	eq(t, len(clk.Sleeps()), 0, "no sleep")
}

func Test429RetryAfter2WaitsThenSucceeds(t *testing.T) {
	ft := newFake(
		jsonR(429, errBody("RATE_LIMIT_EXCEEDED", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": 2, "details": map[string]any{"limit": 60, "remaining": 0, "window_seconds": 60}}), "Retry-After", "2"),
		jsonR(200, accountBody),
	)
	clk := newClock()
	c := newClient(t, ft, clk)
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	eq(t, len(ft.Calls()), 2, "calls")
	between(t, clk.Sleeps()[0], 2*time.Second, 2*time.Second+jit)
}

func Test429HeaderOnlyNonJSONIsRetried(t *testing.T) {
	ft := newFake(textR(429, "Too Many Requests", "Retry-After", "3"), jsonR(200, accountBody))
	clk := newClock()
	c := newClient(t, ft, clk)
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	between(t, clk.Sleeps()[0], 3*time.Second, 3*time.Second+jit)
}

func Test429With5400ThrownAtOnce(t *testing.T) {
	ft := newFake(jsonR(429, errBody("RATE_LIMIT_EXCEEDED", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": 5400}), "Retry-After", "5400"))
	clk := newClock()
	c := newClient(t, ft, clk)
	_, err := c.Account.Get(ctx)
	e := wantCode(t, err, shop2topup.CodeRateLimitExceeded)
	eq(t, *e.RetryAfter, 5400*time.Second, "retryAfter")
	eq(t, len(ft.Calls()), 1, "calls")
	eq(t, len(clk.Sleeps()), 0, "no wait")
}

func TestMaxRetryWaitRaised45sSleptThrough(t *testing.T) {
	ft := newFake(jsonR(429, errBody("RATE_LIMIT_EXCEEDED", map[string]any{"retryable": true, "retry_after": 45})), jsonR(200, accountBody))
	clk := newClock()
	c := newClient(t, ft, clk, shop2topup.WithMaxRetryWait(60*time.Second))
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	between(t, clk.Sleeps()[0], 45*time.Second, 45*time.Second+jit)
}

func TestPlayerBusyRetriedPlayerCheckUnavailable60sNot(t *testing.T) {
	ft := newFake(
		jsonR(429, errBody("PLAYER_BUSY", map[string]any{"action": "RETRY_SOON", "retryable": true, "retry_after": 5})),
		jsonR(200, map[string]any{"success": true, "data": map[string]any{"player_id": "1", "player_name": "P"}}),
		jsonR(503, errBody("PLAYER_CHECK_UNAVAILABLE", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": 60}), "Retry-After", "60"),
	)
	clk := newClock()
	c := newClient(t, ft, clk)
	p, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1, PlayerID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, p.PlayerName, "P", "playerName")
	between(t, clk.Sleeps()[0], 5*time.Second, 5*time.Second+jit)
	_, err = c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1, PlayerID: "1"})
	e := wantCode(t, err, shop2topup.CodePlayerCheckUnavailable)
	eq(t, e.Retryable, true, "retryable")
	eq(t, *e.RetryAfter, 60*time.Second, "retryAfter")
	eq(t, len(ft.Calls()), 3, "the unavailable check was sent once")
}

func TestNeverRetried400AndRetryableWithoutRetryAfter(t *testing.T) {
	ft := newFake(
		jsonR(400, errBody("INVALID_SUBCATEGORY", nil)),
		jsonR(400, errBody("OUT_OF_STOCK", map[string]any{"action": "RETRY_LATER", "retryable": true})),
		jsonR(409, errBody("PRODUCT_UNAVAILABLE", map[string]any{"action": "RETRY_LATER", "retryable": true})),
	)
	clk := newClock()
	c := newClient(t, ft, clk)
	for _, code := range []string{"INVALID_SUBCATEGORY", "OUT_OF_STOCK", "PRODUCT_UNAVAILABLE"} {
		_, err := c.Catalog.Price(ctx, 1)
		wantCode(t, err, code)
	}
	eq(t, len(ft.Calls()), 3, "calls")
	eq(t, len(clk.Sleeps()), 0, "sleeps")
}

func TestPerAttemptTimeoutRetriedThenThrown(t *testing.T) {
	ft := newFake(hang(), jsonR(200, accountBody), hang(), hang(), hang())
	c := newClient(t, ft, nil, shop2topup.WithTimeout(30*time.Millisecond))
	acc, err := c.Account.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, acc.Email, "a@b.c", "email")
	eq(t, len(ft.Calls()), 2, "calls")
	_, err = c.Account.Get(ctx)
	e := wantCode(t, err, shop2topup.CodeTimeout)
	eq(t, e.Action, shop2topup.ActionRetrySoon, "action")
	eq(t, e.Retryable, true, "retryable")
	eq(t, e.Status, 0, "status")
	eq(t, len(ft.Calls()), 5, "calls")
}
