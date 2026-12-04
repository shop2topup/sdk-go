package shop2topup

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

// SignatureHeader is the header that carries the webhook signature.
const SignatureHeader = "X-Shop2Topup-Signature"

// NoTimestampCheck as VerifyOptions.Tolerance turns the age check off (not for production).
const NoTimestampCheck time.Duration = -1

// DefaultWebhookTolerance is the largest allowed gap between now and the body timestamp.
const DefaultWebhookTolerance = 5 * time.Minute

// VerifyOptions tunes VerifyWebhook. nil = defaults (and then a secret is missing).
type VerifyOptions struct {
	// Secret is your webhook secret from the reseller panel. On Client.Webhooks.Verify it
	// defaults to WithWebhookSecret.
	Secret string
	// Tolerance is the largest allowed gap between Now and the body timestamp, either way.
	// 0 = DefaultWebhookTolerance (5 min); NoTimestampCheck turns the check off.
	Tolerance time.Duration
	// Now is the verifier's clock (zero = time.Now, or the client's clock).
	Now time.Time
}

var (
	signatureRe = regexp.MustCompile(`^sha256=([0-9a-fA-F]{64})$`)
	isoDateRe   = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})$`)
)

// VerifyWebhook verifies a Shop2Topup webhook and returns the event. rawBody must be the
// request body bytes exactly as received (io.ReadAll(r.Body)), never re-serialised JSON;
// signatureHeader is r.Header.Get(shop2topup.SignatureHeader).
//
// The setup check we send when you save the URL in the panel is unsigned (header
// X-Shop2Topup-Event: webhook.test, no signature header): answer it with 2xx and do nothing
// else, before calling VerifyWebhook. Every other delivery is signed: verify it. A delivery that
// gets no 2xx within 10 s is sent again 30 s and then 1 min later (3 tries in all), so save the
// status before answering 2xx and keep the handler safe to run twice.
//
// Refusals are *Error: CodeWebhookSecretMissing, CodeWebhookSignatureInvalid,
// CodeWebhookPayloadInvalid, CodeWebhookTimestampTooOld. Unknown event types are returned,
// not refused.
func VerifyWebhook(rawBody []byte, signatureHeader string, opts *VerifyOptions) (*WebhookEvent, error) {
	var o VerifyOptions
	if opts != nil {
		o = *opts
	}
	if o.Secret == "" {
		return nil, sdkError(CodeWebhookSecretMissing, "No webhook secret: pass VerifyOptions.Secret (or WithWebhookSecret on the client).")
	}
	header := strings.TrimSpace(signatureHeader)
	if header == "" {
		return nil, invalidSignature("the " + SignatureHeader + " header is missing")
	}
	m := signatureRe.FindStringSubmatch(header)
	if m == nil {
		return nil, invalidSignature("the header is not sha256=<64 hex characters>")
	}
	given, err := hex.DecodeString(strings.ToLower(m[1]))
	if err != nil {
		return nil, invalidSignature("the header is not sha256=<64 hex characters>")
	}
	mac := hmac.New(sha256.New, []byte(o.Secret))
	mac.Write(rawBody)
	if !hmac.Equal(given, mac.Sum(nil)) {
		return nil, invalidSignature("HMAC mismatch (wrong secret, or the body was changed or re-serialised)")
	}

	body, ok := asObject(json.RawMessage(rawBody))
	if !ok {
		if json.Valid(rawBody) {
			return nil, invalidPayload("the body is not a JSON object")
		}
		return nil, invalidPayload("the body is not JSON")
	}
	typ, _ := asString(body["event"])
	if typ == "" {
		return nil, invalidPayload("`event` is missing")
	}
	tsText, _ := asString(body["timestamp"])
	ts, ok := parseTime(tsText)
	if !isoDateRe.MatchString(tsText) || !ok {
		return nil, invalidPayload("`timestamp` is not an ISO date")
	}

	tolerance := o.Tolerance
	if tolerance == 0 {
		tolerance = DefaultWebhookTolerance
	}
	if tolerance > 0 {
		now := o.Now
		if now.IsZero() {
			now = time.Now()
		}
		// Compare instants: time.Sub saturates (a year-2500 timestamp gives the minimum Duration,
		// whose negation is still negative), so |now − ts| is never computed directly.
		if ts.After(now.Add(tolerance)) || ts.Before(now.Add(-tolerance)) {
			var age time.Duration // saturating, only for the message
			if ts.After(now) {
				age = ts.Sub(now)
			} else {
				age = now.Sub(ts)
			}
			return nil, sdkError(CodeWebhookTimestampTooOld, fmt.Sprintf(
				"Webhook timestamp is %d s away from now (tolerance %d s): replayed, or the server clock is off.",
				int64(math.Round(age.Seconds())), int64(tolerance/time.Second)))
		}
	}

	ev := &WebhookEvent{Type: typ, SentAt: ts, Raw: copyRaw(rawBody)}
	if data, ok := asObject(body["data"]); ok {
		if strings.HasPrefix(typ, "order.") {
			ev.Order = toOrder(body["data"], data)
		}
		ev.Message = str(data["message"])
	}
	return ev, nil
}

func invalidSignature(why string) *Error {
	return sdkError(CodeWebhookSignatureInvalid, "Webhook signature is not valid: "+why+".")
}

func invalidPayload(why string) *Error {
	return sdkError(CodeWebhookPayloadInvalid, "Webhook body is signed correctly but is not a Shop2Topup event: "+why+".")
}

// WebhooksService is c.Webhooks.
type WebhooksService struct {
	c *core
}

// Verify is VerifyWebhook with the client's webhook secret and clock as defaults.
func (s *WebhooksService) Verify(rawBody []byte, signatureHeader string, opts *VerifyOptions) (*WebhookEvent, error) {
	var o VerifyOptions
	if opts != nil {
		o = *opts
	}
	if o.Secret == "" {
		o.Secret = s.c.webhookSecret
	}
	if o.Now.IsZero() {
		o.Now = s.c.clock()
	}
	return VerifyWebhook(rawBody, signatureHeader, &o)
}
