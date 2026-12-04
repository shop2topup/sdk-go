// Quick start: find a pack, show its price and the player name, buy it, wait for the result.
//
//	SHOP2TOPUP_API_KEY=<keyId>.<secret> go run ./examples/quickstart "free fire" 123456789
//
// This places a REAL order paid from your wallet.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

func main() {
	if len(os.Args) < 3 {
		log.Fatal("usage: quickstart <search text> <player id>")
	}
	text, playerID := os.Args[1], os.Args[2]
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	c := shop2topup.New(os.Getenv("SHOP2TOPUP_API_KEY"))
	if err := c.Err(); err != nil {
		log.Fatal(err)
	}

	acc, err := c.Account.Get(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("wallet:", acc.Balance)

	packs, err := c.Catalog.Find(ctx, text, &shop2topup.FindOptions{Type: shop2topup.PackTypeTopup})
	if err != nil {
		log.Fatal(err)
	}
	if len(packs) == 0 {
		log.Fatal("no top-up pack matches")
	}
	pack := packs[0]

	price, err := c.Catalog.Price(ctx, pack.ID) // the exact price: show it, keep it
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s costs %s USD\n", pack.Name, price.Price)

	fields, err := c.Catalog.Fields(ctx, pack.CategoryID) // build your form from these
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range fields {
		fmt.Printf("field %s (%s) %v\n", f.Name, f.Type, f.Options)
	}

	player, err := c.Players.Check(ctx, shop2topup.CheckParams{PackID: pack.ID, PlayerID: playerID})
	if err != nil {
		log.Fatal(err)
	}
	if player.Needed {
		fmt.Println("player:", player.PlayerName) // the buyer confirms this name
	}

	orderID := shop2topup.NewOrderID() // in a real shop: save it in your database BEFORE Buy
	order, err := c.Orders.Buy(ctx, shop2topup.BuyParams{
		OrderID:       orderID,
		PackID:        pack.ID,
		Quantity:      1,
		ExpectedPrice: price.Price,
		Fields:        map[string]string{"player_id": playerID},
	})
	if err != nil {
		var e *shop2topup.Error
		if errors.As(err, &e) {
			log.Fatalf("refused: %s (do: %s)", e.Code, e.Action)
		}
		log.Fatal(err)
	}
	fmt.Println("order", order.ID, order.Status)

	done, err := c.Orders.Wait(ctx, order.ID, nil)
	if err != nil {
		log.Fatal(err) // WAIT_TIMEOUT: still pending, not lost; check later
	}
	fmt.Println("final status:", done.Status)
}
