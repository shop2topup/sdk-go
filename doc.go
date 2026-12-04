// Package shop2topup is the Go SDK for the Shop2Topup Reseller API: sell game top-ups and
// gift cards from your own shop, app or bot, paid from your Shop2Topup wallet.
//
// Server-side only: the API key spends your money. Standard library only, Go 1.22+.
//
//	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
//
//	price, err := c.Catalog.Price(ctx, packID)            // show price.Price to the buyer
//	orderID := shop2topup.NewOrderID()                     // save it in your DB first
//	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{
//		OrderID: orderID, PackID: packID, Quantity: 1,
//		ExpectedPrice: price.Price,                        // the exact price you showed
//		Fields: map[string]string{"player_id": "123456789"},
//	})
//	done, err := c.Orders.Wait(ctx, order.ID, nil)         // completed | refunded | partial
//
// Rules that prevent real losses:
//   - Money is a six-decimal string (type Money), never a float64.
//   - Store the OrderID before Buy and reuse it on any retry: one OrderID can make one order, ever.
//     After a crash or restart, read the saved id first (Orders.Get): found = your order,
//     ORDER_NOT_FOUND = Buy again with the same id. Error.OrderMayExist speaks only for the call
//     that returned it: never switch to a new id because a resumed call was refused.
//   - Pass the price you showed as ExpectedPrice; the SDK never fetches one for you.
//   - Webhooks: answer the unsigned setup check (header X-Shop2Topup-Event: webhook.test and no
//     signature header) with 2xx and nothing else; verify every other delivery on the raw body
//     bytes (io.ReadAll(r.Body)); save the new status before answering 2xx, slow work after. A
//     delivery without a 2xx is tried again (3 tries in all), so keep the handler safe to run twice.
//
// Every error the SDK returns for an API or local refusal is a *Error; use errors.As and
// branch on Error.Action (or Error.Code), never on the message. When ctx ends, Orders.Buy
// returns a *Error with Code CodeCancelled (OrderMayExist true, OrderID set; errors.Is still
// matches the ctx error); other calls return ctx.Err() unchanged.
package shop2topup

//go:generate go run ./internal/gen -out error_codes.go
