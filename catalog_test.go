package shop2topup_test

import (
	"context"
	"net/url"
	"reflect"
	"testing"

	shop2topup "github.com/shop2topup/sdk-go"
)

var ctx = context.Background()

func TestAccountEnvelopeAccountKeyMoneyAsText(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "account": map[string]any{"email": "partner@example.com", "wallet": "1250.500000"}}))
	c := newClient(t, ft, nil)
	acc, err := c.Account.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, acc.Email, "partner@example.com", "email")
	eq(t, acc.Balance, shop2topup.Money("1250.500000"), "balance")
	eq(t, bodyMap(t, string(acc.Raw))["wallet"].(string), "1250.500000", "raw wallet")
	eq(t, ft.Calls()[0].URL, testBase+"/account", "url")
}

func TestAccountDataEnvelopeIsUnexpectedResponseNotRetried(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": map[string]any{"email": "x", "wallet": "1.000000"}}))
	c := newClient(t, ft, nil)
	_, err := c.Account.Get(ctx)
	e := wantCode(t, err, shop2topup.CodeUnexpectedResponse)
	eq(t, e.Action, shop2topup.ActionRetryLater, "action")
	eq(t, e.Retryable, true, "retryable")
	eq(t, e.Status, 200, "status")
	if len([]rune(e.Details["body"].(string))) > 500 {
		t.Fatal("details.body longer than 500")
	}
	eq(t, len(ft.Calls()), 1, "calls")
}

func TestCatalogGamesCategoriesQueryAndMapping(t *testing.T) {
	ft := newFake(
		jsonR(200, map[string]any{"success": true, "data": []any{map[string]any{"id": 1, "name": "Mobile Games", "description": "d", "image_url": "https://img/1.webp"}}}),
		jsonR(200, map[string]any{"success": true, "data": []any{
			map[string]any{"id": 12, "name": "Free Fire", "description": nil, "big_category_id": 1, "big_category_name": "Mobile Games", "region_note": "Players from Thailand only."},
			map[string]any{"id": 13, "name": "Free Fire SG", "description": nil, "big_category_id": 1, "big_category_name": "Mobile Games"},
		}}),
		jsonR(200, map[string]any{"success": true, "data": []any{}}),
	)
	c := newClient(t, ft, nil, shop2topup.WithCatalogCache(0))
	games, err := c.Catalog.Games(ctx, &shop2topup.CatalogOptions{Locale: "fr", WithImages: true})
	if err != nil {
		t.Fatal(err)
	}
	g := games[0]
	eq(t, g.ID, int64(1), "id")
	eq(t, g.Name, "Mobile Games", "name")
	eq(t, g.Description, "d", "description")
	eq(t, g.ImageURL, "https://img/1.webp", "imageUrl")
	cats, err := c.Catalog.Categories(ctx, &shop2topup.CategoriesParams{GameID: 1})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, cats[0].GameID, int64(1), "gameId")
	eq(t, cats[0].GameName, "Mobile Games", "gameName")
	eq(t, cats[0].ImageURL, "", "imageUrl")
	eq(t, cats[0].RegionNote, "Players from Thailand only.", "regionNote")
	eq(t, cats[1].RegionNote, "", "no region_note on the wire")
	if _, err := c.Catalog.Games(ctx, nil); err != nil {
		t.Fatal(err)
	}
	calls := ft.Calls()
	u0, _ := url.Parse(calls[0].URL)
	eq(t, u0.Path, "/endpoints/v1/catalog/big-categories", "path")
	eq(t, u0.Query().Get("locale"), "fr", "locale")
	eq(t, u0.Query().Get("for_ui"), "true", "for_ui")
	eq(t, calls[1].URL, testBase+"/catalog/categories?bigCategoryId=1", "categories url")
	eq(t, calls[2].URL, testBase+"/catalog/big-categories", "games url without options")
}

func TestCatalogPacksListPriceNumberToSixDecimalMoney(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": []any{
		map[string]any{"id": 999, "item_id": 999, "name": "FF 100 Diamonds", "description": "100", "category_id": 12, "category_name": "Free Fire", "price": 0.95, "in_stock": true, "product_type": "topup", "fulfillment_type": "api", "returns_voucher": false},
		map[string]any{"item_id": 1001, "name": "Steam 10", "category_id": 30, "price": 10, "in_stock": false, "product_type": "voucher"},
		map[string]any{"item_id": 1002, "name": "Big", "category_id": 30, "price": 1234.5, "in_stock": true, "product_type": "voucher"},
	}}))
	c := newClient(t, ft, nil, shop2topup.WithCatalogCache(0))
	packs, err := c.Catalog.Packs(ctx, &shop2topup.PacksParams{CategoryID: 12})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ft.Calls()[0].URL, testBase+"/catalog/subcategories?categoryId=12", "url")
	p := packs[0]
	eq(t, p.ID, int64(999), "id")
	eq(t, p.Price, shop2topup.Money("0.950000"), "price")
	eq(t, p.Type, shop2topup.PackTypeTopup, "type")
	eq(t, p.InStock, true, "inStock")
	eq(t, p.CategoryID, int64(12), "categoryId")
	eq(t, p.CategoryName, "Free Fire", "categoryName")
	eq(t, p.PricesLocked, false, "pricesLocked")
	eq(t, bodyMap(t, string(p.Raw))["fulfillment_type"].(string), "api", "deprecated field kept in raw")
	eq(t, packs[1].Price, shop2topup.Money("10.000000"), "price 10")
	eq(t, packs[1].Type, shop2topup.PackTypeVoucher, "type voucher")
	eq(t, packs[1].InStock, false, "inStock false")
	eq(t, packs[2].Price, shop2topup.Money("1234.500000"), "price 1234.5")
}

func TestCatalogPacksExactDecimalTextNoFloatRounding(t *testing.T) {
	// Raw JSON number texts that float64 cannot hold exactly.
	body := `{"success":true,"data":[` +
		`{"item_id":1,"price":0.1},` +
		`{"item_id":2,"price":2.675},` +
		`{"item_id":3,"price":12345678901.123456},` +
		`{"item_id":4,"price":0.000001},` +
		`{"item_id":5,"price":"0.95"},` +
		`{"item_id":6,"price":"1.1234567"},` +
		`{"item_id":7,"price":1e2}]}`
	ft := newFake(textR(200, body, "Content-Type", "application/json"))
	c := newClient(t, ft, nil)
	packs, err := c.Catalog.Packs(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []shop2topup.Money{"0.100000", "2.675000", "12345678901.123456", "0.000001", "0.950000", "1.1234567", "100.000000"}
	for i, w := range want {
		eq(t, packs[i].Price, w, "price")
	}
}

func TestCatalogPacksPricesLocked(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "prices_locked": true, "data": []any{
		map[string]any{"item_id": 999, "name": "FF 100", "category_id": 12, "in_stock": true, "product_type": "topup"},
		map[string]any{"item_id": 1000, "name": "FF 200", "category_id": 12, "price": 1.5, "in_stock": false, "product_type": "topup"},
	}}))
	c := newClient(t, ft, nil)
	packs, err := c.Catalog.Packs(ctx, &shop2topup.PacksParams{CategoryID: 12})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packs {
		eq(t, p.Price, shop2topup.Money(""), "price when locked")
		eq(t, p.PricesLocked, true, "pricesLocked")
	}
	eq(t, packs[0].InStock, true, "inStock")
}

func TestCatalogPriceExactAndReloadRequired(t *testing.T) {
	ft := newFake(
		jsonR(200, map[string]any{"success": true, "data": map[string]any{"item_id": 999, "item_name": "FF 100 Diamonds", "unit_price": "0.950000", "currency": "USD", "original_price": "0.990000", "discount_applied": 0.04, "in_stock": true, "timestamp": "2024-06-15T12:00:00Z"}}),
		jsonR(403, errBody("RELOAD_REQUIRED", map[string]any{"action": "TOP_UP", "message": "Reload your account to see prices."})),
	)
	c := newClient(t, ft, nil)
	p, err := c.Catalog.Price(ctx, 999)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ft.Calls()[0].URL, testBase+"/catalog/subcategory/999/price", "url")
	eq(t, p.PackID, int64(999), "packId")
	eq(t, p.PackName, "FF 100 Diamonds", "packName")
	eq(t, p.Price, shop2topup.Money("0.950000"), "price")
	eq(t, p.ListPrice, shop2topup.Money("0.990000"), "listPrice")
	eq(t, p.Discount, shop2topup.Money("0.040000"), "discount")
	eq(t, p.InStock, true, "inStock")
	if p.At == nil || p.At.Format("2006-01-02T15:04:05Z") != "2024-06-15T12:00:00Z" {
		t.Fatalf("at: %v", p.At)
	}
	_, err = c.Catalog.Price(ctx, 999)
	e := wantCode(t, err, shop2topup.CodeReloadRequired)
	eq(t, e.Action, shop2topup.ActionTopUp, "action")
	eq(t, e.Status, 403, "status")
	eq(t, len(ft.Calls()), 2, "calls")
}

func TestCatalogFields(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": []any{
		map[string]any{"field_name": "player_id", "data_type": "text", "placeholder": "Enter player ID"},
		map[string]any{"field_name": "server", "data_type": "single_select", "placeholder": "Select server", "select_options": []string{"Asia", "Europe"}},
	}}))
	c := newClient(t, ft, nil)
	fields, err := c.Catalog.Fields(ctx, 12)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ft.Calls()[0].URL, testBase+"/catalog/category/12/requirements", "url")
	eq(t, fields[0].Name, "player_id", "name")
	eq(t, fields[0].Type, "text", "type")
	eq(t, fields[0].Placeholder, "Enter player ID", "placeholder")
	eq(t, len(fields[0].Options), 0, "no options")
	if !reflect.DeepEqual(fields[1].Options, []string{"Asia", "Europe"}) {
		t.Fatalf("options: %v", fields[1].Options)
	}
}

func TestCatalogFieldsNoRequirementsFoundIsEmptyAndActionNoneKept(t *testing.T) {
	noReq := jsonR(404, map[string]any{"success": false, "error": map[string]any{
		"code": "NO_REQUIREMENTS_FOUND", "message": "No requirements found for this category", "action": "NONE", "retryable": false, "retry_after": nil,
	}})
	ft := newFake(noReq, jsonR(404, errBody("ITEM_NOT_FOUND", nil)), noReq)
	c := newClient(t, ft, nil)
	fields, err := c.Catalog.Fields(ctx, 30)
	if err != nil {
		t.Fatalf("NO_REQUIREMENTS_FOUND must be no fields, got %v", err)
	}
	if fields == nil || len(fields) != 0 {
		t.Fatalf("want an empty, non-nil slice, got %#v", fields)
	}
	// Only that code: another 404 is still an error.
	_, err = c.Catalog.Fields(ctx, 31)
	wantCode(t, err, shop2topup.CodeItemNotFound)
	eq(t, len(ft.Calls()), 2, "calls, no retry")
	// Elsewhere the server's action NONE passes through unchanged (not the catalog's RETRY_LATER).
	_, err = c.Account.Get(ctx)
	e := wantCode(t, err, shop2topup.CodeNoRequirementsFound)
	eq(t, e.Action, shop2topup.ActionNone, "action NONE kept")
	eq(t, e.Retryable, false, "server retryable kept")
}

func TestServerActionUnknownStringKeptUnchanged(t *testing.T) {
	ft := newFake(jsonR(400, map[string]any{"success": false, "error": map[string]any{"code": "OUT_OF_STOCK", "message": "m", "action": "SOMETHING_NEW"}}))
	c := newClient(t, ft, nil)
	_, err := c.Catalog.Price(ctx, 1)
	e := wantCode(t, err, shop2topup.CodeOutOfStock)
	eq(t, e.Action, "SOMETHING_NEW", "server action wins over the catalog's")
	eq(t, e.Retryable, true, "catalog retryable used when the server sends none")
}

func TestCatalogFindCaseAndAccentInsensitive(t *testing.T) {
	route := fnR(func(c *call) responder {
		switch c.Path {
		case "/catalog/big-categories":
			return jsonR(200, map[string]any{"success": true, "data": []any{map[string]any{"id": 1, "name": "SDK Bench Game"}, map[string]any{"id": 2, "name": "Other"}}})
		case "/catalog/categories":
			return jsonR(200, map[string]any{"success": true, "data": []any{
				map[string]any{"id": 10, "name": "Bench Top-ups", "big_category_id": 1},
				map[string]any{"id": 11, "name": "Bench Cards", "big_category_id": 1},
				map[string]any{"id": 20, "name": "Pokémon Cards", "big_category_id": 2},
			}})
		default:
			return jsonR(200, map[string]any{"success": true, "data": []any{
				map[string]any{"item_id": 1, "name": "T OK", "category_id": 10, "price": 1, "in_stock": true, "product_type": "topup"},
				map[string]any{"item_id": 2, "name": "G OK", "category_id": 11, "price": 2, "in_stock": true, "product_type": "voucher"},
				map[string]any{"item_id": 3, "name": "Pokemon 10", "category_id": 20, "price": 3, "in_stock": true, "product_type": "voucher"},
				map[string]any{"item_id": 4, "name": "Café Crème", "category_id": 20, "price": 4, "in_stock": true, "product_type": "voucher"},
			}})
		}
	})
	ft := newFake(repeat(route, 9)...)
	c := newClient(t, ft, nil, shop2topup.WithCatalogCache(0))
	ids := func(text string, o *shop2topup.FindOptions) []int64 {
		packs, err := c.Catalog.Find(ctx, text, o)
		if err != nil {
			t.Fatal(err)
		}
		out := []int64{}
		for _, p := range packs {
			out = append(out, p.ID)
		}
		return out
	}
	if got := ids("sdk  BENCH", nil); !reflect.DeepEqual(got, []int64{1, 2}) {
		t.Fatalf("sdk bench: %v", got)
	}
	if got := ids("pokemon", nil); !reflect.DeepEqual(got, []int64{3, 4}) {
		t.Fatalf("pokemon: %v", got)
	}
	if got := ids("cafe creme", &shop2topup.FindOptions{Type: shop2topup.PackTypeVoucher}); !reflect.DeepEqual(got, []int64{4}) {
		t.Fatalf("cafe creme: %v", got)
	}
	eq(t, len(ft.Calls()), 9, "calls")
}

func TestPlayersCheckBodyAndMapping(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": map[string]any{"player_id": "123456789", "player_name": "ProGamer99", "region": "Asia", "zone_id": "os_asia"}}))
	c := newClient(t, ft, nil)
	p, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1024, PlayerID: "123456789", Fields: map[string]string{"zone_id": "os_asia", "level": "5"}})
	if err != nil {
		t.Fatal(err)
	}
	call := ft.Calls()[0]
	eq(t, call.Path, "/player/validate", "path")
	eq(t, call.Method, "POST", "method")
	got := bodyMap(t, call.Body)
	want := map[string]any{"zone_id": "os_asia", "level": "5", "sub_category_id": float64(1024), "player_id": "123456789"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body: %v", got)
	}
	eq(t, p.Needed, true, "needed")
	eq(t, p.PlayerID, "123456789", "playerId")
	eq(t, p.PlayerName, "ProGamer99", "playerName")
	eq(t, p.Region, "Asia", "region")
	eq(t, p.ZoneID, "os_asia", "zoneId")
}

func TestPlayersCheckNotNeededIsSuccess(t *testing.T) {
	ft := newFake(jsonR(200, map[string]any{"success": true, "data": map[string]any{"validated": false, "reason": "NO_PLAYER_VALIDATION_REQUIRED"}}))
	c := newClient(t, ft, nil)
	p, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: 1, PlayerID: "x"})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, p.Needed, false, "needed")
	eq(t, p.PlayerID+p.PlayerName+p.Region+p.ZoneID, "", "other fields empty")
}
