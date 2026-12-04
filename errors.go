package shop2topup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// What the caller should do next (Error.Action). The server may add actions later, so
// Action stays a plain string: treat an unknown one like ActionContactSupport.
const (
	ActionFixInput       = "FIX_INPUT"       // the request is wrong: fix it and try again
	ActionRetrySoon      = "RETRY_SOON"      // same request again after RetryAfter (the SDK already tried)
	ActionRetryLater     = "RETRY_LATER"     // temporarily unavailable: try later
	ActionTopUp          = "TOP_UP"          // reload the wallet
	ActionChooseOther    = "CHOOSE_OTHER"    // this player can't get this pack: pick another pack
	ActionContactSupport = "CONTACT_SUPPORT" // retrying won't help
	ActionCheckOrder     = "CHECK_ORDER"     // the order may exist: Orders.Get before anything else
	ActionSignIn         = "SIGN_IN"         // in the action list, but the reseller API does not send it: a bad or replaced key is INVALID_API_KEY / MISSING_API_KEY (HTTP 401, FIX_INPUT)
	ActionNone           = "NONE"            // nothing to do (e.g. NO_REQUIREMENTS_FOUND: the category needs no input)
)

// Error is the one error type of the SDK: every API refusal and every local refusal.
// Use errors.As and branch on Action (or Code), never on Message.
//
//	var e *shop2topup.Error
//	if errors.As(err, &e) && e.Action == shop2topup.ActionTopUp { ... }
type Error struct {
	// Code is the server error.code or an SDK code (CodeConnectionError, CodeTimeout, ...).
	// Unknown server codes pass through unchanged.
	Code string
	// Message is human text. Never branch on it.
	Message string
	// Action is what to do next: ActionFixInput, ActionTopUp, ActionRetrySoon, ...
	Action string
	// Retryable is true when the same request may succeed later.
	Retryable bool
	// RetryAfter is the wait the server asked for (error.retry_after or the Retry-After
	// header), or nil when it gave none.
	RetryAfter *time.Duration
	// Status is the HTTP status; 0 for a transport error or an error made before any request.
	Status int
	// Details is error.details merged with every other key the server put inside error
	// (quota fields, max_quantity, player_region, ...). Never nil. Numbers are json.Number.
	Details map[string]any
	// OrderID is set on errors of Orders.Buy, Orders.Get and Orders.Wait.
	OrderID string
	// Order is the last order seen, on CodeWaitTimeout.
	Order *Order
	// Raw is the error body as received (the API key is masked), or nil.
	Raw json.RawMessage

	cause error
	// mayExist forces OrderMayExist: set inside Buy (DUPLICATE_ORDER then a failed read; a
	// refusal after an uncertain attempt with no order found; CANCELLED).
	mayExist bool
}

// Error returns "shop2topup: CODE: message".
func (e *Error) Error() string {
	if e == nil {
		return "shop2topup: <nil>"
	}
	return "shop2topup: " + e.Code + ": " + e.Message
}

// GoString keeps %#v short and free of transport internals.
func (e *Error) GoString() string {
	if e == nil {
		return "(*shop2topup.Error)(nil)"
	}
	return fmt.Sprintf("&shop2topup.Error{Code:%q, Action:%q, Retryable:%t, Status:%d, OrderID:%q, Message:%q}",
		e.Code, e.Action, e.Retryable, e.Status, e.OrderID, e.Message)
}

// Unwrap returns the underlying cause, if any: the context error of CodeCancelled, or a
// redacted copy of the transport error (its text has the key masked; errors.Is and a net.Error
// Timeout check still work on it). The original transport error is never reachable.
func (e *Error) Unwrap() error { return e.cause }

// CodeCancelled is a Go-only SDK code (not in the shared catalog): the caller's ctx ended
// (cancelled or past its deadline) while Orders.Buy was running. Action is ActionCheckOrder,
// OrderMayExist is true, OrderID is set, and errors.Is(err, context.Canceled) /
// errors.Is(err, context.DeadlineExceeded) still match. Call Buy again with the same OrderID.
const CodeCancelled = "CANCELLED"

// redactedError stands in for a transport error inside *Error: Error() is the masked text, and
// it keeps errors.Is (context, syscall, net.ErrClosed, ...) and the net.Error Timeout check of
// the original without ever handing the original (which may quote the key) to the caller.
type redactedError struct {
	msg  string
	orig error
}

func (r *redactedError) Error() string { return r.msg }

// Is answers for the original error; only a bool leaves, never the original.
func (r *redactedError) Is(target error) bool { return errors.Is(r.orig, target) }

// Timeout makes errors.As(err, &netErr) work for timeout checks.
func (r *redactedError) Timeout() bool {
	var ne net.Error
	return errors.As(r.orig, &ne) && ne.Timeout()
}

// Temporary completes net.Error.
func (r *redactedError) Temporary() bool {
	var ne interface{ Temporary() bool }
	return errors.As(r.orig, &ne) && ne.Temporary()
}

// Format prints only the masked text for every verb (%v, %+v, %#v, ...).
func (r *redactedError) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(r.msg)) }

// Is makes errors.Is(err, &shop2topup.Error{Code: shop2topup.CodeOutOfStock}) match on Code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t != nil && e != nil && t.Code != "" && t.Code == e.Code
}

// HasCode reports whether Code equals code.
func (e *Error) HasCode(code string) bool { return e != nil && e.Code == code }

// IsInsufficientBalance: the wallet is too low (CodeInsufficientBalance).
func (e *Error) IsInsufficientBalance() bool { return e.HasCode(CodeInsufficientBalance) }

// IsPlayerNotFound: the game confirmed the player id does not exist (CodePlayerNotFound).
func (e *Error) IsPlayerNotFound() bool { return e.HasCode(CodePlayerNotFound) }

// IsOutOfStock: CodeOutOfStock or CodeInsufficientStock (see AvailableQuantity).
func (e *Error) IsOutOfStock() bool {
	return e.HasCode(CodeOutOfStock) || e.HasCode(CodeInsufficientStock)
}

// IsPriceIncreased: the live price is above your ExpectedPrice (see CurrentPrice).
func (e *Error) IsPriceIncreased() bool { return e.HasCode(CodePriceIncreased) }

// OrderMayExist reports whether the call may have reached the server and created an order:
// true for transport errors, TIMEOUT, UNEXPECTED_RESPONSE, any 5xx, DUPLICATE_ORDER, CANCELLED
// and every CHECK_ORDER action; false for a server 4xx refusal (other than DUPLICATE_ORDER) and
// for a local refusal made before sending. Inside Buy it is also forced true for an error of
// the follow-up read after DUPLICATE_ORDER (the server said the order exists), and for a 4xx
// refusal that came after an attempt with an uncertain outcome when the order could not be
// read (the first attempt may still be committing).
//
// It speaks only for the call that returned it. Retrying Buy with the same OrderID is always
// safe; make a new OrderID only when OrderMayExist is false. After a crash or restart, read the
// saved id first (Orders.Get): a resumed Buy can be refused (PRICE_INCREASED, OUT_OF_STOCK...)
// with OrderMayExist false even though the earlier attempt made the order, because the server
// checks price and stock before the id.
func (e *Error) OrderMayExist() bool {
	if e == nil {
		return false
	}
	if e.mayExist {
		return true
	}
	switch e.Code {
	case CodeConnectionError, CodeTimeout, CodeUnexpectedResponse, CodeDuplicateOrder, CodeCancelled:
		return true
	}
	return e.Status >= 500 || e.Action == ActionCheckOrder
}

// IsRateLimited: CodeRateLimitExceeded (per-minute bucket or the daily player-check quota).
func (e *Error) IsRateLimited() bool { return e.HasCode(CodeRateLimitExceeded) }

// CurrentPrice is the live unit price on CodePriceIncreased (details.current_unit_price).
func (e *Error) CurrentPrice() (Money, bool) {
	m := moneyFromAny(e.Details["current_unit_price"])
	return m, m != ""
}

// ExpectedPrice is the price you sent, on CodePriceIncreased (details.expected_unit_price).
func (e *Error) ExpectedPrice() (Money, bool) {
	m := moneyFromAny(e.Details["expected_unit_price"])
	return m, m != ""
}

var digitsRe = regexp.MustCompile(`^\d+$`)

// AvailableQuantity is how many units can be ordered right now, on CodeInsufficientStock
// (details.max_quantity).
func (e *Error) AvailableQuantity() (int, bool) {
	switch v := e.Details["max_quantity"].(type) {
	case json.Number:
		if n, err := strconv.Atoi(v.String()); err == nil {
			return n, true
		}
	case string:
		if digitsRe.MatchString(v) {
			if n, err := strconv.Atoi(v); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// ErrorCatalogEntry is one code of spec/error-catalog.json.
type ErrorCatalogEntry struct {
	Code string
	// HTTPStatus the server answers with; 0 for an SDK-only code.
	HTTPStatus int
	// Action is "" only for retired codes the server no longer sends.
	Action    string
	Retryable bool
	// Retired: the server no longer sends this code.
	Retired bool
	// SDK: a code the SDK makes itself (it may also be a server code).
	SDK bool
}

// ErrorCatalog returns a copy of every known code (server codes, then SDK-only codes).
func ErrorCatalog() []ErrorCatalogEntry {
	out := make([]ErrorCatalogEntry, len(errorCatalog))
	copy(out, errorCatalog)
	return out
}

// LookupCode returns the catalog entry of a code.
func LookupCode(code string) (ErrorCatalogEntry, bool) {
	for _, e := range errorCatalog {
		if e.Code == code {
			return e, true
		}
	}
	return ErrorCatalogEntry{}, false
}

// sdkError builds an SDK-made error with the catalog's action and retryable.
func sdkError(code, message string) *Error {
	e := &Error{Code: code, Message: message, Action: ActionContactSupport, Details: map[string]any{}}
	if entry, ok := LookupCode(code); ok {
		if entry.Action != "" {
			e.Action = entry.Action
		}
		e.Retryable = entry.Retryable
	}
	return e
}

var standardErrorKeys = map[string]bool{"code": true, "message": true, "action": true, "retryable": true, "retry_after": true, "details": true}

// decodeAny decodes JSON keeping numbers exact (json.Number).
func decodeAny(raw json.RawMessage) any {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil
	}
	return v
}

// errorFromBody builds the error of a body {success:false, error:{code,...}}; nil when the
// body does not have that shape.
func errorFromBody(body map[string]json.RawMessage, rawBody []byte, status int, headerRetryAfter *time.Duration) *Error {
	eObj, ok := asObject(body["error"])
	if !ok {
		return nil
	}
	code, ok := asString(eObj["code"])
	if !ok || code == "" {
		return nil
	}
	details := map[string]any{}
	for k, v := range eObj {
		if !standardErrorKeys[k] {
			details[k] = decodeAny(v)
		}
	}
	if dRaw, present := eObj["details"]; present && !isNull(dRaw) {
		if dv, ok := decodeAny(dRaw).(map[string]any); ok {
			for k, v := range dv {
				details[k] = v
			}
		} else {
			details["details"] = decodeAny(dRaw)
		}
	}

	entry, known := LookupCode(code)
	action, _ := asString(eObj["action"])
	if action == "" {
		switch {
		case known && entry.Action != "":
			action = entry.Action
		case status >= 500:
			action = ActionRetryLater
		default:
			action = ActionContactSupport
		}
	}
	retryable, hasRetryable := asBool(eObj["retryable"])
	if !hasRetryable {
		if known {
			retryable = entry.Retryable
		} else {
			retryable = status >= 500
		}
	}
	message, _ := asString(eObj["message"])
	if message == "" {
		message = code
	}
	retryAfter := secondsFromJSON(eObj["retry_after"])
	if retryAfter == nil {
		retryAfter = headerRetryAfter
	}
	return &Error{
		Code:       code,
		Message:    message,
		Action:     action,
		Retryable:  retryable,
		RetryAfter: retryAfter,
		Status:     status,
		Details:    details,
		Raw:        json.RawMessage(append([]byte(nil), rawBody...)),
	}
}

// secondsFromJSON reads a non-negative number of seconds (number or numeric string).
func secondsFromJSON(raw json.RawMessage) *time.Duration {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil
	}
	s := string(t)
	if t[0] == '"' {
		if err := json.Unmarshal(t, &s); err != nil {
			return nil
		}
		s = strings.TrimSpace(s)
	}
	return parseSeconds(s)
}

var secondsRe = regexp.MustCompile(`^\d+(\.\d+)?$`)

func parseSeconds(s string) *time.Duration {
	if !secondsRe.MatchString(s) {
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	d := time.Duration(f * float64(time.Second))
	return &d
}
