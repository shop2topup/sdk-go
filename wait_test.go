package shop2topup_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

const waitID = "0b6f3c2e-6a51-4d7e-9a43-1f2d3c4b5a69"

func one(over map[string]any) responder {
	o := map[string]any{"order_id": waitID}
	for k, v := range over {
		o[k] = v
	}
	return jsonR(200, map[string]any{"success": true, "data": orderRaw(o)})
}

func st(s string) map[string]any { return map[string]any{"status": s} }

func durs(ds ...time.Duration) []time.Duration { return ds }

func TestWaitFirstCheckAfter2sThenEvery20s(t *testing.T) {
	ft := newFake(one(st("pending")), one(st("pending")), one(st("completed")))
	clk := newClock()
	c := newClient(t, ft, clk)
	t0 := clk.Now()
	order, err := c.Orders.Wait(ctx, waitID, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, order.Status, shop2topup.StatusCompleted, "status")
	if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second, 20*time.Second, 20*time.Second)) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
	eq(t, clk.Now().Sub(t0), 42*time.Second, "elapsed")
	eq(t, len(ft.Calls()), 3, "calls")
}

func TestWaitInstantOrderComesBackAfterFirstPollDelay(t *testing.T) {
	ft := newFake(one(st("completed")), one(st("completed")))
	clk := newClock()
	c := newClient(t, ft, clk)
	if _, err := c.Orders.Wait(ctx, waitID, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second)) {
		t.Fatalf("default first delay: %v", clk.Sleeps())
	}
	clk2 := newClock()
	c2 := newClient(t, ft, clk2)
	if _, err := c2.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{FirstPollDelay: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clk2.Sleeps(), durs(5*time.Second)) {
		t.Fatalf("custom first delay: %v", clk2.Sleeps())
	}
}

func TestWaitRefundedPartialFinishAndPollFloor1s(t *testing.T) {
	for _, s := range []string{"refunded", "partial"} {
		ft := newFake(one(st("pending")), one(st(s)))
		clk := newClock()
		c := newClient(t, ft, clk)
		order, err := c.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{PollInterval: 10 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		eq(t, string(order.Status), s, "status")
		if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second, time.Second)) {
			t.Fatalf("sleeps: %v", clk.Sleeps())
		}
	}
}

func TestWait429SleepsRetryAfterNotCountedAgainstMaxRetries(t *testing.T) {
	ft := newFake(limited(40), limited(40), limited(40), one(st("completed")))
	clk := newClock()
	c := newClient(t, ft, clk, shop2topup.WithMaxRetries(0))
	order, err := c.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{PollInterval: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, order.Status, shop2topup.StatusCompleted, "status")
	if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second, 40*time.Second, 40*time.Second, 40*time.Second)) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
	eq(t, len(ft.Calls()), 4, "calls")
}

func TestWaitTimeoutCarriesLastOrder(t *testing.T) {
	ft := newFake(repeat(one(st("pending")), 5)...)
	clk := newClock()
	c := newClient(t, ft, clk)
	t0 := clk.Now()
	_, err := c.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{PollInterval: 3 * time.Second, Timeout: 10 * time.Second})
	e := wantCode(t, err, shop2topup.CodeWaitTimeout)
	eq(t, e.Action, shop2topup.ActionCheckOrder, "action")
	eq(t, e.Retryable, true, "retryable")
	eq(t, e.OrderID, waitID, "orderId")
	if e.Order == nil {
		t.Fatal("err.Order is nil")
	}
	eq(t, e.Order.Status, shop2topup.StatusPending, "order status")
	eq(t, e.Order.ID, waitID, "order id")
	eq(t, clk.Now().Sub(t0), 10*time.Second, "never sleeps past the deadline")
	if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second, 3*time.Second, 3*time.Second, 2*time.Second)) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
}

func TestWaitOnUpdateFiresOnChangesOnly(t *testing.T) {
	unit := func(s string) map[string]any {
		return map[string]any{"id": 1, "status": s, "amount": "1.000000", "created_at": "2026-12-02T10:00:00Z"}
	}
	ft := newFake(
		one(map[string]any{"status": "pending", "sub_transactions": []any{unit("pending")}, "sub_transaction_summary": map[string]any{"total": 1, "completed": 0, "pending": 1, "refunded": 0}}),
		one(map[string]any{"status": "pending", "sub_transactions": []any{unit("pending")}, "sub_transaction_summary": map[string]any{"total": 1, "completed": 0, "pending": 1, "refunded": 0}}),
		one(map[string]any{"status": "completed", "sub_transactions": []any{unit("completed")}, "sub_transaction_summary": map[string]any{"total": 1, "completed": 1, "pending": 0, "refunded": 0}}),
	)
	c := newClient(t, ft, nil)
	var seen []shop2topup.OrderStatus
	_, err := c.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{PollInterval: time.Second, OnUpdate: func(o *shop2topup.Order) { seen = append(seen, o.Status) }})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, []shop2topup.OrderStatus{"pending", "completed"}) {
		t.Fatalf("seen: %v", seen)
	}
}

func TestWaitOtherErrorsEndTheWaitWithOrderID(t *testing.T) {
	ft := newFake(jsonR(404, errBody("ORDER_NOT_FOUND", nil)))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Wait(ctx, waitID, &shop2topup.WaitOptions{PollInterval: time.Second})
	e := wantCode(t, err, shop2topup.CodeOrderNotFound)
	eq(t, e.OrderID, waitID, "orderId")
}

func TestWaitContextCancelStopsTheWait(t *testing.T) {
	// Real sleep: a 20 s poll interval, cancelled after 20 ms.
	ft := newFake()
	c := shop2topup.New(testKey, shop2topup.WithBaseURL(testBase), shop2topup.WithHTTPClient(&http.Client{Transport: ft}))
	cctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := c.Orders.Wait(cctx, waitID, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancel did not stop the wait")
	}
	eq(t, len(ft.Calls()), 0, "no request after cancel")
}

func TestContextCancelStopsAnInFlightRequest(t *testing.T) {
	ft := newFake(hang())
	c := newClient(t, ft, nil)
	cctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	_, err := c.Orders.Buy(cctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	eq(t, len(ft.Calls()), 1, "no retry after cancel")
}

func batchOf(ids []string, status string) responder {
	var os []map[string]any
	for _, id := range ids {
		os = append(os, orderRaw(map[string]any{"order_id": id, "status": status}))
	}
	return batchR(os, nil)
}

func TestWaitManyFirstTickAfter2sThen30sFinishedPendingNotFound(t *testing.T) {
	all := ids(3)
	a, b, cID := all[0], all[1], all[2]
	ft := newFake(
		batchR([]map[string]any{orderRaw(map[string]any{"order_id": a, "status": "completed"}), orderRaw(map[string]any{"order_id": b, "status": "pending"})}, []string{cID}),
		batchR([]map[string]any{orderRaw(map[string]any{"order_id": b, "status": "refunded"})}, nil),
	)
	clk := newClock()
	c := newClient(t, ft, clk)
	res, err := c.Orders.WaitMany(ctx, all, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second, 30*time.Second)) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
	eq(t, len(res.Finished), 2, "finished")
	eq(t, res.Finished[0].ID+string(res.Finished[0].Status), a+"completed", "first finished")
	eq(t, res.Finished[1].ID+string(res.Finished[1].Status), b+"refunded", "second finished")
	eq(t, len(res.Pending), 0, "pending")
	if !reflect.DeepEqual(res.NotFound, []string{cID}) {
		t.Fatalf("notFound: %v", res.NotFound)
	}
	eq(t, len(res.Unchecked), 0, "unchecked")
	if !reflect.DeepEqual(askedIDs(t, ft.Calls()[1]), []string{b}) {
		t.Fatalf("second call asked: %v", askedIDs(t, ft.Calls()[1]))
	}
}

func TestWaitManyPendingOnTimeoutNeverErrors(t *testing.T) {
	all := ids(2)
	both := batchR([]map[string]any{orderRaw(map[string]any{"order_id": all[0], "status": "completed"}), orderRaw(map[string]any{"order_id": all[1], "status": "pending"})}, nil)
	onlyB := batchOf(all[1:], "pending")
	ft := newFake(both, onlyB, onlyB, onlyB)
	clk := newClock()
	c := newClient(t, ft, clk)
	t0 := clk.Now()
	res, err := c.Orders.WaitMany(ctx, all, &shop2topup.WaitOptions{PollInterval: 3 * time.Second, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, clk.Now().Sub(t0), 10*time.Second, "elapsed")
	eq(t, len(res.Finished), 1, "finished")
	eq(t, res.Finished[0].ID, all[0], "finished id")
	eq(t, len(res.Pending), 1, "pending")
	eq(t, res.Pending[0].ID, all[1], "pending id")
	eq(t, res.Pending[0].Status, shop2topup.StatusPending, "pending status")
	eq(t, len(res.NotFound), 0, "notFound")
}

func TestWaitMany120IdsChunksOf50RoundRobin(t *testing.T) {
	all := ids(120)
	var tt = t
	reply := fnR(func(c *call) responder { return batchOf(askedIDs(tt, c), "pending") })
	ft := newFake(reply, reply, reply, reply)
	c := newClient(t, ft, nil)
	res, err := c.Orders.WaitMany(ctx, all, &shop2topup.WaitOptions{FirstPollDelay: 30 * time.Second, PollInterval: 30 * time.Second, Timeout: 120 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var sizes []int
	var firsts []string
	for _, cl := range ft.Calls() {
		a := askedIDs(t, cl)
		sizes = append(sizes, len(a))
		firsts = append(firsts, a[0])
	}
	if !reflect.DeepEqual(sizes, []int{50, 50, 20, 50}) {
		t.Fatalf("sizes: %v", sizes)
	}
	if !reflect.DeepEqual(firsts, []string{all[0], all[50], all[100], all[0]}) {
		t.Fatalf("firsts: %v", firsts)
	}
	eq(t, len(res.Pending), 120, "pending")
	eq(t, len(res.Unchecked), 0, "unchecked")
}

func TestWaitMany429KeepsWaitingAndUnchecked(t *testing.T) {
	all := ids(60)
	var tt = t
	reply := fnR(func(c *call) responder { return batchOf(askedIDs(tt, c), "completed") })
	ft := newFake(limited(45), reply, reply)
	clk := newClock()
	c := newClient(t, ft, clk, shop2topup.WithMaxRetries(0))
	res, err := c.Orders.WaitMany(ctx, all, &shop2topup.WaitOptions{PollInterval: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(clk.Sleeps(), durs(2*time.Second, 45*time.Second, 30*time.Second)) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
	eq(t, len(res.Finished), 60, "finished")

	ft2 := newFake(reply)
	c2 := newClient(t, ft2, nil)
	res2, err := c2.Orders.WaitMany(ctx, all, &shop2topup.WaitOptions{FirstPollDelay: 30 * time.Second, PollInterval: 30 * time.Second, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(res2.Finished), 50, "finished")
	eq(t, len(res2.Unchecked), 10, "unchecked")
	eq(t, len(res2.Pending), 0, "pending")
}
