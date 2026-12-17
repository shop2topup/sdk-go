# Shop2Topup Go SDK

[![Go Reference](https://pkg.go.dev/badge/github.com/shop2topup/sdk-go.svg)](https://pkg.go.dev/github.com/shop2topup/sdk-go) [![license: MIT](https://img.shields.io/badge/license-MIT-blue)](https://github.com/shop2topup/sdk-go/blob/main/LICENSE)

**Docs:** [Go SDK page](https://shop2topup.com/en/reseller-api/docs/sdk-go) · [Integration guide](https://shop2topup.com/en/reseller-api/docs/sdk-guide) · [FAQ](https://shop2topup.com/en/reseller-api/docs/sdk-faq) · [Build with AI](https://shop2topup.com/en/reseller-api/docs/build-with-ai) · [API reference](https://shop2topup.com/en/reseller-api/docs)

Sell game top-ups and gift cards from your own shop, app or bot, paid from your Shop2Topup wallet.
Go 1.22+, standard library only, server-side only.

```sh
go get github.com/shop2topup/sdk-go
```

```go
import shop2topup "github.com/shop2topup/sdk-go"
```

The integration guide (flow, statuses, limits, webhooks) is the same for every SDK: [GUIDE.md](https://github.com/shop2topup/sdk-go/blob/main/GUIDE.md), [FAQ.md](https://github.com/shop2topup/sdk-go/blob/main/FAQ.md). AI coding tools: read [AGENTS.md](https://github.com/shop2topup/sdk-go/blob/main/AGENTS.md).

## Quick start

```go
ctx := context.Background()
c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))   // "" also reads SHOP2TOPUP_API_KEY

price, err := c.Catalog.Price(ctx, packID)                // show price.Price to the buyer
player, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: packID, PlayerID: "123456789"})
// top-ups: show player.PlayerName, the buyer confirms (gift cards skip this step)
orderID := shop2topup.NewOrderID()                        // save it in your DB first
order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{
    OrderID: orderID, PackID: packID, Quantity: 1,
    ExpectedPrice: price.Price,                           // the exact price you showed
    Fields: map[string]string{"player_id": "123456789"},
})
done, err := c.Orders.Wait(ctx, order.ID, nil)            // completed | refunded | partial
```

(Check each `err`; they are left out here to match the guide.)

`New` never panics and returns only the client: a bad key or option is kept in `c.Err()` and returned by every call, and no request is ever sent. Check it once at start-up:

```go
if err := c.Err(); err != nil {
    log.Fatal(err) // INVALID_API_KEY_FORMAT, or a bad option
}
```

Catalogue: `c.Catalog.Games(ctx, nil)` → `c.Catalog.Categories(ctx, &shop2topup.CategoriesParams{GameID: id})` → `c.Catalog.Packs(ctx, &shop2topup.PacksParams{CategoryID: id})`, `c.Catalog.Fields(ctx, categoryID)` (build your form from it), `c.Catalog.Find(ctx, "free fire", nil)`. The lists are loaded once and kept 5 minutes, so searches and category pages cost no API call: make one client and reuse it.

## Money

Every amount is `shop2topup.Money`, a six-decimal string (`"0.950000"`). Never convert it to `float64`. Keep it as text (or `NUMERIC(18,6)`), compute with integer micro-units or a decimal library.

- `pack.Price` (lists) is a guide formatted from the list number; `Catalog.Price(...).Price` is the exact price you will pay now. Use that one as `ExpectedPrice`.
- `pack.Price` is `""` and `pack.PricesLocked` true when your account's prices are hidden: reload your wallet once.
- **Price guard**: `ExpectedPrice` is required. Pass the exact price you showed your buyer. If our price went up, `Buy` fails with `PRICE_INCREASED`, nothing is charged, and `err.CurrentPrice()` gives the new price. The SDK never fills it in for you.

## Never pay twice

1. Make the id with `shop2topup.NewOrderID()` and save it with your own order **before** `Buy`.
2. Call `Buy` with it. Network errors and 5xx are retried by the SDK with the same id and the same body bytes.
3. After a crash or a restart, resume with the saved id: **read it first** (`c.Orders.Get(ctx, savedID)`). Found: that is your order (charged once). `ORDER_NOT_FOUND`: call `Buy` again with the **same** saved id. (Calling `Buy` again with the same id is also safe: if the first call went through you get that order back with `order.AlreadyExisted == true` and nothing is charged again. But the server checks price and stock before it checks the id, so a resumed `Buy` can be refused, for example with `PRICE_INCREASED`, even though the first order exists. Hence: read first.)

Inside one `Buy` call, when an attempt's answer was lost (timeout, transport error, 5xx) and the retry is then refused (for example `PRICE_INCREASED` or `OUT_OF_STOCK`: the server checks price and stock before it checks the id), the first attempt may have made the order. `Buy` then reads it: found → you get it with `AlreadyExisted == true`; not found → you get the refusal with `OrderMayExist()` true.

**Retrying with the same `OrderID` is always safe; make a new `OrderID` only when `e.OrderMayExist()` is false** (a clear 4xx refusal such as `INSUFFICIENT_BALANCE`, or a local refusal made before sending). `OrderMayExist()` speaks only for **the call that returned it**. Never switch to a new id for a purchase just because a resumed call was refused (`PRICE_INCREASED`, `OUT_OF_STOCK`...): such a refusal does not prove the earlier attempt made no order; `Orders.Get` decides. `OrderMayExist()` is true after transport errors, `TIMEOUT`, `UNEXPECTED_RESPONSE`, any 5xx, `DUPLICATE_ORDER`, `CANCELLED` and every `CHECK_ORDER` action, for any error `Buy` returns when the server said `DUPLICATE_ORDER` but reading that order then failed, and for a refusal that came after a lost answer (above). Every error from `Buy` carries `e.OrderID`.

If your `ctx` ends while `Buy` runs, `Buy` returns a `*shop2topup.Error` with `Code == shop2topup.CodeCancelled` (`"CANCELLED"`, Go only), `Action == ActionCheckOrder`, `OrderMayExist() == true` and `OrderID` set; `errors.Is(err, context.Canceled)` (or `context.DeadlineExceeded`) still matches. Call `Buy` again with the same id.

Never make a new id to "retry" a purchase: that is a new purchase.

## Errors

Every API or local refusal is a `*shop2topup.Error`. Use `errors.As` and branch on `Action` (or `Code`), never on `Message`:

```go
order, err := c.Orders.Buy(ctx, params)
var e *shop2topup.Error
if errors.As(err, &e) {
    switch e.Action {
    case shop2topup.ActionFixInput:      // bad field, quantity, player id; PRICE_INCREASED; INVALID_API_KEY (check your key)
        if e.IsPriceIncreased() {
            newPrice, _ := e.CurrentPrice()
            _ = newPrice                 // show it, ask the buyer again
        }
    case shop2topup.ActionTopUp:         // INSUFFICIENT_BALANCE, RELOAD_REQUIRED: reload the wallet
    case shop2topup.ActionChooseOther:   // REGION_MISMATCH: e.Details["player_region"]
    case shop2topup.ActionRetrySoon, shop2topup.ActionRetryLater:
        // the SDK already retried what is safe; try later (e.RetryAfter may say when)
    case shop2topup.ActionCheckOrder:    // the order may exist: c.Orders.Get(ctx, e.OrderID)
    default:                             // CONTACT_SUPPORT, or a newer action
    }
}
```

Fields: `Code`, `Message`, `Action`, `Retryable`, `RetryAfter` (`*time.Duration`), `Status` (HTTP, 0 for transport/local), `Details` (`map[string]any`, numbers as `json.Number`), `OrderID`, `Order` (on `WAIT_TIMEOUT`), `Raw`. Helpers: `OrderMayExist`, `HasCode`, `IsInsufficientBalance`, `IsPlayerNotFound`, `IsOutOfStock`, `IsPriceIncreased`, `IsRateLimited`, `CurrentPrice`, `ExpectedPrice`, `AvailableQuantity`. `errors.Is(err, &shop2topup.Error{Code: shop2topup.CodeOutOfStock})` matches on the code. Every code is a constant (`shop2topup.CodeInsufficientBalance`, ...) generated from the error catalogue [`spec/error-catalog.json`](https://github.com/shop2topup/sdk-go/blob/main/spec/error-catalog.json); `shop2topup.ErrorCatalog()` lists them with their action.

When your `ctx` ends, calls return `ctx.Err()` unchanged (`errors.Is(err, context.Canceled)`), except `Buy`, which returns `CodeCancelled` with the order id (above). `Unwrap` on a transport error gives a copy whose text has the key and the webhook secret masked; `errors.Is` and a `net.Error` `Timeout()` check still work on it. A redirect (any 3xx) is `UNEXPECTED_RESPONSE`, never retried, whatever its body.

## Waiting for orders

- `c.Orders.Wait(ctx, id, nil)` checks first after 2 s (most gift cards are done by then), then every 20 s (the API allows 3 reads a minute per order), until `completed`, `refunded` or `partial`. After 10 minutes it returns `WAIT_TIMEOUT` with the last order in `e.Order`: the order is not lost, check it later. The last check can end a little after the timeout (one read).
- `c.Orders.WaitMany(ctx, ids, nil)` checks up to 50 orders per call (first after 2 s, then every 30 s) and never fails on timeout: `Finished`, `Pending`, `NotFound`, `Unchecked`.
- `c.Orders.GetMany(ctx, ids)` takes any number of ids, 50 per call; past 100 ids it waits for the API's limit (2 calls a minute) between its own calls, so 300 ids take about 2 minutes (cancel `ctx` to stop).
- `c.Orders.List` / `ListAll` leave out rows without an order id (prepaid-code purchases, not orders); `Total` and the page numbers are the server's and still count them.
- A 429 never ends a wait: the SDK sleeps what the server asks and goes on, unless that wait reaches past your `Timeout`: then `Wait` returns `WAIT_TIMEOUT` (and `WaitMany` its result) at once, with no extra read.
- A top-up that fails at the supplier stays `pending` until it is refunded automatically; this can take from under an hour to several hours. There is no "failed" status: money is either delivered or back in your wallet. Webhooks tell you as soon as it happens.
- Options: `&shop2topup.WaitOptions{Timeout: 15 * time.Minute, FirstPollDelay: 2 * time.Second, PollInterval: 30 * time.Second, OnUpdate: func(o *shop2topup.Order) {...}}` (zero values = defaults).

## Codes and partial orders

When an order is `completed`, all its codes are in `order.Codes`. On `partial`, gift cards from stock have their delivered codes in `order.Codes`; packs delivered per unit (top-ups, and some gift-card packs) have them in each unit's `Codes` (`order.Units[i].Codes`). Collect from both; do not decide from the pack type.

How much came back on `partial`: for orders with units, the sum of `Amount` over the units with status `refunded`. Gift-card orders without units: the codes not delivered (quantity minus delivered codes) were refunded to your wallet; the order shows no itemised amount.

## Webhooks (net/http)

```go
http.HandleFunc("/shop2topup/webhook", func(w http.ResponseWriter, r *http.Request) {
    // The unsigned setup check sent when you save the URL: answer 2xx, do nothing else.
    if r.Header.Get("X-Shop2Topup-Event") == shop2topup.EventWebhookTest && r.Header.Get(shop2topup.SignatureHeader) == "" {
        w.WriteHeader(http.StatusOK)
        return
    }
    raw, err := io.ReadAll(r.Body)            // the raw bytes: never decode JSON first
    if err != nil {
        http.Error(w, "read error", http.StatusBadRequest)
        return
    }
    event, err := shop2topup.VerifyWebhook(raw, r.Header.Get(shop2topup.SignatureHeader),
        &shop2topup.VerifyOptions{Secret: os.Getenv("SHOP2TOPUP_WEBHOOK_SECRET")})
    if err != nil {
        http.Error(w, "bad signature", http.StatusBadRequest)
        return
    }
    if event.Order != nil {
        // 1. Save the new status first: a quick write, safe to run twice for the same order.
        if err := markOrder(event.Order.ID, event.Order.Status); err != nil {
            http.Error(w, "try again", http.StatusInternalServerError)
            return
        }
    }
    w.WriteHeader(http.StatusOK)              // 2. then answer
    if event.Order != nil {
        go notifyBuyer(event.Order.ID)        // 3. slow work (emails, delivery) only after answering
    }
})
```

**Setup check.** When you save the webhook URL in your panel, we first send an unsigned check: a POST with the header `X-Shop2Topup-Event: webhook.test`, the body `{"event":"webhook.test","timestamp":"…"}` and no signature header. Answer it with any 2xx within 10 seconds and do nothing else, or the panel refuses the URL. The webhook secret is created only after this check passes, and every new save makes a new secret. Every other message is signed (the panel's *Test* button sends a signed `webhook.test`): verify it.

**Events.** Top-up orders: one message per unit delivered (`order.completed`) or refunded (`order.refunded`). Gift-card orders: one message when the order settles: `order.completed` when every code is delivered, `order.refunded` when it is refunded or partly delivered (status `partial`, the delivered codes in `event.Order.Codes`). Always update your order from `event.Order.Status` (the whole order's status), forward only.

**Save before 2xx.** Save the new status first (one quick write, safe to run twice), then answer 2xx within 10 seconds, then do slow work (emails, delivery to your buyer). A 2xx ends the tries; an error answer makes us try again.

**Retries.** A delivery that does not get a 2xx within 10 seconds (network error, timeout, any other status, a redirect) is sent again 30 seconds later and then 1 minute after that: 3 tries in all. Each try carries the order's current status, a fresh timestamp and a new signature. A message still waiting 1 hour after it was queued is dropped. So the same message can arrive more than once (keep your handler safe to run twice), and when your server is down for more than a few minutes the message is lost: keep the scheduled `Orders.GetMany` for orders still pending ([AGENTS.md](https://github.com/shop2topup/sdk-go/blob/main/AGENTS.md)).

`VerifyWebhook` checks the HMAC-SHA256 signature in constant time and refuses messages more than 5 minutes away from now, in either direction (`VerifyOptions.Tolerance`). `c.Webhooks.Verify` does the same with the client's `WithWebhookSecret`.

To replay an old recorded message in a test, pass `Tolerance: shop2topup.NoTimestampCheck` (turns the age check off; a zero `Tolerance` means the 5-minute default) or `Now:` the message's own time. Never in production.

## Options

| Option | Default |
|---|---|
| `WithBaseURL(url)` | env `SHOP2TOPUP_BASE_URL`, else `https://shop2topup.com/api/endpoints/v1` |
| `WithTimeout(d)` | 30 s per HTTP attempt |
| `WithMaxRetries(n)` | 2 (3 attempts at most) |
| `WithMaxRetryWait(d)` | 30 s: a longer server `retry_after` is returned at once |
| `WithCatalogCache(d)` | 5 min: how long `Games`, `Categories`, `Packs` and `Find` reuse a loaded list; 0 = always ask the API |
| `WithWebhookSecret(s)` | none |
| `WithUserAgent(s)` | appended to `shop2topup-go/1.1.0 (go/<version>)` |
| `WithHTTPClient(hc)` | a new `*http.Client`; redirects are always refused |
| `WithClock(f)`, `WithSleep(f)` | real time (for tests) |

The client is safe for concurrent use; make one and share it. Its `String`/`%v`/`%+v`/`%#v` show only the key id.

## Testing your code

Inject an `*http.Client` whose `Transport` returns canned responses (`WithHTTPClient`), and `WithClock`/`WithSleep` so waits take no time. See the SDK's own tests (`*_test.go`).

## Examples

- [`examples/quickstart`](https://github.com/shop2topup/sdk-go/blob/main/examples/quickstart/main.go): find, price, check, buy, wait.
- [`examples/webhook-server`](https://github.com/shop2topup/sdk-go/blob/main/examples/webhook-server/main.go): a net/http receiver.
- `example_test.go`: `ExampleOrdersService_Buy`, `ExampleOrdersService_Wait`, `ExampleVerifyWebhook`, `ExampleError`, ...

## Development

```sh
go test -race ./...                       # unit tests, no network
go vet ./...
go generate ./...                         # error_codes.go from spec/error-catalog.json
```

License: MIT ([LICENSE](https://github.com/shop2topup/sdk-go/blob/main/LICENSE)). The Shop2Topup API itself is governed by the Shop2Topup Terms of Service.
