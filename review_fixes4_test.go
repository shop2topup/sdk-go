package shop2topup_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

// Full review (2026-12-04), rulings C1 and C2 for Go (SDK_CONTRACT.md §10.20).

// allFound answers a batch call with every asked id as a pending order.
func allFound(t *testing.T) responder {
	return fnR(func(c *call) responder {
		var os []map[string]any
		for _, id := range askedIDs(t, c) {
			os = append(os, orderRaw(map[string]any{"order_id": id}))
		}
		return batchR(os, nil)
	})
}

// C1: fails if a 429 between chunks (retry_after 60 s, above MaxRetryWait 30 s) ends GetMany and
// drops the orders already read, or if the chunk is not sent again after the sleep.
func TestGetManySleepsThrough429BetweenChunksAndResendsTheSameChunk(t *testing.T) {
	all := ids(120)
	ft := newFake(allFound(t), allFound(t), limited(60), allFound(t))
	clk := newClock()
	c := newClient(t, ft, clk) // defaults: MaxRetries 2, MaxRetryWait 30 s
	res, err := c.Orders.GetMany(ctx, all)
	if err != nil {
		t.Fatalf("GetMany: %v", err)
	}
	eq(t, len(res.Orders), 120, "orders")
	eq(t, len(res.NotFound), 0, "notFound")
	calls := ft.Calls()
	eq(t, len(calls), 4, "calls")
	if !reflect.DeepEqual(askedIDs(t, calls[2]), askedIDs(t, calls[3])) {
		t.Fatal("the chunk after the 429 is not the same chunk")
	}
	eq(t, len(askedIDs(t, calls[3])), 20, "last chunk size")
	if !reflect.DeepEqual(clk.Sleeps(), []time.Duration{60 * time.Second}) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
}

// C1: fails if the first chunk stops following the normal retry rule (a 429 above MaxRetryWait
// must come back at once, with no sleep).
func TestGetManyFirstChunk429AboveMaxRetryWaitFailsAtOnce(t *testing.T) {
	ft := newFake(limited(60))
	clk := newClock()
	c := newClient(t, ft, clk)
	_, err := c.Orders.GetMany(ctx, ids(120))
	e := wantCode(t, err, shop2topup.CodeRateLimitExceeded)
	eq(t, e.Status, 429, "status")
	eq(t, len(ft.Calls()), 1, "calls")
	eq(t, len(clk.Sleeps()), 0, "sleeps")
}

// C1: fails if the sleep between chunks ignores the caller's ctx.
func TestGetManyBetweenChunks429SleepHonoursCtx(t *testing.T) {
	ft := newFake(allFound(t), limited(60))
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slept := 0
	c := newClient(t, ft, nil, shop2topup.WithSleep(func(sctx context.Context, d time.Duration) error {
		slept++
		cancel()
		return sctx.Err()
	}))
	_, err := c.Orders.GetMany(cctx, ids(60))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	eq(t, slept, 1, "sleeps")
	eq(t, len(ft.Calls()), 2, "calls")
}

// prepaidRow is a prepaid-code purchase as GET /orders lists it: no order id.
func prepaidRow() map[string]any {
	return orderRaw(map[string]any{"order_id": "", "status": "completed", "player_id": nil})
}

// C2: fails if a row with an empty order_id comes back as an Order, or if the server's
// page numbers are replaced by the filtered count.
func TestListLeavesOutRowsWithoutOrderID(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": map[string]any{
		"orders":     []any{prepaidRow(), orderRaw(map[string]any{"order_id": myID})},
		"pagination": map[string]any{"page": 1, "limit": 2, "total": 2, "totalPages": 1},
	}}))
	c := newClient(t, ft, nil)
	page, err := c.Orders.List(ctx, &shop2topup.ListParams{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(page.Orders), 1, "orders")
	eq(t, page.Orders[0].ID, myID, "id")
	if !reflect.DeepEqual([]int{page.Page, page.Limit, page.Total, page.TotalPages}, []int{1, 2, 2, 1}) {
		t.Fatalf("pagination: %+v", page)
	}
}

// C2: fails if ListAll yields a row without an order id, or stops at a page whose rows were all
// left out (the next page still holds orders).
func TestListAllSkipsRowsWithoutOrderIDAndGoesOnPastAFilteredPage(t *testing.T) {
	ft := newFake(
		jsonR(200, map[string]any{"success": true, "data": map[string]any{
			"orders":     []any{prepaidRow()},
			"pagination": map[string]any{"page": 1, "limit": 1, "total": 2, "totalPages": 2},
		}}),
		jsonR(200, map[string]any{"success": true, "data": map[string]any{
			"orders":     []any{orderRaw(map[string]any{"order_id": myID})},
			"pagination": map[string]any{"page": 2, "limit": 1, "total": 2, "totalPages": 2},
		}}),
	)
	c := newClient(t, ft, nil)
	it := c.Orders.ListAll(ctx, &shop2topup.ListParams{Limit: 1})
	var got []string
	for it.Next() {
		got = append(got, it.Order().ID)
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{myID}) {
		t.Fatalf("ids: %q", got)
	}
	eq(t, len(ft.Calls()), 2, "calls")
}
