package shop2topup_test

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

const myID = "01912345-6789-7abc-8def-0123456789ab"

func created(o map[string]any) responder {
	return jsonR(201, map[string]any{"success": true, "data": map[string]any{"success": true, "data": o}})
}

func duplicate() responder {
	return jsonR(409, errBody("DUPLICATE_ORDER", map[string]any{"action": "CHECK_ORDER", "message": "Order with this order_id already exists"}))
}

func sentOrderID(t *testing.T, c *call) string {
	t.Helper()
	return bodyMap(t, c.Body)["order_id"].(string)
}

func echoCreated(over map[string]any) responder {
	return fnR(func(c *call) responder {
		var b map[string]any
		_ = json.Unmarshal([]byte(c.Body), &b)
		o := map[string]any{"order_id": b["order_id"]}
		for k, v := range over {
			o[k] = v
		}
		return created(orderRaw(o))
	})
}

func TestBuyEnvelopeExactBodyAndUUIDv4(t *testing.T) {
	ft := newFake(echoCreated(nil))
	c := newClient(t, ft, nil)
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, Quantity: 2, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "123456789", "server": "Asia"}})
	if err != nil {
		t.Fatal(err)
	}
	call := ft.Calls()[0]
	eq(t, call.Path, "/orders/create", "path")
	eq(t, call.Method, "POST", "method")
	id := sentOrderID(t, call)
	if !uuidV4.MatchString(id) {
		t.Fatalf("order_id %q is not a UUID v4", id)
	}
	want := fmt.Sprintf(`{"order_id":%q,"sub_category_id":999,"quantity":2,"requirements":{"player_id":"123456789","server":"Asia"},"expected_unit_price":"0.950000"}`, id)
	eq(t, call.Body, want, "exact body")
	eq(t, order.ID, id, "order id")
	eq(t, order.Status, shop2topup.StatusPending, "status")
	eq(t, order.IsFinished, false, "isFinished")
	eq(t, order.Charged, shop2topup.Money("0.950000"), "charged")
	eq(t, order.AlreadyExisted, false, "alreadyExisted")
	eq(t, order.PackName, "FF 100 Diamonds", "packName")
}

func TestBuyCallerOrderIDGiftCardDefaultQuantityAndSingleEnvelope(t *testing.T) {
	ft := newFake(
		created(orderRaw(map[string]any{"order_id": myID, "player_id": "", "player_name": nil})),
		// Rule 10: the order directly at `data` (double envelope removed) is read too.
		jsonR(201, map[string]any{"success": true, "data": orderRaw(map[string]any{"order_id": myID})}),
	)
	c := newClient(t, ft, nil)
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 5, ExpectedPrice: "9.500000"})
	if err != nil {
		t.Fatal(err)
	}
	sent := bodyMap(t, ft.Calls()[0].Body)
	eq(t, sent["order_id"].(string), myID, "order_id")
	eq(t, sent["quantity"].(float64), 1, "default quantity")
	if !reflect.DeepEqual(sent["requirements"], map[string]any{}) {
		t.Fatalf("requirements: %v", sent["requirements"])
	}
	eq(t, order.PlayerID, "", "empty player_id → empty")
	eq(t, order.PlayerName, "", "null player_name → empty")
	order2, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 5, ExpectedPrice: "9.500000"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, order2.ID, myID, "single envelope order id")
}

func TestBuyLocalRefusalsMakeZeroHTTPCalls(t *testing.T) {
	ft := newFake()
	c := newClient(t, ft, nil)
	cases := []struct {
		p    shop2topup.BuyParams
		code string
	}{
		{shop2topup.BuyParams{PackID: 1}, shop2topup.CodeMissingExpectedPrice},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: "abc"}, shop2topup.CodeMissingExpectedPrice},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: "-1.000000"}, shop2topup.CodeMissingExpectedPrice},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: " 1.000000"}, shop2topup.CodeMissingExpectedPrice},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1e2"}, shop2topup.CodeMissingExpectedPrice},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000", Quantity: -1}, shop2topup.CodeInvalidQuantity},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000", OrderID: "order-1"}, shop2topup.CodeInvalidUUIDFormat},
		{shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000", OrderID: "../account"}, shop2topup.CodeInvalidUUIDFormat},
	}
	for _, tc := range cases {
		_, err := c.Orders.Buy(ctx, tc.p)
		e := wantCode(t, err, tc.code)
		eq(t, e.Action, shop2topup.ActionFixInput, "action")
		eq(t, e.Retryable, false, "retryable")
		eq(t, e.Status, 0, "status")
		eq(t, e.OrderID, tc.p.OrderID, "orderId")
	}
	_, err := c.Orders.Get(ctx, "not-a-uuid")
	wantCode(t, err, shop2topup.CodeInvalidUUIDFormat)
	eq(t, len(ft.Calls()), 0, "HTTP calls")
}

func TestBuyTimeoutThenDuplicateOrderReturnsExistingOrder(t *testing.T) {
	read := fnR(func(c *call) responder {
		return jsonR(200, map[string]any{"success": true, "data": orderRaw(map[string]any{"order_id": strings.TrimPrefix(c.Path, "/orders/")})})
	})
	ft := newFake(hang(), duplicate(), read)
	clk := newClock()
	c := newClient(t, ft, clk, shop2topup.WithTimeout(30*time.Millisecond))
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	calls := ft.Calls()
	eq(t, len(calls), 3, "calls")
	eq(t, calls[0].Path, "/orders/create", "first")
	eq(t, calls[1].Path, "/orders/create", "second")
	eq(t, calls[1].Body, calls[0].Body, "byte-identical body on every attempt")
	id := sentOrderID(t, calls[0])
	eq(t, calls[2].Method, "GET", "read method")
	eq(t, calls[2].URL, testBase+"/orders/"+id, "read url")
	eq(t, order.ID, id, "order id")
	eq(t, order.AlreadyExisted, true, "alreadyExisted")
	eq(t, len(clk.Sleeps()), 1, "one back-off sleep")
	between(t, clk.Sleeps()[0], 500*time.Millisecond, 750*time.Millisecond)
}

func TestBuy5xxTransportErrorThenSuccessIdenticalBodies(t *testing.T) {
	ft := newFake(
		jsonR(500, errBody("INTERNAL_ERROR", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": 1})),
		netErr("connection reset by peer"),
		echoCreated(nil),
	)
	c := newClient(t, ft, nil)
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 999, ExpectedPrice: "0.950000", Fields: map[string]string{"player_id": "1"}})
	if err != nil {
		t.Fatal(err)
	}
	calls := ft.Calls()
	eq(t, len(calls), 3, "calls")
	eq(t, calls[1].Body, calls[0].Body, "body 2")
	eq(t, calls[2].Body, calls[0].Body, "body 3")
	eq(t, order.ID, sentOrderID(t, calls[0]), "id")
	eq(t, order.AlreadyExisted, false, "alreadyExisted")
}

func TestBuyDuplicateOnFirstAttemptReturnsExisting(t *testing.T) {
	ft := newFake(duplicate(), jsonR(200, map[string]any{"success": true, "data": orderRaw(map[string]any{"order_id": myID, "status": "completed"})}))
	c := newClient(t, ft, nil)
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, order.ID, myID, "id")
	eq(t, order.Status, shop2topup.StatusCompleted, "status")
	eq(t, order.AlreadyExisted, true, "alreadyExisted")
	eq(t, len(ft.Calls()), 2, "calls")
}

func TestBuyDuplicateThenReadFailsReturnsReadError(t *testing.T) {
	ft := newFake(duplicate(), jsonR(404, errBody("ORDER_NOT_FOUND", nil)))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	e := wantCode(t, err, shop2topup.CodeOrderNotFound)
	eq(t, e.Status, 404, "status")
	eq(t, e.OrderID, myID, "orderId")
	// Contract §10.15: the server just said the order exists, so a failed read never invites a new id.
	eq(t, e.OrderMayExist(), true, "OrderMayExist forced true after DUPLICATE_ORDER")

	// A plain Get with the same 404 (no DUPLICATE_ORDER before it) is still false.
	ft2 := newFake(jsonR(404, errBody("ORDER_NOT_FOUND", nil)))
	_, err = newClient(t, ft2, nil).Orders.Get(ctx, myID)
	eq(t, wantCode(t, err, shop2topup.CodeOrderNotFound).OrderMayExist(), false, "plain Get 404")
}

func TestBuyNoRetryOn400ErrorCarriesSDKMadeOrderID(t *testing.T) {
	ft := newFake(jsonR(400, errBody("INSUFFICIENT_BALANCE", map[string]any{"action": "TOP_UP"})))
	clk := newClock()
	c := newClient(t, ft, clk)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{PackID: 1, ExpectedPrice: "1.000000", Fields: map[string]string{"player_id": "1"}})
	e := wantCode(t, err, shop2topup.CodeInsufficientBalance)
	eq(t, e.IsInsufficientBalance(), true, "isInsufficientBalance")
	eq(t, e.OrderID, sentOrderID(t, ft.Calls()[0]), "orderId")
	eq(t, len(ft.Calls()), 1, "calls")
	eq(t, len(clk.Sleeps()), 0, "sleeps")
}

func TestBuy2xxWithoutOrderIsUnexpectedResponseWithOrderID(t *testing.T) {
	ft := newFake(jsonR(201, map[string]any{"success": true, "data": map[string]any{"success": true}}))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: myID, PackID: 1, ExpectedPrice: "1.000000"})
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.OrderID, myID, "orderId")
	eq(t, len(ft.Calls()), 1, "calls")
}

func TestGetUnitsCodesSummaryAndErrors(t *testing.T) {
	ft := newFake(
		jsonR(200, map[string]any{"success": true, "data": orderRaw(map[string]any{
			"order_id": myID, "status": "partial", "quantity": 2, "charged_amount": "1.900000",
			"sub_transactions": []any{
				map[string]any{"id": 1, "status": "completed", "player_id": "1", "player_name": "P", "amount": "0.950000", "created_at": "2026-12-02T10:00:00Z", "completed_at": "2026-12-02T10:01:00Z", "retry_count": 0},
				map[string]any{"id": 2, "status": "refunded", "player_id": "1", "player_name": "P", "amount": "0.950000", "created_at": "2026-12-02T10:00:00Z", "completed_at": "2026-12-02T12:00:00Z"},
			},
			"sub_transaction_summary": map[string]any{"total": 2, "completed": 1, "failed": 0, "pending": 0, "processing": 0, "retrying": 0, "refunded": 1},
		})}),
		jsonR(200, map[string]any{"success": true, "data": orderRaw(map[string]any{"order_id": myID, "status": "completed", "vouchers": []any{
			map[string]any{"code": "XXXX-1", "serial_number": "SN1", "expiry_date": "2026-12-31T00:00:00Z"},
			map[string]any{"code": "XXXX-2", "serial_number": nil, "expiry_date": nil},
		}})}),
		jsonR(404, errBody("ORDER_NOT_FOUND", nil)),
	)
	c := newClient(t, ft, nil)
	partial, err := c.Orders.Get(ctx, myID)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, partial.Status, shop2topup.StatusPartial, "status")
	eq(t, partial.IsFinished, true, "isFinished")
	if !reflect.DeepEqual(*partial.Summary, shop2topup.OrderSummary{Total: 2, Completed: 1, Pending: 0, Refunded: 1}) {
		t.Fatalf("summary: %+v", *partial.Summary)
	}
	eq(t, len(partial.Units), 2, "units")
	eq(t, partial.Units[0].N, 1, "n")
	eq(t, partial.Units[1].Status, shop2topup.StatusRefunded, "unit 2 status")
	eq(t, partial.Units[0].Amount, shop2topup.Money("0.950000"), "amount")
	if partial.Units[1].FinishedAt == nil || partial.Units[1].FinishedAt.Hour() != 12 {
		t.Fatalf("finishedAt: %v", partial.Units[1].FinishedAt)
	}
	eq(t, partial.CreatedAt.Equal(time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)), true, "createdAt")
	eq(t, partial.FinishedAt == nil, true, "finishedAt nil")
	gift, err := c.Orders.Get(ctx, myID)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(gift.Codes), 2, "codes")
	eq(t, gift.Codes[0].Code, "XXXX-1", "code")
	eq(t, gift.Codes[0].Serial, "SN1", "serial")
	eq(t, gift.Codes[0].ExpiresAt != nil, true, "expiresAt")
	eq(t, gift.Codes[1].Serial, "", "serial empty")
	eq(t, gift.Codes[1].ExpiresAt == nil, true, "expiresAt nil")
	_, err = c.Orders.Get(ctx, myID)
	e := wantCode(t, err, shop2topup.CodeOrderNotFound)
	eq(t, e.OrderID, myID, "orderId")
	eq(t, len(ft.Calls()), 3, "calls")
}

func ids(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	return out
}

func batchR(orders []map[string]any, notFound []string) responder {
	list := make([]any, len(orders))
	for i, o := range orders {
		list[i] = o
	}
	if notFound == nil {
		notFound = []string{}
	}
	return jsonR(200, map[string]any{"success": true, "data": map[string]any{"orders": list, "not_found": notFound}})
}

func askedIDs(t *testing.T, c *call) []string {
	t.Helper()
	var b struct {
		OrderIDs []string `json:"order_ids"`
	}
	if err := json.Unmarshal([]byte(c.Body), &b); err != nil {
		t.Fatal(err)
	}
	return b.OrderIDs
}

func TestGetManySplitsIntoCallsOf50(t *testing.T) {
	all := ids(120)
	var tt = t
	reply := fnR(func(c *call) responder {
		asked := askedIDs(tt, c)
		var os []map[string]any
		for _, id := range asked[1:] {
			os = append(os, orderRaw(map[string]any{"order_id": id}))
		}
		return batchR(os, []string{asked[0]})
	})
	ft := newFake(reply, reply, reply)
	c := newClient(t, ft, nil)
	res, err := c.Orders.GetMany(ctx, all)
	if err != nil {
		t.Fatal(err)
	}
	var sizes []int
	for _, cl := range ft.Calls() {
		sizes = append(sizes, len(askedIDs(t, cl)))
	}
	if !reflect.DeepEqual(sizes, []int{50, 50, 20}) {
		t.Fatalf("sizes: %v", sizes)
	}
	eq(t, len(res.Orders), 117, "orders")
	if !reflect.DeepEqual(res.NotFound, []string{all[0], all[50], all[100]}) {
		t.Fatalf("notFound: %v", res.NotFound)
	}
	empty, err := c.Orders.GetMany(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, len(empty.Orders)+len(empty.NotFound), 0, "empty")
	eq(t, len(ft.Calls()), 3, "calls")
}

func TestListQueryAndPagination(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": map[string]any{
		"orders": []any{orderRaw(map[string]any{"status": "completed"})}, "pagination": map[string]any{"page": 1, "limit": 2, "total": 7, "totalPages": 4},
	}}))
	c := newClient(t, ft, nil)
	page, err := c.Orders.List(ctx, &shop2topup.ListParams{
		Status: shop2topup.StatusCompleted, Limit: 2, Page: 1,
		From: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(ft.Calls()[0].URL)
	eq(t, u.Path, "/endpoints/v1/orders", "path")
	want := url.Values{"page": {"1"}, "limit": {"2"}, "status": {"completed"}, "created_after": {"2026-01-01T00:00:00.000Z"}, "created_before": {"2026-12-31T23:59:59.000Z"}}
	if !reflect.DeepEqual(u.Query(), want) {
		t.Fatalf("query: %v", u.Query())
	}
	eq(t, page.Orders[0].Status, shop2topup.StatusCompleted, "status")
	if !reflect.DeepEqual([]int{page.Page, page.Limit, page.Total, page.TotalPages}, []int{1, 2, 7, 4}) {
		t.Fatalf("pagination: %+v", page)
	}
}

func pageOf(n, total int) responder {
	return jsonR(200, map[string]any{"success": true, "data": map[string]any{
		"orders":     []any{orderRaw(map[string]any{"order_id": fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", n)})},
		"pagination": map[string]any{"page": n, "limit": 1, "total": total, "totalPages": total},
	}})
}

func limited(seconds int) responder {
	return jsonR(429, errBody("RATE_LIMIT_EXCEEDED", map[string]any{"action": "RETRY_LATER", "retryable": true, "retry_after": seconds}), "Retry-After", fmt.Sprint(seconds))
}

func TestListAllWalksPagesAnd429SleepsAndGoesOn(t *testing.T) {
	ft := newFake(pageOf(1, 3), limited(50), pageOf(2, 3), pageOf(3, 3))
	clk := newClock()
	c := newClient(t, ft, clk, shop2topup.WithMaxRetries(0))
	it := c.Orders.ListAll(ctx, &shop2topup.ListParams{Status: shop2topup.StatusCompleted, Limit: 1})
	var got []string
	for it.Next() {
		got = append(got, it.Order().ID[len(it.Order().ID)-1:])
	}
	if err := it.Err(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"1", "2", "3"}) {
		t.Fatalf("ids: %v", got)
	}
	eq(t, len(ft.Calls()), 4, "calls")
	if !reflect.DeepEqual(clk.Sleeps(), []time.Duration{50 * time.Second}) {
		t.Fatalf("sleeps: %v", clk.Sleeps())
	}
	u, _ := url.Parse(ft.Calls()[3].URL)
	eq(t, u.Query().Get("page"), "3", "page 3")
}

func TestListAllDefaultLimit100AndErrorStops(t *testing.T) {
	ft := newFake(jsonR(400, errBody("INVALID_PAGINATION", nil)))
	c := newClient(t, ft, nil)
	it := c.Orders.ListAll(ctx, nil)
	if it.Next() {
		t.Fatal("Next should be false")
	}
	wantCode(t, it.Err(), shop2topup.CodeInvalidPagination)
	u, _ := url.Parse(ft.Calls()[0].URL)
	eq(t, u.Query().Get("limit"), "100", "default limit")
	eq(t, u.Query().Get("page"), "1", "default page")
}

func TestUnexpectedResponseNonJSONKeepsStatusAnd500Chars(t *testing.T) {
	ft := newFake(textR(200, strings.Repeat("x", 2000)))
	c := newClient(t, ft, nil)
	_, err := c.Orders.Get(ctx, myID)
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Status, 200, "status")
	eq(t, len(e.Details["body"].(string)), 500, "body snippet")
	eq(t, e.OrderID, myID, "orderId")
	eq(t, len(ft.Calls()), 1, "calls")
}
