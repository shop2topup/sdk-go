# AGENTS.md — github.com/shop2topup/sdk-go (Go)

Instructions for AI coding tools that write code with this SDK. Follow every rule; each one prevents a real loss.

## Rules

1. **The key stays on the server.** Read it from the environment: `shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))` (or `New("")`, which reads the same variable). Never hard-code it, never send it to a browser, mobile app or log. Check `c.Err()` once at start-up.
2. **Money is `shop2topup.Money`, a string.** Prices, balances and charges are six-decimal strings (`"0.950000"`). Never `strconv.ParseFloat` them or store them as `float64`. Store as text / `NUMERIC(18,6)`; compute with integer micro-units or a decimal library.
3. **Store your order id before `Buy`.** `id := shop2topup.NewOrderID()`, save it with your own order row, then `c.Orders.Buy(ctx, shop2topup.BuyParams{OrderID: id, ...})`. **Retrying with the same `OrderID` is always safe; make a new `OrderID` only when `e.OrderMayExist()` is false** (a clear 4xx refusal or a local refusal). On a timeout, `ctx` cancel (`CodeCancelled`, Action `CHECK_ORDER`) or any doubt, call `Buy` again with the **same** `OrderID`: it can never charge twice and returns the existing order (`AlreadyExisted == true`). A refusal such as `PRICE_INCREASED` that comes after a lost answer inside one `Buy` is returned with `OrderMayExist()` true (the SDK first reads the order and returns it if it exists): keep the same id. **`OrderMayExist()` speaks only for the call that returned it.** After a crash or a restart, resume with the saved id: read it first (`c.Orders.Get(ctx, savedID)`). Found: that is your order. `ORDER_NOT_FOUND`: call `Buy` again with the same saved id. Never switch to a new id for that purchase just because a resumed call was refused (`PRICE_INCREASED`, `OUT_OF_STOCK`...): such a refusal does not prove the earlier attempt made no order.
4. **`ExpectedPrice` comes from `c.Catalog.Price(ctx, packID)` `.Price` only — never from `pack.Price` (the list price), never typed in, never computed.** Take it when you show the pack to the buyer, keep that exact string with the cart line, send it unchanged. `pack.Price` from `Catalog.Packs` is a list guide only. Never fetch a fresh price just before `Buy` to fill it (that defeats the guard). `PRICE_INCREASED` means: show `e.CurrentPrice()` and ask the buyer again.
5. **Build forms from `c.Catalog.Fields(ctx, categoryID)`.** Never hard-code `player_id`/`zone_id` per game. Send `Fields` keyed by `field.Name`; for select types offer only `field.Options`. Gift-card categories return an empty slice (no form): pass no `Fields`.
6. **Top-ups: show the player name before payment** (`c.Players.Check(...)` → `PlayerName`) when `Needed` is true. **Gift-card packs (`pack.Type == shop2topup.PackTypeVoucher`) skip `Players.Check`.** `Needed == false` is a pass, not an error. `PLAYER_CHECK_UNAVAILABLE` does NOT mean the id is wrong.
7. **Never poll faster than the SDK does.** Waiting pattern: `Orders.Wait` with a **120 s** timeout right after `Buy` (first check after 2 s, then every 20 s; gift cards and most top-ups finish in that time); on `WAIT_TIMEOUT` keep the order `processing` and let the **webhook** plus a **scheduled `Orders.GetMany`** (every few minutes, 50 ids per call) over your orders still pending finish it (a failed top-up is refunded automatically, from under an hour to several hours later). The API allows 3 reads per minute per order and 2 batch or list calls per minute; past 100 ids `GetMany` waits for that limit between its own calls (about a minute per extra 100). Do not wrap SDK calls in your own retry loop: the SDK already retries what is safe.
8. **Webhooks.** (a) **Setup check:** when the URL is saved in the panel we first send an unsigned check: header `X-Shop2Topup-Event: webhook.test`, body `{"event":"webhook.test","timestamp":"…"}`, no signature header. Answer it 2xx within 10 s and do nothing else, or the panel refuses the URL; the webhook secret is created only after it passes, and every save makes a new secret. (b) **Verify everything else on the raw body:** `raw, _ := io.ReadAll(r.Body)` then `shop2topup.VerifyWebhook(raw, r.Header.Get(shop2topup.SignatureHeader), ...)`; never `json.NewDecoder(r.Body)` before verifying. (c) **Save before 2xx:** save the new status first (one quick write, idempotent on `order.ID` + `Status`), then answer 2xx within 10 s, then slow work (emails, delivery). A 2xx ends the tries; an error answer makes us try again. (d) **Retries:** a delivery without a 2xx within 10 s is sent again 30 s later and then 1 min after that (3 tries; each with the current status, a fresh timestamp and a new signature); a message still waiting 1 h after it was queued is dropped. So the same message can arrive more than once, and a long outage loses it: keep the scheduled `Orders.GetMany`. (e) **Events:** top-ups send one message per unit delivered (`order.completed`) or refunded (`order.refunded`); gift-card orders send one message when the order settles (`order.completed` when every code is delivered, `order.refunded` when refunded or partly delivered, status `partial`, the delivered codes in `event.Order.Codes`). Update from `event.Order.Status` (the whole order), forward only. To replay a recorded message in a test: `Tolerance: shop2topup.NoTimestampCheck` (zero = the 5-minute default) or `Now:` the message's time; never in production.
9. **Branch on `e.Action` (or `e.Code`), never on `e.Message`.** Use `errors.As(err, &e)` with `var e *shop2topup.Error`. Unknown codes still carry a valid `Action`.
10. **A failed top-up stays `pending` until it is refunded automatically** (from under an hour to several hours). There is no "failed" status: money is either delivered or back in your wallet. `pending` is not failure. `WAIT_TIMEOUT` is not failure either: the order still exists; check it later.
11. Durations are `time.Duration` (`WithTimeout`, `WaitOptions.Timeout`, `e.RetryAfter`). Zero values in option structs mean "default".
12. One `*shop2topup.Client` per process, shared by goroutines. Pass a real `ctx` (with a deadline from your request or job).

## Methods

```go
import shop2topup "github.com/shop2topup/sdk-go"

func New(apiKey string, opts ...Option) *Client            // "" → env SHOP2TOPUP_API_KEY; errors in c.Err()
func NewOrderID() string                                   // UUID v4 from crypto/rand
func VerifyWebhook(rawBody []byte, signatureHeader string, opts *VerifyOptions) (*WebhookEvent, error)

// Options
WithBaseURL(string) WithTimeout(time.Duration) WithMaxRetries(int) WithMaxRetryWait(time.Duration) WithCatalogCache(time.Duration)
WithWebhookSecret(string) WithUserAgent(string) WithHTTPClient(*http.Client)
WithClock(func() time.Time) WithSleep(func(context.Context, time.Duration) error)

(c *Client) Err() error
(c *Client) KeyID() string
(c *Client) BaseURL() string

c.Account.Get(ctx) (*Account, error)                                   // Email, Balance Money

c.Catalog.Games(ctx, *CatalogOptions) ([]Game, error)                  // nil = all; {Locale, WithImages}
c.Catalog.Categories(ctx, *CategoriesParams) ([]Category, error)       // {GameID, WithImages}; .RegionNote = who can order (match the player before picking); Locale has no effect here
c.Catalog.Packs(ctx, *PacksParams) ([]Pack, error)                     // {CategoryID}; Locale and WithImages have no effect on packs
c.Catalog.Price(ctx, packID int64) (*PackPrice, error)                 // .Price is the exact Money to show + send
c.Catalog.Fields(ctx, categoryID int64) ([]Field, error)              // gift-card category → empty slice
c.Catalog.Find(ctx, text string, *FindOptions) ([]Pack, error)         // {Type: PackTypeTopup | PackTypeVoucher}
// Games, Categories, Packs, Find: lists kept 5 min (WithCatalogCache), so call them freely with ONE client per process; Price is always live

c.Players.Check(ctx, CheckParams{PackID, PlayerID, Fields}) (*PlayerCheck, error)

c.Orders.Buy(ctx, BuyParams{OrderID, PackID, Quantity, ExpectedPrice, Fields}) (*Order, error)
c.Orders.Get(ctx, orderID string) (*Order, error)
c.Orders.GetMany(ctx, orderIDs []string) (*GetManyResult, error)       // {Orders, NotFound}; 50 per call, waits between calls past 100 ids
c.Orders.List(ctx, *ListParams) (*OrderPage, error)                    // {Status, From, To, Page, Limit}; rows without an order id left out
c.Orders.ListAll(ctx, *ListParams) *OrderIterator                      // for it.Next() { it.Order() }; it.Err()
c.Orders.All(ctx, *ListParams) iter.Seq2[*Order, error]                // Go 1.23+: for o, err := range ...
c.Orders.Wait(ctx, orderID string, *WaitOptions) (*Order, error)       // WAIT_TIMEOUT → e.Order (may end one read after Timeout)
c.Orders.WaitMany(ctx, orderIDs []string, *WaitOptions) (*WaitManyResult, error) // {Finished, Pending, NotFound, Unchecked}

c.Webhooks.Verify(rawBody []byte, signatureHeader string, *VerifyOptions) (*WebhookEvent, error)
```

`WaitOptions{Timeout (10 min), FirstPollDelay (2 s), PollInterval (20 s / 30 s, ≥ 1 s), OnUpdate func(*Order)}`. `VerifyOptions{Secret, Tolerance (5 min; NoTimestampCheck = off), Now}`.

Models (every one also has `Raw json.RawMessage`, the server object):

- `Pack{ID int64, Name, Description, ImageURL, CategoryID, CategoryName, Type ("topup"|"voucher"), InStock bool, Price Money ("" when locked), PricesLocked bool}`
- `PackPrice{PackID, PackName, Price, ListPrice, Discount Money, InStock, At *time.Time}`
- `Field{Name, Type ("text"|"number"|"single_select"|"multi_select"), Placeholder, Options []string}`
- `PlayerCheck{Needed, PlayerID, PlayerName, Region, ZoneID}`
- `Order{ID, Status OrderStatus, IsFinished, PlayerID, PlayerName, PackName, Quantity, Charged Money, Currency, CreatedAt time.Time, FinishedAt *time.Time, Codes []Code, Units []Unit, Summary *OrderSummary, AlreadyExisted}`
- `Code{Code, Serial, ExpiresAt *time.Time}` — gift-card codes are cash: store encrypted, show only to the buyer. When an order is `completed`, all its codes are in `order.Codes`. On `partial`, gift cards from stock have their delivered codes in `order.Codes`; packs delivered per unit (top-ups, and some gift-card packs) have them in each unit's `Codes`. Collect from both; do not decide from the pack type.
- `Unit{N, Status, PlayerID, PlayerName, Amount Money, CreatedAt, FinishedAt, Codes}`
- `WebhookEvent{Type, SentAt time.Time, Order *Order, Message}`
- Statuses: `StatusPending`, `StatusCompleted`, `StatusRefunded`, `StatusPartial`. Events: `EventOrderCompleted`, `EventOrderRefunded`, `EventWebhookTest`.

Errors: `*shop2topup.Error{Code, Message, Action, Retryable, RetryAfter *time.Duration, Status, Details map[string]any, OrderID, Order *Order, Raw}` with `OrderMayExist()` (true after transport errors, TIMEOUT, UNEXPECTED_RESPONSE, any 5xx, DUPLICATE_ORDER, CANCELLED, CHECK_ORDER, and for a `Buy` refusal after a lost answer; it speaks only for the call that returned it), `HasCode(code)`, `IsInsufficientBalance()`, `IsPlayerNotFound()`, `IsOutOfStock()`, `IsPriceIncreased()`, `CurrentPrice() (Money, bool)`, `ExpectedPrice() (Money, bool)`, `IsRateLimited()`, `AvailableQuantity() (int, bool)`. Actions: `ActionFixInput`, `ActionRetrySoon`, `ActionRetryLater`, `ActionTopUp`, `ActionChooseOther`, `ActionContactSupport`, `ActionCheckOrder`, `ActionSignIn` (not sent by the reseller API: a wrong, missing or replaced key is `CodeInvalidAPIKey` / `CodeMissingAPIKey`, HTTP 401, `FIX_INPUT`), `ActionNone`; the server's value is kept unchanged, so treat an unknown action like `ActionContactSupport`. When `ctx` ends, `Buy` returns `*Error` `CodeCancelled` (`CHECK_ORDER`, `OrderMayExist()` true, `OrderID` set; `errors.Is(err, context.Canceled)` still true); other calls return `ctx.Err()` (not a `*Error`).

Common codes: `CodeInsufficientBalance` (TOP_UP) · `CodePriceIncreased` (FIX_INPUT; `CurrentPrice()` is empty while your prices are hidden) · `CodeOutOfStock` (not enough stock for this quantity right now; there may be fewer) / `CodeInsufficientStock` (some packs only: fewer left than asked, `AvailableQuantity()`) · `CodeInvalidAPIKey` (FIX_INPUT: check the key) · `CodePlayerNotFound` · `CodeRegionMismatch` (CHOOSE_OTHER, `Details["player_region"]`) · `CodeMissingRequiredField` (`Details["field"]`) · `CodeReloadRequired` (TOP_UP, prices locked) · `CodePlayerCheckUnavailable` (retry later; the id was not rejected) · `CodeRateLimitExceeded` (per-minute buckets; on `Players.Check` the daily quota per account and pack) · `CodeWaitTimeout` (CHECK_ORDER) · SDK-made: `CodeConnectionError`, `CodeTimeout`, `CodeUnexpectedResponse`, `CodeMissingExpectedPrice`, `CodeInvalidUUIDFormat`, `CodeInvalidQuantity`, `CodeInvalidAPIKeyFormat`, `CodeWebhook*`.

## Recipes

### net/http webhook receiver

```go
func shop2topupWebhook(w http.ResponseWriter, r *http.Request) {
	// The unsigned setup check sent when the URL is saved in the panel: answer 2xx, do nothing else.
	if r.Header.Get("X-Shop2Topup-Event") == shop2topup.EventWebhookTest && r.Header.Get(shop2topup.SignatureHeader) == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	event, err := shop2topup.VerifyWebhook(raw, r.Header.Get(shop2topup.SignatureHeader),
		&shop2topup.VerifyOptions{Secret: os.Getenv("SHOP2TOPUP_WEBHOOK_SECRET")})
	var e *shop2topup.Error
	if errors.As(err, &e) {
		http.Error(w, e.Code, http.StatusBadRequest)
		return
	}
	if event.Order != nil {
		// 1. Save first (quick, idempotent: the same message can arrive more than once). Never answer
		//    2xx before this: a 2xx ends our tries, an error answer makes us try again.
		if err := db.UpdateStatusOnce(r.Context(), event.Order.ID, string(event.Order.Status)); err != nil {
			http.Error(w, "try again", http.StatusInternalServerError)
			return
		}
	}
	w.WriteHeader(http.StatusOK) // 2. then answer
	if event.Order != nil {
		go notifyBuyer(event.Order.ID) // 3. slow work (emails, delivery) only after answering
	}
}
```

### Gin webhook receiver

```go
r.POST("/webhooks/shop2topup", func(g *gin.Context) {
	// The unsigned setup check sent when the URL is saved in the panel: answer 2xx, do nothing else.
	if g.GetHeader("X-Shop2Topup-Event") == shop2topup.EventWebhookTest && g.GetHeader(shop2topup.SignatureHeader) == "" {
		g.Status(http.StatusOK)
		return
	}
	raw, err := g.GetRawData() // raw bytes; never g.ShouldBindJSON before verifying
	if err != nil {
		g.String(http.StatusBadRequest, "read error")
		return
	}
	event, err := shop2topup.VerifyWebhook(raw, g.GetHeader(shop2topup.SignatureHeader),
		&shop2topup.VerifyOptions{Secret: os.Getenv("SHOP2TOPUP_WEBHOOK_SECRET")})
	if err != nil {
		g.String(http.StatusBadRequest, "bad signature")
		return
	}
	if event.Order != nil {
		// Save first (quick, idempotent), then answer 2xx, then slow work. An error answer is retried.
		if err := db.UpdateStatusOnce(g.Request.Context(), event.Order.ID, string(event.Order.Status)); err != nil {
			g.String(http.StatusInternalServerError, "try again")
			return
		}
	}
	g.Status(http.StatusOK)
	if event.Order != nil {
		go notifyBuyer(event.Order.ID)
	}
})
```

### Worker: buy and wait

```go
var s2t = shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))

// The buyer paid: you stored PackID, the price you showed (string) and the fields.
func fulfil(ctx context.Context, o *ShopOrder) error {
	var order *shop2topup.Order
	var err error
	resumed := o.S2TOrderID != "" // an earlier run (before a crash or restart) may have sent this id
	if !resumed {
		o.S2TOrderID = shop2topup.NewOrderID()
		if err := db.Save(ctx, o); err != nil { // persist BEFORE buying
			return err
		}
	} else {
		// Resume: read the saved id first. Found: that is your order (charged once).
		order, err = s2t.Orders.Get(ctx, o.S2TOrderID)
		if err != nil && !errors.Is(err, &shop2topup.Error{Code: shop2topup.CodeOrderNotFound}) {
			return err // could not read it: try again later with the SAME id
		}
	}
	if order == nil { // new purchase, or ORDER_NOT_FOUND: Buy with the SAME saved id
		order, err = s2t.Orders.Buy(ctx, shop2topup.BuyParams{
			OrderID:       o.S2TOrderID,                  // same id on every run of this job
			PackID:        o.PackID,
			Quantity:      o.Quantity,
			ExpectedPrice: shop2topup.Money(o.ShownPrice), // "0.950000", exactly what the buyer saw
			Fields:        o.Fields,                      // map[string]string{"player_id": "123456789"}
		})
	}
	if err == nil && !order.IsFinished {
		order, err = s2t.Orders.Wait(ctx, order.ID, &shop2topup.WaitOptions{Timeout: 120 * time.Second})
	}
	var e *shop2topup.Error
	switch {
	case err == nil:
		return db.SetStatus(ctx, o.ID, mapStatus(order.Status), allCodes(order))
	case errors.As(err, &e) && e.Code == shop2topup.CodeWaitTimeout:
		return db.SetStatus(ctx, o.ID, "processing", nil) // webhook or the GetMany job below finishes it; not a failure
	case errors.As(err, &e) && !e.OrderMayExist() && !resumed:
		return db.Fail(ctx, o.ID, e.Code) // first run refused, nothing charged: a NEW purchase may use a new id
	case errors.As(err, &e) && !e.OrderMayExist():
		// A resumed Buy was refused (PRICE_INCREASED, OUT_OF_STOCK...): that does not prove the earlier
		// attempt made no order. Keep the SAME id: hold the order and read it again later.
		return db.SetStatus(ctx, o.ID, "on_hold", nil)
	default:
		return err // the order may exist (or ctx ended): let the queue retry with the SAME S2TOrderID
	}
}

// allCodes collects the delivered codes: the order's own codes plus each unit's codes (on
// partial, packs delivered per unit have theirs only in their units), each code once.
func allCodes(o *shop2topup.Order) []shop2topup.Code {
	seen := map[string]bool{}
	var out []shop2topup.Code
	add := func(cs []shop2topup.Code) {
		for _, c := range cs {
			if !seen[c.Code] {
				seen[c.Code] = true
				out = append(out, c)
			}
		}
	}
	add(o.Codes)
	for _, u := range o.Units {
		add(u.Codes)
	}
	return out
}
```

### Scheduled back-up for orders still pending (every few minutes)

```go
func recheckPending(ctx context.Context) error {
	ids, err := db.PendingS2TOrderIDs(ctx) // your orders still "processing"
	if err != nil || len(ids) == 0 {
		return err
	}
	res, err := s2t.Orders.GetMany(ctx, ids) // 50 per call; past 100 ids it waits for the 2-a-minute limit
	if err != nil {
		return err // 429/5xx: try at the next tick
	}
	for _, o := range res.Orders {
		if o.IsFinished {
			if err := db.SetStatus(ctx, o.ID, mapStatus(o.Status), allCodes(&o)); err != nil {
				return err
			}
		}
	}
	return nil // res.NotFound: ids the API never saw (Buy refused before creating): Buy again with the SAME id
}
```

### Map order statuses to your shop

```go
func mapStatus(s shop2topup.OrderStatus) string {
	switch s {
	case shop2topup.StatusCompleted:
		return "delivered" // everything delivered; gift cards: hand allCodes(order) to the buyer
	case shop2topup.StatusPartial:
		// Part refunded to your wallet: deliver allCodes(order), refund the buyer the rest (with units:
		// the Amount of the refunded units; gift cards without units: the codes not delivered).
		return "partially_delivered"
	case shop2topup.StatusRefunded:
		return "refunded" // nothing delivered, your wallet was refunded: refund the buyer
	default:
		return "processing" // pending (a failed top-up stays pending until its automatic refund) or a newer status
	}
}
```

### Show a pack with its live price and form

```go
price, err := s2t.Catalog.Price(ctx, pack.ID)          // keep price.Price (string) with the cart line: it is ExpectedPrice
fields, err := s2t.Catalog.Fields(ctx, pack.CategoryID) // one input per field; select → field.Options; gift cards: none
if pack.Type == shop2topup.PackTypeTopup {
	player, err := s2t.Players.Check(ctx, shop2topup.CheckParams{PackID: pack.ID, PlayerID: input["player_id"]})
	// player.Needed → show player.PlayerName; gift cards skip this call
}
```

More: [README.md](README.md), the guide [GUIDE.md](GUIDE.md), [FAQ.md](FAQ.md), [llms.txt](llms.txt).
