package shop2topup_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

// Second money review (2026-12-02), rulings 1, 2 and 4 for Go.

const (
	fix3ID = "01912345-6789-7abc-8def-0123456789ab"
	// A configured webhook secret (>= 4 characters) that also occurs inside the order UUID.
	fix3SecretInID = "7abc-8def"
)

// Ruling 1: fails if redaction runs on the body before parsing (the returned id would contain ****).
func TestRedactionNeverAltersCreatedOrder(t *testing.T) {
	ft := newFake(fnR(func(c *call) responder {
		return jsonR(201, map[string]any{"success": true, "data": map[string]any{"success": true, "data": orderRaw(map[string]any{
			"order_id": sentOrderID(t, c), "player_name": "P-" + fix3SecretInID, "subcategory_name": "Pack " + fix3SecretInID,
		})}})
	}))
	c := newClient(t, ft, nil, shop2topup.WithWebhookSecret(fix3SecretInID))
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: fix3ID, PackID: 9, ExpectedPrice: "1.000000"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, order.ID, fix3ID, "order id")
	eq(t, order.PlayerName, "P-"+fix3SecretInID, "player name")
	if !strings.Contains(string(order.Raw), "Pack "+fix3SecretInID) {
		t.Fatalf("raw altered: %s", order.Raw)
	}
	eq(t, len(ft.Calls()), 1, "calls")
}

func TestRedactionNeverAltersGetAndAccount(t *testing.T) {
	ft := newFake(
		jsonR(200, map[string]any{"success": true, "data": orderRaw(map[string]any{"order_id": fix3ID})}),
		jsonR(200, map[string]any{"success": true, "account": map[string]any{"email": fix3SecretInID + "@b.c", "wallet": "1.000000"}}),
	)
	c := newClient(t, ft, nil, shop2topup.WithWebhookSecret(fix3SecretInID))
	o, err := c.Orders.Get(ctx, fix3ID)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, o.ID, fix3ID, "get id")
	a, err := c.Account.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, a.Email, fix3SecretInID+"@b.c", "email")
}

// Ruling 1: an error body echoing the secret is still masked (message, details, raw, snippet).
func TestRedactionStillMasksErrors(t *testing.T) {
	ft := newFake(
		jsonR(400, errBody("INVALID_PARAMETER_FORMAT", map[string]any{"message": "bad " + fix3SecretInID,
			"details": map[string]any{"field": "f-" + fix3SecretInID, "list": []any{fix3SecretInID}}})),
		jsonR(200, map[string]any{"success": true, "account": map[string]any{"email": fix3SecretInID + "@b.c"}}),
	)
	c := newClient(t, ft, nil, shop2topup.WithWebhookSecret(fix3SecretInID))
	_, err := c.Account.Get(ctx)
	e := wantCode(t, err, "INVALID_PARAMETER_FORMAT")
	eq(t, e.Message, "bad ****", "message")
	_, err = c.Account.Get(ctx)
	e2 := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	for _, x := range []*shop2topup.Error{e, e2} {
		for _, d := range []string{x.Error(), x.Message, string(x.Raw), fmt.Sprint(x.Details), fmt.Sprintf("%v|%+v|%#v", x, *x, x)} {
			if strings.Contains(d, fix3SecretInID) {
				t.Fatalf("secret leaked (%s): %s", x.Code, d)
			}
		}
	}
}

// Ruling 2: fails if a cancel during the sticky-uncertainty follow-up read returns the earlier
// PRICE_INCREASED instead of CANCELLED.
func TestBuyCancelDuringFollowUpReadIsCancelled(t *testing.T) {
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelThenHang := func(_ *call, req *http.Request) (*http.Response, error) {
		cancel()
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	ft := newFake(hang(), priceIncreased(), cancelThenHang)
	c := newClient(t, ft, nil, shop2topup.WithTimeout(30*time.Millisecond))
	_, err := c.Orders.Buy(cctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want errors.Is(err, context.Canceled), got %v", err)
	}
	e := wantCode(t, err, shop2topup.CodeCancelled)
	calls := ft.Calls()
	eq(t, len(calls), 3, "create, create, read")
	eq(t, calls[2].Method, "GET", "read")
	eq(t, e.OrderID, sentOrderID(t, calls[0]), "orderId")
	eq(t, e.OrderMayExist(), true, "OrderMayExist")
	eq(t, e.Action, shop2topup.ActionCheckOrder, "action")
}

// The follow-up read's own per-attempt timeouts are not a caller cancel: the refusal stays.
func TestBuyFollowUpReadTimeoutKeepsTheRefusal(t *testing.T) {
	ft := newFake(hang(), priceIncreased(), hang(), hang(), hang())
	c := newClient(t, ft, nil, shop2topup.WithTimeout(30*time.Millisecond))
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: fix3ID, PackID: 999, ExpectedPrice: "0.950000"})
	e := wantCode(t, err, shop2topup.CodePriceIncreased)
	eq(t, e.OrderMayExist(), true, "OrderMayExist")
	eq(t, e.OrderID, fix3ID, "orderId")
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("connection closed mid-body") }

func brokenBodyR(status int) responder {
	return func(_ *call, req *http.Request) (*http.Response, error) {
		r := resp(req, status, "", map[string]string{"Location": "https://elsewhere.test/"})
		r.Body = io.NopCloser(failingBody{})
		r.ContentLength = 100
		return r, nil
	}
}

// Ruling 4: fails if the body is read before the 3xx check (a read failure becomes a retried
// CONNECTION_ERROR).
func TestRedirectBodyReadFailureIsUnexpectedNotRetried(t *testing.T) {
	ft := newFake(brokenBodyR(302), brokenBodyR(302), brokenBodyR(302))
	clk := newClock()
	c := newClient(t, ft, clk)
	_, err := c.Account.Get(ctx)
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 302, "status")
	eq(t, len(ft.Calls()), 1, "not retried")
	eq(t, len(clk.Sleeps()), 0, "no sleep")

	ft2 := newFake(brokenBodyR(307), brokenBodyR(307), brokenBodyR(307))
	c2 := newClient(t, ft2, nil)
	_, err = c2.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: fix3ID, PackID: 1, ExpectedPrice: "1.000000"})
	e = wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 307, "status")
	eq(t, e.OrderID, fix3ID, "orderId")
	eq(t, e.OrderMayExist(), true, "may exist")
	eq(t, len(ft2.Calls()), 1, "one POST")
}

// Guard: a 200 whose body read fails is still a retried transport error.
func TestOKBodyReadFailureStillRetried(t *testing.T) {
	ft := newFake(brokenBodyR(200), jsonR(200, accountBody))
	c := newClient(t, ft, nil)
	if _, err := c.Account.Get(ctx); err != nil {
		t.Fatal(err)
	}
	eq(t, len(ft.Calls()), 2, "retried once")
}
