package shop2topup_test

// These examples are compiled by go test (they have no Output line, so they never call the API).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

func ExampleNew() {
	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	if err := c.Err(); err != nil {
		log.Fatal(err) // INVALID_API_KEY_FORMAT: the key is not <keyId>.<secret>
	}
	fmt.Println(c) // shop2topup.Client(keyId=..., apiKey=....****, ...): the key is never printed
}

func ExampleOrdersService_Buy() {
	ctx := context.Background()
	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	var packID int64 = 999

	price, err := c.Catalog.Price(ctx, packID) // show price.Price to your buyer
	if err != nil {
		log.Fatal(err)
	}
	orderID := shop2topup.NewOrderID() // save it in your database first, reuse it on any retry
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{
		OrderID:       orderID,
		PackID:        packID,
		Quantity:      1,
		ExpectedPrice: price.Price, // the exact price you showed
		Fields:        map[string]string{"player_id": "123456789"},
	})
	var e *shop2topup.Error
	switch {
	case errors.As(err, &e) && e.IsPriceIncreased():
		cur, _ := e.CurrentPrice()
		fmt.Println("price went up to", cur, "- ask the buyer again")
	case errors.As(err, &e) && e.Action == shop2topup.ActionTopUp:
		fmt.Println("reload your wallet")
	case errors.As(err, &e) && !e.OrderMayExist():
		fmt.Println("refused, nothing charged:", e.Code) // a new attempt may use a new id
	case err != nil:
		log.Fatal(err) // the order may exist: call Buy again with the SAME orderID
	default:
		fmt.Println(order.ID, order.Status, order.AlreadyExisted)
	}
}

func ExampleOrdersService_Wait() {
	ctx := context.Background()
	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	done, err := c.Orders.Wait(ctx, "0b6f3c2e-6a51-4d7e-9a43-1f2d3c4b5a69", &shop2topup.WaitOptions{Timeout: 15 * time.Minute})
	var e *shop2topup.Error
	if errors.As(err, &e) && e.Code == shop2topup.CodeWaitTimeout {
		fmt.Println("still pending, check later:", e.Order.Status) // not a failure
		return
	}
	if err != nil {
		log.Fatal(err)
	}
	for _, code := range done.Codes { // gift cards: treat codes like cash
		fmt.Println(code.Code)
	}
}

func ExampleOrdersService_WaitMany() {
	ctx := context.Background()
	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	res, err := c.Orders.WaitMany(ctx, []string{"0b6f3c2e-6a51-4d7e-9a43-1f2d3c4b5a69"}, nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(res.Finished), "finished,", len(res.Pending), "still pending,", len(res.NotFound), "unknown")
}

func ExampleOrdersService_ListAll() {
	ctx := context.Background()
	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	it := c.Orders.ListAll(ctx, &shop2topup.ListParams{Status: shop2topup.StatusCompleted})
	for it.Next() {
		fmt.Println(it.Order().ID)
	}
	if err := it.Err(); err != nil {
		log.Fatal(err)
	}
}

func ExampleVerifyWebhook() {
	http.HandleFunc("/shop2topup/webhook", func(w http.ResponseWriter, r *http.Request) {
		// The unsigned setup check sent when you save the URL: answer 2xx, do nothing else.
		if r.Header.Get("X-Shop2Topup-Event") == shop2topup.EventWebhookTest && r.Header.Get(shop2topup.SignatureHeader) == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		raw, err := io.ReadAll(r.Body) // the raw bytes: never decode JSON before verifying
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
			// Save the new status BEFORE answering 2xx (an error answer is tried again); safe to run twice.
			fmt.Println(event.Order.ID, event.Order.Status)
		}
		w.WriteHeader(http.StatusOK) // then answer; slow work (emails, delivery) after this
	})
}

func ExampleError() {
	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	_, err := c.Players.Check(context.Background(), shop2topup.CheckParams{PackID: 999, PlayerID: "123456789"})
	var e *shop2topup.Error
	if errors.As(err, &e) {
		switch e.Action { // branch on Action (or Code), never on Message
		case shop2topup.ActionFixInput:
			fmt.Println("ask the buyer to fix:", e.Code, e.Details["field"])
		case shop2topup.ActionChooseOther:
			fmt.Println("player region:", e.Details["player_region"])
		case shop2topup.ActionRetrySoon, shop2topup.ActionRetryLater:
			fmt.Println("try again later", e.RetryAfter)
		default:
			fmt.Println("contact support:", e.Code)
		}
	}
}
