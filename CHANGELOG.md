# Changelog

## 1.1.0 — 2026-12-17

- `Catalog.Games`, `Categories`, `Packs` and `Find` load each whole list once, keep it 5 minutes (new option `WithCatalogCache`; 0 = off) and filter it on your side, because the API now allows 2 calls a minute per list. Goroutines that start together share one load; when a reload fails the old list is used for up to one hour. `Pack.Price` and `Pack.InStock` in a list can be up to 5 minutes old; `Catalog.Price`, `Catalog.Fields`, `Players` and `Orders` are unchanged and always live. `Raw` of a category or game may carry `image_url` without `WithImages`.
- `Category.RegionNote`: who can order from the category (countries, account or game edition, sign-in needs), in plain English, from the API's new `region_note`; `""` when none is written. Match your buyer to it before picking one of a game's categories.

## 1.0.0 — 2026-12-02

First release of the Go SDK for the Shop2Topup Reseller API (contract v1, `spec/SDK_CONTRACT.md`).

- `shop2topup.New(apiKey, opts...)`, services `Account`, `Catalog`, `Players`, `Orders`, `Webhooks`; `ctx` first on every call.
- `Orders.Buy` with a required `ExpectedPrice` price guard, one `OrderID` per purchase made once before the first attempt, identical body bytes on every retry, `DUPLICATE_ORDER` turned into the existing order (`AlreadyExisted`).
- `Error.OrderMayExist()`: retrying with the same `OrderID` is always safe; make a new one only when it is false. Always true for the error `Buy` returns when the server said `DUPLICATE_ORDER` and the follow-up read failed.
- Uncertainty is sticky inside one `Buy` (contract §10.17): after an attempt whose answer was lost (transport error, `TIMEOUT`, `UNEXPECTED_RESPONSE`, 5xx), a later refusal (`PRICE_INCREASED`, `OUT_OF_STOCK`, a player error, a 429 not waited for) makes `Buy` read the order: found → returned with `AlreadyExisted`; not found or the read fails → the refusal with `OrderMayExist()` true. Every `Buy` error carries `OrderID`.
- A `ctx` cancelled or expired during `Buy` returns `*Error` `CodeCancelled` (`"CANCELLED"`, Go only; `CHECK_ORDER`, `OrderMayExist()` true, `OrderID` set; `errors.Is` still matches `context.Canceled` / `DeadlineExceeded`), also when the cancel comes during the order read that follows a refusal after a lost answer. Other calls still return `ctx.Err()`.
- `Catalog.Fields` returns an empty slice for a category that needs no input (server `NO_REQUIREMENTS_FOUND`, action `NONE`); server actions, `NONE` included, pass through unchanged.
- `Orders.Wait` / `WaitMany` (first check after `FirstPollDelay`, 2 s, then every `PollInterval`; 429 never ends a wait, except that a `Retry-After` reaching past the timeout ends it at once with no extra read), `GetMany` (batches of 50), `List`, `ListAll` iterator (plus `Orders.All` range-over-func on Go 1.23+).
- Retries per contract §5 and §10: back-off on transport errors and 5xx, server `retry_after` up to `WithMaxRetryWait`, never on other 4xx. Redirects refused: any 3xx is `UNEXPECTED_RESPONSE` whatever its body, decided from the status before the body is read (a failed read of a 3xx body is not a retried transport error), never retried. `UNEXPECTED_RESPONSE` below 500 is never retried, except a 429 with a `Retry-After` within `WithMaxRetryWait`.
- `Account.Get` returns `UNEXPECTED_RESPONSE` when the answer has no wallet value (never a made-up zero balance).
- `Money` as six-decimal text (list prices formatted from the exact JSON number text), times as `time.Time`.
- `VerifyWebhook` (HMAC-SHA256 on the raw bytes, constant-time compare, 5-minute tolerance in either direction, compared as instants so a far-future timestamp is refused), passes every shared vector.
- `*shop2topup.Error` with `Action`, `Retryable`, `RetryAfter`, merged `Details` and helpers; error code constants generated from `spec/error-catalog.json`.
- The API key and the configured webhook secret are never printed by the client or its errors (redacted only in what goes into an error: a successful answer is parsed from the exact bytes, so an order id that happens to contain the secret comes back unchanged); `Error.Unwrap` gives a redacted copy of a transport error (`errors.Is` and `net.Error` `Timeout()` still work), never the original.
- Docs: `ExpectedPrice` comes from `Catalog.Price` only; webhook recipes save the status before answering 200; replaying a recorded webhook in tests (`NoTimestampCheck` or `Now`).
- Full review (contract §10.20): `Orders.GetMany` past 100 ids no longer fails on the API's 2-calls-a-minute limit: after the first call, a 429 between its own calls sleeps `RetryAfter` (any length, `ctx` honoured) and sends the same ids again; the first call keeps the normal retry rules. `Orders.List`, `ListAll` and `All` leave out rows without an order id (prepaid-code purchases); page numbers and `Total` stay the server's.
- Webhook receivers (example, README, AGENTS.md, package doc): the unsigned setup check the panel sends when the URL is saved (`X-Shop2Topup-Event: webhook.test`, no signature header) is answered 2xx with nothing else; everything else is verified as before.
- Docs: webhook retries (3 tries, 1 h drop), gift-card webhooks, refund timing, codes and refunded amount on `partial`, crash recovery (read the saved id first; `OrderMayExist()` speaks only for its own call), `SIGN_IN` not sent, `OUT_OF_STOCK` vs `INSUFFICIENT_STOCK`, `Locale`/`WithImages` with no effect on packs, `Wait` can end one read after its timeout.
