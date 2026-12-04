package shop2topup_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

func num(s string) json.Number { return json.Number(s) }

func TestErrorEverySection4FieldFromServerBody(t *testing.T) {
	body := map[string]any{"success": false, "error": map[string]any{
		"code": "MISSING_REQUIRED_FIELD", "message": "Required field is missing", "action": "FIX_INPUT", "retryable": false, "retry_after": nil, "details": map[string]any{"field": "player_id"},
	}}
	ft := newFake(jsonR(400, body))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000", OrderID: myID})
	e := wantCode(t, err, shop2topup.CodeMissingRequiredField)
	eq(t, e.Message, "Required field is missing", "message")
	eq(t, e.Action, shop2topup.ActionFixInput, "action")
	eq(t, e.Retryable, false, "retryable")
	eq(t, e.RetryAfter == nil, true, "retryAfter nil")
	eq(t, e.Status, 400, "status")
	if !reflect.DeepEqual(e.Details, map[string]any{"field": "player_id"}) {
		t.Fatalf("details: %v", e.Details)
	}
	eq(t, e.OrderID, myID, "orderId")
	eq(t, e.Order == nil, true, "order nil")
	eq(t, string(e.Raw), mustJSON(body), "raw")
	_, ok := e.AvailableQuantity()
	eq(t, ok, false, "availableQuantity absent")
	eq(t, e.Error(), "shop2topup: MISSING_REQUIRED_FIELD: Required field is missing", "Error()")
	eq(t, len(ft.Calls()), 1, "a 400 is never retried")
}

func TestPlayerQuota429FieldsInDetailsAnd5400ThrownAtOnce(t *testing.T) {
	quota := map[string]any{"success": false, "error": map[string]any{
		"code": "RATE_LIMIT_EXCEEDED", "message": "Player validation rate limit exceeded", "action": "RETRY_LATER", "retryable": true, "retry_after": 5400,
		"limit": 200, "current": 200, "remaining": 0, "reset_at": 1718496000, "reset_in_seconds": 5400,
	}}
	ft := newFake(jsonR(429, quota, "Retry-After", "5400"))
	clk := newClock()
	c := newClient(t, ft, clk)
	_, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1, PlayerID: "1"})
	e := wantCode(t, err, shop2topup.CodeRateLimitExceeded)
	eq(t, e.Status, 429, "status")
	eq(t, e.Retryable, true, "retryable")
	eq(t, *e.RetryAfter, 5400*time.Second, "retryAfter")
	eq(t, e.IsRateLimited(), true, "isRateLimited")
	want := map[string]any{"limit": num("200"), "current": num("200"), "remaining": num("0"), "reset_at": num("1718496000"), "reset_in_seconds": num("5400")}
	if !reflect.DeepEqual(e.Details, want) {
		t.Fatalf("details: %v", e.Details)
	}
	eq(t, len(ft.Calls()), 1, "calls")
	eq(t, len(clk.Sleeps()), 0, "no sleep")
}

func TestDetailsMergeMaxQuantityPlayerRegionDetailsWins(t *testing.T) {
	ft := newFake(
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "INSUFFICIENT_STOCK", "message": "Fewer units", "action": "FIX_INPUT", "retryable": false, "retry_after": nil, "max_quantity": 2}}),
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "REGION_MISMATCH", "message": "m", "action": "CHOOSE_OTHER", "retryable": false, "retry_after": nil, "player_region": "BR", "player_name": "ProGamer99"}}),
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "INSUFFICIENT_STOCK", "message": "m", "action": "FIX_INPUT", "retryable": false, "retry_after": nil, "max_quantity": 9, "details": map[string]any{"max_quantity": 3, "field": "quantity"}}}),
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "X", "message": "m", "details": "plain text"}}),
	)
	c := newClient(t, ft, nil)
	buy := func() error {
		_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 1, Quantity: 3, ExpectedPrice: "1.000000", OrderID: myID})
		return err
	}
	stock := wantCode(t, buy(), shop2topup.CodeInsufficientStock)
	if !reflect.DeepEqual(stock.Details, map[string]any{"max_quantity": num("2")}) {
		t.Fatalf("details: %v", stock.Details)
	}
	n, ok := stock.AvailableQuantity()
	eq(t, ok, true, "availableQuantity ok")
	eq(t, n, 2, "availableQuantity")
	eq(t, stock.IsOutOfStock(), true, "isOutOfStock")

	_, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1, PlayerID: "1"})
	region := wantCode(t, err, shop2topup.CodeRegionMismatch)
	eq(t, region.Action, shop2topup.ActionChooseOther, "action")
	if !reflect.DeepEqual(region.Details, map[string]any{"player_region": "BR", "player_name": "ProGamer99"}) {
		t.Fatalf("details: %v", region.Details)
	}

	both := wantCode(t, buy(), shop2topup.CodeInsufficientStock)
	if !reflect.DeepEqual(both.Details, map[string]any{"max_quantity": num("3"), "field": "quantity"}) {
		t.Fatalf("details: %v", both.Details)
	}
	n, _ = both.AvailableQuantity()
	eq(t, n, 3, "error.details wins")

	odd := wantCode(t, buy(), "X")
	if !reflect.DeepEqual(odd.Details, map[string]any{"details": "plain text"}) {
		t.Fatalf("non-object details kept under details.details: %v", odd.Details)
	}
}

func TestPriceIncreasedCurrentAndExpectedPrice(t *testing.T) {
	ft := newFake(jsonR(400, map[string]any{"success": false, "error": map[string]any{
		"code": "PRICE_INCREASED", "message": "Price has increased", "action": "FIX_INPUT", "retryable": false, "retry_after": nil,
		"details": map[string]any{"current_unit_price": "0.980000", "expected_unit_price": "0.950000"},
	}}))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	e := wantCode(t, err, shop2topup.CodePriceIncreased)
	eq(t, e.IsPriceIncreased(), true, "isPriceIncreased")
	cur, ok := e.CurrentPrice()
	eq(t, ok, true, "currentPrice ok")
	eq(t, cur, shop2topup.Money("0.980000"), "currentPrice")
	exp, _ := e.ExpectedPrice()
	eq(t, exp, shop2topup.Money("0.950000"), "expectedPrice")
	eq(t, e.IsInsufficientBalance(), false, "isInsufficientBalance")
}

func TestErrorHelpersAndErrorsIs(t *testing.T) {
	mk := func(code string) *shop2topup.Error { return &shop2topup.Error{Code: code, Details: map[string]any{}} }
	eq(t, mk("INSUFFICIENT_BALANCE").IsInsufficientBalance(), true, "balance")
	eq(t, mk("PLAYER_NOT_FOUND").IsPlayerNotFound(), true, "player")
	eq(t, mk("OUT_OF_STOCK").IsOutOfStock(), true, "out of stock")
	eq(t, mk("INSUFFICIENT_STOCK").IsOutOfStock(), true, "insufficient stock")
	eq(t, mk("PRODUCT_UNAVAILABLE").IsOutOfStock(), false, "product unavailable")
	eq(t, mk("RATE_LIMIT_EXCEEDED").IsRateLimited(), true, "rate limited")
	eq(t, mk("PLAYER_BUSY").IsRateLimited(), false, "busy")
	eq(t, mk("X").HasCode("X"), true, "HasCode")
	eq(t, mk("X").HasCode("Y"), false, "HasCode other")
	_, ok := mk("X").CurrentPrice()
	eq(t, ok, false, "currentPrice absent")
	var wrapped error = errors.Join(errors.New("ctx"), mk(shop2topup.CodeOutOfStock))
	eq(t, errors.Is(wrapped, &shop2topup.Error{Code: shop2topup.CodeOutOfStock}), true, "errors.Is by code")
	eq(t, errors.Is(wrapped, &shop2topup.Error{Code: shop2topup.CodeTimeout}), false, "errors.Is other code")
}

func TestOrderMayExist(t *testing.T) {
	// From real calls: transport error, 5xx, DUPLICATE_ORDER read failure, 4xx refusal, local refusal.
	ft := newFake(
		netErr("connection reset"),
		jsonR(400, errBody("INSUFFICIENT_BALANCE", map[string]any{"action": "TOP_UP"})),
		jsonR(503, errBody("SERVICE_UNAVAILABLE", map[string]any{"action": "RETRY_LATER", "retryable": false})),
		textR(400, "not json"),
	)
	c := newClient(t, ft, nil, shop2topup.WithMaxRetries(0))
	buy := func() error {
		_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
		return err
	}
	conn := wantCode(t, buy(), shop2topup.CodeConnectionError)
	eq(t, conn.OrderMayExist(), true, "transport error")
	refused := wantCode(t, buy(), shop2topup.CodeInsufficientBalance)
	eq(t, refused.OrderMayExist(), false, "4xx refusal")
	down := wantCode(t, buy(), "SERVICE_UNAVAILABLE")
	eq(t, down.OrderMayExist(), true, "5xx")
	odd := wantCode(t, buy(), shop2topup.CodeUnexpectedResponse)
	eq(t, odd.OrderMayExist(), true, "unexpected response")
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 1})
	local := wantCode(t, err, shop2topup.CodeMissingExpectedPrice)
	eq(t, local.OrderMayExist(), false, "local refusal")

	for code, want := range map[string]bool{
		shop2topup.CodeTimeout: true, shop2topup.CodeDuplicateOrder: true, shop2topup.CodeWaitTimeout: true,
		shop2topup.CodePriceIncreased: false, shop2topup.CodeOutOfStock: false, shop2topup.CodeInvalidUUIDFormat: false,
	} {
		e := &shop2topup.Error{Code: code, Status: 400}
		if entry, ok := shop2topup.LookupCode(code); ok {
			e.Action = entry.Action
		}
		if code == shop2topup.CodeTimeout || code == shop2topup.CodeWaitTimeout {
			e.Status = 0
		}
		eq(t, e.OrderMayExist(), want, code)
	}
}

func TestUnknownCodePassesThroughMissingActionFallsBack(t *testing.T) {
	ft := newFake(
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "BRAND_NEW_CODE", "message": "new", "action": "CHOOSE_OTHER", "retryable": false, "retry_after": nil}}),
		jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "INSUFFICIENT_BALANCE", "message": "low"}}),
		jsonR(418, map[string]any{"success": false, "error": map[string]any{"code": "TEAPOT", "message": "tea"}}),
		jsonR(503, map[string]any{"success": false, "error": map[string]any{"code": "NEW_OUTAGE", "message": "down"}}),
	)
	c := newClient(t, ft, nil, shop2topup.WithMaxRetries(0))
	_, err := c.Account.Get(ctx)
	a := wantCode(t, err, "BRAND_NEW_CODE")
	eq(t, a.Action, shop2topup.ActionChooseOther, "action passes through")
	_, err = c.Account.Get(ctx)
	b := wantCode(t, err, shop2topup.CodeInsufficientBalance)
	eq(t, b.Action, shop2topup.ActionTopUp, "catalog action")
	eq(t, b.Retryable, false, "catalog retryable")
	_, err = c.Account.Get(ctx)
	cc := wantCode(t, err, "TEAPOT")
	eq(t, cc.Action, shop2topup.ActionContactSupport, "4xx fallback")
	eq(t, cc.Retryable, false, "4xx retryable")
	_, err = c.Account.Get(ctx)
	d := wantCode(t, err, "NEW_OUTAGE")
	eq(t, d.Action, shop2topup.ActionRetryLater, "5xx fallback")
	eq(t, d.Retryable, true, "5xx retryable")
}

func TestRetryAfterFromHeaderWhenBodyHasNone(t *testing.T) {
	ft := newFake(jsonR(409, map[string]any{"success": false, "error": map[string]any{"code": "SOMETHING", "message": "m", "action": "CONTACT_SUPPORT", "retryable": false, "retry_after": nil}}, "Retry-After", "7"))
	c := newClient(t, ft, nil)
	_, err := c.Account.Get(ctx)
	e := wantCode(t, err, "SOMETHING")
	eq(t, *e.RetryAfter, 7*time.Second, "retryAfter")
	eq(t, len(ft.Calls()), 1, "not retryable → no retry")
}

func TestSDKMadeCodesCarryContractActionAndRetryable(t *testing.T) {
	ft := newFake(netErr("dial tcp: connection refused"), netErr("dial tcp: connection refused"), netErr("dial tcp: connection refused"))
	c := newClient(t, ft, nil)
	_, err := c.Account.Get(ctx)
	conn := wantCode(t, err, shop2topup.CodeConnectionError)
	eq(t, conn.Action, shop2topup.ActionRetrySoon, "action")
	eq(t, conn.Retryable, true, "retryable")
	eq(t, conn.Status, 0, "status")
	eq(t, conn.RetryAfter == nil, true, "retryAfter")
	eq(t, errors.Unwrap(conn) != nil, true, "transport cause kept")
	_, err = c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 1})
	price := wantCode(t, err, shop2topup.CodeMissingExpectedPrice)
	eq(t, price.Action, shop2topup.ActionFixInput, "action")
	eq(t, price.Retryable, false, "retryable")
}
