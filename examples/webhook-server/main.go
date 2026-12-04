// Webhook receiver with net/http.
//
//	SHOP2TOPUP_WEBHOOK_SECRET=<secret> go run ./examples/webhook-server
//
// Answers the unsigned setup check the panel sends when you save the URL (2xx, nothing else),
// verifies every other delivery on the raw body bytes, saves the new status BEFORE answering 2xx
// (a 2xx ends our tries; an error answer makes us try again, 3 tries in all), starts slow work
// only after answering, and is safe to run twice for the same order (the same message can arrive
// more than once).
package main

import (
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

func main() {
	secret := os.Getenv("SHOP2TOPUP_WEBHOOK_SECRET")
	if secret == "" {
		// The secret is shown in the panel only after the URL passed the setup check: start this
		// receiver with any placeholder value, save the URL, then restart it with the real secret.
		log.Fatal("set SHOP2TOPUP_WEBHOOK_SECRET")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/shop2topup/webhook", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// The setup check sent when you save the URL in the panel: unsigned (no signature header),
		// event webhook.test. Answer 2xx within 10 s and do nothing else, or the panel refuses the URL.
		if r.Header.Get("X-Shop2Topup-Event") == shop2topup.EventWebhookTest && r.Header.Get(shop2topup.SignatureHeader) == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20)) // raw bytes, never decoded JSON
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		// Everything else is signed: verify it.
		event, err := shop2topup.VerifyWebhook(raw, r.Header.Get(shop2topup.SignatureHeader),
			&shop2topup.VerifyOptions{Secret: secret})
		if err != nil {
			var e *shop2topup.Error
			if errors.As(err, &e) {
				http.Error(w, e.Code, http.StatusBadRequest)
				return
			}
			http.Error(w, "error", http.StatusBadRequest)
			return
		}
		// 1. Save first: a quick, idempotent write. If it fails, answer 500 (never 200): we try
		//    again 30 s and then 1 min later.
		switch event.Type {
		case shop2topup.EventWebhookTest:
			log.Println("test webhook:", event.Message) // the panel's signed Test button
		case shop2topup.EventOrderCompleted, shop2topup.EventOrderRefunded:
			// Top-ups: one message per unit delivered or refunded. Gift cards: one message when the
			// order settles (order.refunded also for a partly delivered order, status partial).
			// event.Order.Status is the whole order's status: update your order from it, only
			// forwards (pending → completed / partial / refunded), keyed on event.Order.ID.
			log.Printf("order %s is %s", event.Order.ID, event.Order.Status)
		default:
			log.Println("newer event type:", event.Type)
		}

		w.WriteHeader(http.StatusOK) // 2. then answer, within 10 s
		// 3. slow work (emails, delivery) only here, after answering: e.g. go notifyBuyer(...)
	})

	srv := &http.Server{Addr: ":8080", Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
