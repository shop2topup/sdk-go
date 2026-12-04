//go:build go1.23

package shop2topup_test

import (
	"testing"

	shop2topup "github.com/shop2topup/sdk-go"
)

func TestOrdersAllRangeOverFunc(t *testing.T) {
	ft := newFake(pageOf(1, 2), pageOf(2, 2))
	c := newClient(t, ft, nil)
	n := 0
	for o, err := range c.Orders.All(ctx, &shop2topup.ListParams{Limit: 1}) {
		if err != nil {
			t.Fatal(err)
		}
		if o == nil {
			t.Fatal("nil order")
		}
		n++
	}
	eq(t, n, 2, "orders")

	ft2 := newFake(jsonR(400, errBody("INVALID_PAGINATION", nil)))
	c2 := newClient(t, ft2, nil)
	var last error
	for _, err := range c2.Orders.All(ctx, nil) {
		last = err
	}
	wantCode(t, last, shop2topup.CodeInvalidPagination)
}

// C2 (SDK_CONTRACT.md §10.20): fails if All yields a row without an order id (a prepaid-code
// purchase in GET /orders).
func TestOrdersAllSkipsRowsWithoutOrderID(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": map[string]any{
		"orders":     []any{orderRaw(map[string]any{"order_id": ""}), orderRaw(map[string]any{"order_id": myID})},
		"pagination": map[string]any{"page": 1, "limit": 100, "total": 2, "totalPages": 1},
	}}))
	c := newClient(t, ft, nil)
	var got []string
	for o, err := range c.Orders.All(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, o.ID)
	}
	if len(got) != 1 || got[0] != myID {
		t.Fatalf("ids: %q", got)
	}
}
