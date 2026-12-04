package shop2topup_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	shop2topup "github.com/shop2topup/sdk-go"
)

type vectorFile struct {
	Secret  string `json:"secret"`
	Vectors []struct {
		Name        string          `json:"name"`
		UseSecret   json.RawMessage `json:"useSecret"`
		Body        string          `json:"body"`
		Signature   *string         `json:"signature"`
		Now         string          `json:"now"`
		Tolerance   int             `json:"tolerance"`
		Expect      string          `json:"expect"`
		ExpectEvent map[string]any  `json:"expectEvent"`
	} `json:"vectors"`
}

func loadVectors(t *testing.T) vectorFile {
	t.Helper()
	b, err := os.ReadFile(specPath("webhook_vectors.json"))
	if err != nil {
		t.Skipf("spec/webhook_vectors.json not found next to the module (%v)", err)
	}
	var v vectorFile
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Vectors) == 0 {
		t.Fatal("no vectors")
	}
	return v
}

func TestWebhookVectors(t *testing.T) {
	vf := loadVectors(t)
	for _, v := range vf.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			secret := vf.Secret
			if len(v.UseSecret) > 0 {
				if string(v.UseSecret) == "null" {
					secret = ""
				} else if err := json.Unmarshal(v.UseSecret, &secret); err != nil {
					t.Fatal(err)
				}
			}
			header := ""
			if v.Signature != nil {
				header = *v.Signature
			}
			now, err := time.Parse(time.RFC3339Nano, v.Now)
			if err != nil {
				t.Fatal(err)
			}
			tol := time.Duration(v.Tolerance) * time.Second
			if v.Tolerance == 0 {
				tol = shop2topup.NoTimestampCheck
			}
			ev, err := shop2topup.VerifyWebhook([]byte(v.Body), header, &shop2topup.VerifyOptions{Secret: secret, Tolerance: tol, Now: now})
			if v.Expect != "ok" {
				wantCode(t, err, v.Expect)
				return
			}
			if err != nil {
				t.Fatalf("want ok, got %v", err)
			}
			want := v.ExpectEvent
			if want == nil {
				return
			}
			eq(t, ev.Type, want["type"].(string), "type")
			if _, ok := want["order"]; ok {
				eq(t, ev.Order == nil, true, "order nil")
			}
			if p, ok := want["messageStartsWith"].(string); ok && !strings.HasPrefix(ev.Message, p) {
				t.Fatalf("message %q", ev.Message)
			}
			if id, ok := want["orderId"].(string); ok {
				if ev.Order == nil {
					t.Fatal("order missing")
				}
				eq(t, ev.Order.ID, id, "order id")
				eq(t, string(ev.Order.Status), want["status"].(string), "status")
				eq(t, string(ev.Order.Charged), want["charged"].(string), "charged")
				eq(t, len(ev.Order.Codes), int(want["codes"].(float64)), "codes")
			}
			if fc, ok := want["firstCode"].(string); ok {
				eq(t, ev.Order.Codes[0].Code, fc, "first code")
			}
			if _, ok := want["playerName"]; ok {
				eq(t, ev.Order.PlayerName, "", "playerName null")
			}
			if s, ok := want["summary"].(map[string]any); ok {
				got := ev.Order.Summary
				if got == nil {
					t.Fatal("summary missing")
				}
				eq(t, got.Total, int(s["total"].(float64)), "total")
				eq(t, got.Completed, int(s["completed"].(float64)), "completed")
				eq(t, got.Pending, int(s["pending"].(float64)), "pending")
				eq(t, got.Refunded, int(s["refunded"].(float64)), "refunded")
			}
			eq(t, string(ev.Raw), v.Body, "raw is the body")
		})
	}
}

func TestWebhookDefaultToleranceIs5MinutesAndClientDefaults(t *testing.T) {
	vf := loadVectors(t)
	var body, sig string
	for _, v := range vf.Vectors {
		if v.Name == "test_event" {
			body, sig = v.Body, *v.Signature
		}
	}
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	// Zero Tolerance = 5 min: 4 min ok, 6 min too old.
	if _, err := shop2topup.VerifyWebhook([]byte(body), sig, &shop2topup.VerifyOptions{Secret: vf.Secret, Now: at.Add(4 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	_, err := shop2topup.VerifyWebhook([]byte(body), sig, &shop2topup.VerifyOptions{Secret: vf.Secret, Now: at.Add(6 * time.Minute)})
	wantCode(t, err, shop2topup.CodeWebhookTimestampTooOld)
	_, err = shop2topup.VerifyWebhook([]byte(body), sig, nil)
	wantCode(t, err, shop2topup.CodeWebhookSecretMissing)

	// The client's webhook secret and clock are the defaults of Client.Webhooks.Verify.
	clk := &fakeClock{now: at.Add(time.Minute)}
	c := shop2topup.New(testKey, shop2topup.WithWebhookSecret(vf.Secret), shop2topup.WithClock(clk.Now))
	ev, err := c.Webhooks.Verify([]byte(body), sig, nil)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, ev.Type, shop2topup.EventWebhookTest, "type")
	eq(t, ev.SentAt.Equal(at), true, "sentAt")
	clk.now = at.Add(time.Hour)
	_, err = c.Webhooks.Verify([]byte(body), sig, nil)
	wantCode(t, err, shop2topup.CodeWebhookTimestampTooOld)
}
