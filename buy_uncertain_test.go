package shop2topup_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

// SDK_CONTRACT.md §10.17: inside one Buy call, once an attempt had an uncertain outcome, a later
// refusal (PRICE_INCREASED, OUT_OF_STOCK, a player error, a 429 not waited for...) can hide an
// order the first attempt created: the server checks price, player and stock before its
// duplicate check. Buy must then read the order.

func priceIncreased() responder {
	return jsonR(400, errBody("PRICE_INCREASED", map[string]any{"action": "FIX_INPUT", "retryable": false,
		"details": map[string]any{"current_unit_price": "1.050000", "expected_unit_price": "0.950000"}}))
}

func outOfStock() responder {
	return jsonR(400, errBody("OUT_OF_STOCK", map[string]any{"action": "RETRY_LATER", "retryable": true}))
}

// readEcho answers GET /orders/{id} with that order.
func readEcho() responder {
	return fnR(func(c *call) responder {
		return jsonR(200, map[string]any{"success": true, "data": orderRaw(map[string]any{"order_id": strings.TrimPrefix(c.Path, "/orders/")})})
	})
}

func sameBodies(t *testing.T, calls []*call, n int) string {
	t.Helper()
	for i := 1; i < n; i++ {
		eq(t, calls[i].Body, calls[0].Body, "byte-identical body on every attempt")
	}
	return sentOrderID(t, calls[0])
}

// (a) fails if a refusal after a timeout is returned while the order exists.
func TestBuyTimeoutThenPriceIncreasedOrderExistsReturnsIt(t *testing.T) {
	ft := newFake(hang(), priceIncreased(), readEcho())
	c := newClient(t, ft, nil, shop2topup.WithTimeout(30*time.Millisecond))
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	if err != nil {
		t.Fatalf("want the existing order, got %v", err)
	}
	calls := ft.Calls()
	eq(t, len(calls), 3, "calls")
	id := sameBodies(t, calls, 2)
	eq(t, calls[2].Method, "GET", "read method")
	eq(t, calls[2].URL, testBase+"/orders/"+id, "read url")
	eq(t, order.ID, id, "order id")
	eq(t, order.AlreadyExisted, true, "alreadyExisted")
}

// (b) fails if PRICE_INCREASED after a timeout says OrderMayExist false when the read finds nothing.
func TestBuyTimeoutThenPriceIncreasedOrderNotFoundMayExistTrue(t *testing.T) {
	ft := newFake(hang(), priceIncreased(), jsonR(404, errBody("ORDER_NOT_FOUND", nil)))
	c := newClient(t, ft, nil, shop2topup.WithTimeout(30*time.Millisecond))
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	e := wantCode(t, err, shop2topup.CodePriceIncreased)
	calls := ft.Calls()
	eq(t, len(calls), 3, "create, create, read")
	id := sameBodies(t, calls, 2)
	eq(t, e.Status, 400, "the later error is kept")
	eq(t, e.OrderID, id, "orderId")
	eq(t, e.OrderMayExist(), true, "OrderMayExist forced true: the first attempt may still be committing")
	cur, _ := e.CurrentPrice()
	eq(t, cur, shop2topup.Money("1.050000"), "currentPrice kept")
}

// (c) fails if OUT_OF_STOCK after a 503 says OrderMayExist false when the read itself fails.
func TestBuy503ThenOutOfStockReadTransportErrorMayExistTrue(t *testing.T) {
	ft := newFake(textR(503, "down"), outOfStock(), netErr("reset"), netErr("reset"), netErr("reset"))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	e := wantCode(t, err, shop2topup.CodeOutOfStock)
	calls := ft.Calls()
	eq(t, len(calls), 5, "create, create, three read attempts")
	id := sameBodies(t, calls, 2)
	eq(t, calls[2].Method, "GET", "read")
	eq(t, e.OrderID, id, "orderId")
	eq(t, e.OrderMayExist(), true, "OrderMayExist forced true")
}

// A 429 not waited for (Retry-After above maxRetryWait) after a timeout also reads the order.
func TestBuyTimeoutThen429NotWaitedReadsTheOrder(t *testing.T) {
	ft := newFake(hang(), jsonR(429, errBody("RATE_LIMIT_EXCEEDED", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": 5400})), readEcho())
	c := newClient(t, ft, nil, shop2topup.WithTimeout(30*time.Millisecond))
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	if err != nil {
		t.Fatalf("want the existing order, got %v", err)
	}
	eq(t, order.ID, myID, "id")
	eq(t, order.AlreadyExisted, true, "alreadyExisted")
	eq(t, len(ft.Calls()), 3, "calls")
}

// (d) fails if a first-attempt refusal (nothing uncertain before it) reads the order or claims it may exist.
func TestBuyFirstAttemptPriceIncreasedUnchanged(t *testing.T) {
	ft := newFake(priceIncreased())
	clk := newClock()
	c := newClient(t, ft, clk)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	e := wantCode(t, err, shop2topup.CodePriceIncreased)
	eq(t, e.OrderMayExist(), false, "OrderMayExist")
	eq(t, e.OrderID, sentOrderID(t, ft.Calls()[0]), "orderId")
	eq(t, len(ft.Calls()), 1, "no read")
	eq(t, len(clk.Sleeps()), 0, "no sleep")
}

// Retries that run out on uncertain outcomes only keep today's behaviour: the last error, no read.
func TestBuyOnlyUncertainOutcomesNoRead(t *testing.T) {
	ft := newFake(textR(503, "down"), textR(503, "down"), textR(503, "down"))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 503, "status")
	eq(t, e.OrderID, myID, "orderId")
	eq(t, e.OrderMayExist(), true, "may exist")
	eq(t, len(ft.Calls()), 3, "three creates, no read")
	sameBodies(t, ft.Calls(), 3)
}

// §10.19: ctx cancelled during Buy → *Error CANCELLED (CHECK_ORDER, may exist, OrderID set) that
// still matches context.Canceled. Fails if Buy returns a bare ctx.Err() without the order id.
func TestBuyContextCancelledIsCancelledErrorWithOrderID(t *testing.T) {
	ft := newFake(hang())
	c := newClient(t, ft, nil)
	cctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	_, err := c.Orders.Buy(cctx, shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want errors.Is(err, context.Canceled), got %v", err)
	}
	e := wantCode(t, err, "CANCELLED")
	eq(t, e.Action, shop2topup.ActionCheckOrder, "action")
	eq(t, e.OrderMayExist(), true, "OrderMayExist")
	eq(t, e.OrderID, sentOrderID(t, ft.Calls()[0]), "orderId is the SDK-made id")
	eq(t, len(ft.Calls()), 1, "no retry after cancel")

	ft2 := newFake(hang())
	c2 := newClient(t, ft2, nil)
	dctx, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	_, err = c2.Orders.Buy(dctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want errors.Is(err, context.DeadlineExceeded), got %v", err)
	}
	e = wantCode(t, err, "CANCELLED")
	eq(t, e.OrderID, myID, "orderId")
	eq(t, e.OrderMayExist(), true, "OrderMayExist")

	// Outside Buy, a cancelled ctx stays the plain ctx error.
	ft3 := newFake(hang())
	c3 := newClient(t, ft3, nil)
	gctx, cancel3 := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel3() }()
	_, err = c3.Orders.Get(gctx, myID)
	if err != context.Canceled {
		t.Fatalf("Get: want the bare context.Canceled, got %#v", err)
	}
}
