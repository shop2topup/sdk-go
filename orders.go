package shop2topup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const batchSize = 50

// OrdersService is c.Orders: buy, read, list and wait for orders.
type OrdersService struct {
	c   *core
	err error
}

// BuyParams is the input of Orders.Buy.
type BuyParams struct {
	// OrderID is your order id (UUID). Make it with NewOrderID, save it in your database, then
	// call Buy; reuse it on every retry. "" = the SDK makes a UUID v4 once for this call.
	OrderID string
	PackID  int64
	// Quantity is an integer >= 1; 0 means 1.
	Quantity int
	// ExpectedPrice is required: the exact six-decimal price from Catalog.Price (PackPrice.Price)
	// that you showed your buyer, sent unchanged as the price guard. Never the pack list's
	// Pack.Price: it is a browsing guide and can be rounded. A higher live price gives
	// CodePriceIncreased and nothing is charged. The SDK never fills it in.
	ExpectedPrice Money
	// Fields is the field_name → value map from Catalog.Fields; nil or empty for gift cards.
	Fields map[string]string
}

// ListParams filters Orders.List and Orders.ListAll. nil = defaults.
type ListParams struct {
	Status OrderStatus
	// From and To filter on creation time (zero = no filter).
	From time.Time
	To   time.Time
	// Page is 1-based (0 = 1).
	Page int
	// Limit is 1–100 (0 = server default 50; ListAll uses 100).
	Limit int
}

// WaitOptions tunes Orders.Wait and Orders.WaitMany. nil = defaults.
type WaitOptions struct {
	// Timeout is the longest wait (0 = 10 min).
	Timeout time.Duration
	// FirstPollDelay is the wait before the first check (0 = 2 s), so an order that finishes
	// in seconds (most gift cards) comes back fast.
	FirstPollDelay time.Duration
	// PollInterval is the time between later checks (0 = 20 s for Wait, 30 s for WaitMany;
	// at least 1 s).
	PollInterval time.Duration
	// OnUpdate is called each time an order's status or unit counts change (also on the
	// first read).
	OnUpdate func(*Order)
}

// GetManyResult is the result of Orders.GetMany.
type GetManyResult struct {
	Orders   []Order
	NotFound []string
}

// WaitManyResult is the result of Orders.WaitMany.
type WaitManyResult struct {
	Finished []Order
	// Pending are the orders still pending when the timeout came (last state seen).
	Pending  []Order
	NotFound []string
	// Unchecked are ids never read before the timeout (many ids, short timeout). Normally empty.
	Unchecked []string
}

func withOrderID(err error, id string) error {
	var e *Error
	if errors.As(err, &e) {
		e.OrderID = id
	}
	return err
}

func localError(code, message, orderID string) *Error {
	e := sdkError(code, message)
	e.OrderID = orderID
	return e
}

type createBody struct {
	OrderID           string            `json:"order_id"`
	SubCategoryID     int64             `json:"sub_category_id"`
	Quantity          int               `json:"quantity"`
	Requirements      map[string]string `json:"requirements"`
	ExpectedUnitPrice string            `json:"expected_unit_price"`
}

// Buy places an order (debits the wallet) and returns it, normally pending. It does not wait:
// call Wait.
//
// Safe to retry: the SDK sends the same order_id and the same body bytes on every attempt;
// when the server already has the order (DUPLICATE_ORDER), the existing order comes back with
// AlreadyExisted true. When an attempt's answer was lost (timeout, transport error, 5xx) and a
// later attempt is refused (e.g. PRICE_INCREASED), Buy reads the order: if the first attempt
// made it, it comes back with AlreadyExisted true; otherwise the refusal comes back with
// OrderMayExist() true. Errors carry OrderID; when ctx ends, the error is CodeCancelled.
func (s *OrdersService) Buy(ctx context.Context, p BuyParams) (*Order, error) {
	if s.err != nil {
		return nil, s.err
	}
	price := string(p.ExpectedPrice)
	if !isDecimalString(price) {
		why := "ExpectedPrice must be a decimal string"
		if price == "" {
			why = "ExpectedPrice is required"
		}
		return nil, localError(CodeMissingExpectedPrice,
			why+": pass the exact six-decimal price you showed your buyer, e.g. price.Price from c.Catalog.Price(ctx, packID).", p.OrderID)
	}
	quantity := p.Quantity
	if quantity == 0 {
		quantity = 1
	}
	if quantity < 1 {
		return nil, localError(CodeInvalidQuantity, "Quantity must be an integer >= 1.", p.OrderID)
	}
	if p.OrderID != "" && !uuidRe.MatchString(p.OrderID) {
		return nil, localError(CodeInvalidUUIDFormat, "OrderID must be a UUID (xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx).", p.OrderID)
	}
	requirements := map[string]string{}
	for k, v := range p.Fields {
		requirements[k] = v
	}

	// Made once, before the first attempt; every attempt sends these exact bytes.
	orderID := p.OrderID
	if orderID == "" {
		orderID = NewOrderID()
	}
	body, err := json.Marshal(createBody{
		OrderID: orderID, SubCategoryID: p.PackID, Quantity: quantity, Requirements: requirements, ExpectedUnitPrice: price,
	})
	if err != nil {
		return nil, err
	}

	sawUncertain := false
	res, raw, err := s.c.do(ctx, request{method: http.MethodPost, path: "/orders/create", body: body, sawUncertain: &sawUncertain})
	if err != nil {
		return s.buyFailed(ctx, err, orderID, sawUncertain)
	}

	var orderRaw json.RawMessage
	var obj object
	if outer, ok := asObject(res["data"]); ok {
		if o, ok := looksLikeOrder(outer["data"]); ok {
			orderRaw, obj = outer["data"], o
		} else if o, ok := looksLikeOrder(res["data"]); ok {
			orderRaw, obj = res["data"], o
		}
	}
	if obj == nil {
		e := s.c.shapeError(raw, "no order at `data.data`; the order may exist: read it with Orders.Get(ctx, orderID)")
		e.OrderID = orderID
		return nil, e
	}
	return toOrder(orderRaw, obj), nil
}

// buyFailed turns the error of the create call into Buy's answer (SDK_CONTRACT.md §3.1.5,
// §10.15, §10.17, §10.19). Every error it returns carries orderID.
//   - DUPLICATE_ORDER → read the order: found → AlreadyExisted; the read fails → the read's
//     error, OrderMayExist forced true (the server just said the order exists).
//   - an earlier attempt of this call had an uncertain outcome and the final error is a plain
//     refusal (PRICE_INCREASED, OUT_OF_STOCK, a player error, a 429 not waited for...): the
//     server checks those before its duplicate check, so the first attempt may have made the
//     order → read it: found → AlreadyExisted; not found or the read fails → the refusal with
//     OrderMayExist forced true; the caller's ctx ending during that read → CodeCancelled.
//   - the caller's ctx ended → CodeCancelled.
func (s *OrdersService) buyFailed(ctx context.Context, err error, orderID string, sawUncertain bool) (*Order, error) {
	var e *Error
	if !errors.As(err, &e) {
		return nil, cancelledOr(err, orderID)
	}
	e.OrderID = orderID
	switch {
	case e.Code == CodeDuplicateOrder:
		existing, gerr := s.get(ctx, orderID, false)
		if gerr != nil {
			var re *Error
			if !errors.As(gerr, &re) {
				return nil, cancelledOr(gerr, orderID)
			}
			re.OrderID = orderID
			re.mayExist = true
			return nil, re
		}
		existing.AlreadyExisted = true
		return existing, nil
	case sawUncertain && !uncertainOutcome(e):
		existing, gerr := s.get(ctx, orderID, false)
		if gerr == nil {
			existing.AlreadyExisted = true
			return existing, nil
		}
		// The caller's ctx ended during the read (a bare ctx error; an *Error such as the read's
		// own TIMEOUT is not a cancel): CANCELLED, never the earlier refusal (§10.19).
		var re *Error
		if !errors.As(gerr, &re) {
			return nil, cancelledOr(gerr, orderID)
		}
		e.mayExist = true
		return nil, e
	}
	return nil, e
}

// cancelledOr wraps a context error (the caller's ctx ended during Buy) as *Error CodeCancelled;
// any other error comes back unchanged.
func cancelledOr(err error, orderID string) error {
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &Error{
		Code: CodeCancelled,
		Message: "The call ended (" + err.Error() + ") before the answer of Orders.Buy arrived; the order may exist: " +
			"read it with Orders.Get or call Buy again with the same OrderID.",
		Action:    ActionCheckOrder,
		Retryable: true,
		Details:   map[string]any{},
		OrderID:   orderID,
		cause:     err,
		mayExist:  true,
	}
}

// Get returns one order with its units and codes. Limit: 3 reads a minute per order.
func (s *OrdersService) Get(ctx context.Context, orderID string) (*Order, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.get(ctx, orderID, false)
}

func (s *OrdersService) get(ctx context.Context, orderID string, noRetry429 bool) (*Order, error) {
	if !uuidRe.MatchString(orderID) {
		return nil, localError(CodeInvalidUUIDFormat, "orderID must be a UUID.", orderID)
	}
	res, raw, err := s.c.do(ctx, request{method: http.MethodGet, path: "/orders/" + url.PathEscape(orderID), noRetry429: noRetry429})
	if err != nil {
		return nil, withOrderID(err, orderID)
	}
	o, ok := looksLikeOrder(res["data"])
	if !ok {
		e := s.c.shapeError(raw, "no order at `data`")
		e.OrderID = orderID
		return nil, e
	}
	return toOrder(res["data"], o), nil
}

// GetMany reads many orders at once (50 per call; the SDK splits). Unknown ids come back in
// NotFound. Limit: 2 calls a minute. The first call follows the normal retry rules; after it, a
// 429 between calls sleeps RetryAfter (any length, even above MaxRetryWait) and sends the same
// ids again, like ListAll between pages, so more than 100 ids take about a minute per extra 100.
// Cancel ctx to stop waiting.
func (s *OrdersService) GetMany(ctx context.Context, orderIDs []string) (*GetManyResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := &GetManyResult{Orders: []Order{}, NotFound: []string{}}
	for i := 0; i < len(orderIDs); {
		end := i + batchSize
		if end > len(orderIDs) {
			end = len(orderIDs)
		}
		later := i > 0
		r, err := s.getMany(ctx, orderIDs[i:end], later)
		if err != nil {
			// SDK_CONTRACT.md §10.20: a 429 between chunks never ends GetMany.
			var e *Error
			if later && errors.As(err, &e) && e.Status == 429 {
				if serr := s.c.sleep(ctx, delayAfter429(e, 30*time.Second)); serr != nil {
					return nil, serr
				}
				continue // the same chunk again
			}
			return nil, err
		}
		out.Orders = append(out.Orders, r.Orders...)
		out.NotFound = append(out.NotFound, r.NotFound...)
		i = end
	}
	return out, nil
}

func (s *OrdersService) getMany(ctx context.Context, chunk []string, noRetry429 bool) (*GetManyResult, error) {
	body, err := json.Marshal(map[string][]string{"order_ids": chunk})
	if err != nil {
		return nil, err
	}
	res, raw, err := s.c.do(ctx, request{method: http.MethodPost, path: "/orders/batch", body: body, noRetry429: noRetry429})
	if err != nil {
		return nil, err
	}
	data, ok := asObject(res["data"])
	var arr []json.RawMessage
	if ok {
		arr, ok = asArray(data["orders"])
	}
	if !ok {
		return nil, s.c.shapeError(raw, "no `data.orders` array")
	}
	out := &GetManyResult{Orders: []Order{}, NotFound: []string{}}
	for _, r := range arr {
		if o, ok := looksLikeOrder(r); ok {
			out.Orders = append(out.Orders, *toOrder(r, o))
		}
	}
	if nf, ok := asArray(data["not_found"]); ok {
		for _, r := range nf {
			if id, ok := asString(r); ok {
				out.NotFound = append(out.NotFound, id)
			}
		}
	}
	return out, nil
}

func isoTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z07:00")
}

// List returns one page of your orders, newest first (no codes in this view). Limit: 2 calls
// a minute. Rows without an order id (prepaid-code purchases, not orders) are left out of Orders;
// Page, Limit, Total and TotalPages are the server's and still count them.
func (s *OrdersService) List(ctx context.Context, p *ListParams) (*OrderPage, error) {
	if s.err != nil {
		return nil, s.err
	}
	if p == nil {
		p = &ListParams{}
	}
	page, _, err := s.list(ctx, *p, false)
	return page, err
}

// list returns the page and the number of rows the server sent (before rows without an order id
// were left out), so ListAll knows when the server's list has ended.
func (s *OrdersService) list(ctx context.Context, p ListParams, noRetry429 bool) (*OrderPage, int, error) {
	q := url.Values{}
	if p.Page > 0 {
		q.Set("page", strconv.Itoa(p.Page))
	}
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	if p.Status != "" {
		q.Set("status", string(p.Status))
	}
	if !p.From.IsZero() {
		q.Set("created_after", isoTime(p.From))
	}
	if !p.To.IsZero() {
		q.Set("created_before", isoTime(p.To))
	}
	res, raw, err := s.c.do(ctx, request{method: http.MethodGet, path: "/orders", query: q, noRetry429: noRetry429})
	if err != nil {
		return nil, 0, err
	}
	data, ok := asObject(res["data"])
	var arr []json.RawMessage
	if ok {
		arr, ok = asArray(data["orders"])
	}
	if !ok {
		return nil, 0, s.c.shapeError(raw, "no `data.orders` array")
	}
	page := &OrderPage{Orders: []Order{}}
	for _, r := range arr {
		o, ok := looksLikeOrder(r)
		if !ok {
			continue
		}
		// SDK_CONTRACT.md §10.20: an empty order_id is a prepaid-code purchase, not an order.
		if id, _ := asString(o["order_id"]); id == "" {
			continue
		}
		page.Orders = append(page.Orders, *toOrder(r, o))
	}
	pg, _ := asObject(data["pagination"])
	defPage := p.Page
	if defPage == 0 {
		defPage = 1
	}
	defLimit := p.Limit
	if defLimit == 0 {
		defLimit = len(arr)
	}
	page.Page = int(intOr(pg["page"], int64(defPage)))
	page.Limit = int(intOr(pg["limit"], int64(defLimit)))
	page.Total = int(intOr(pg["total"], int64(len(arr))))
	page.TotalPages = int(intOr(pg["totalPages"], 1))
	return page, len(arr), nil
}

// OrderIterator walks every order of Orders.ListAll, page after page.
//
//	it := c.Orders.ListAll(ctx, &shop2topup.ListParams{Status: shop2topup.StatusCompleted})
//	for it.Next() {
//		o := it.Order()
//	}
//	if err := it.Err(); err != nil { ... }
type OrderIterator struct {
	s      *OrdersService
	ctx    context.Context
	params ListParams
	buf    []Order
	cur    *Order
	done   bool
	err    error
}

// ListAll returns a lazy iterator over every order matching the filters (100 per page unless
// Limit is set). The list limit is 2 calls a minute: a 429 here sleeps RetryAfter and goes on.
// Rows without an order id (prepaid-code purchases) are left out, as in List.
func (s *OrdersService) ListAll(ctx context.Context, p *ListParams) *OrderIterator {
	it := &OrderIterator{s: s, ctx: ctx, err: s.err}
	if p != nil {
		it.params = *p
	}
	if it.params.Page <= 0 {
		it.params.Page = 1
	}
	if it.params.Limit <= 0 {
		it.params.Limit = 100
	}
	if it.ctx == nil {
		it.ctx = context.Background()
	}
	return it
}

// Next moves to the next order; false at the end or on an error (see Err).
func (it *OrderIterator) Next() bool {
	if it.err != nil {
		return false
	}
	for len(it.buf) == 0 {
		if it.done {
			return false
		}
		page, rows, err := it.s.list(it.ctx, it.params, true)
		if err != nil {
			var e *Error
			if errors.As(err, &e) && e.Status == 429 {
				wait := 30 * time.Second
				if e.RetryAfter != nil {
					wait = *e.RetryAfter
				}
				if wait < time.Second {
					wait = time.Second
				}
				if serr := it.s.c.sleep(it.ctx, wait); serr != nil {
					it.err = serr
					return false
				}
				continue
			}
			it.err = err
			return false
		}
		it.buf = page.Orders
		// End on the server's rows, not on the orders kept: a page of prepaid-code rows only
		// (all left out) is not the end of the list.
		if rows == 0 || it.params.Page >= page.TotalPages {
			it.done = true
		}
		it.params.Page++
	}
	o := it.buf[0]
	it.buf = it.buf[1:]
	it.cur = &o
	return true
}

// Order is the current order (after Next returned true).
func (it *OrderIterator) Order() *Order { return it.cur }

// Err is the error that stopped the iteration, or nil.
func (it *OrderIterator) Err() error { return it.err }

// DefaultFirstPollDelay is the wait before the first check of Wait and WaitMany.
const DefaultFirstPollDelay = 2 * time.Second

func pollSettings(opts *WaitOptions, defPoll time.Duration) (timeout, first, poll time.Duration, onUpdate func(*Order)) {
	timeout, first, poll = 10*time.Minute, DefaultFirstPollDelay, defPoll
	if opts != nil {
		if opts.Timeout > 0 {
			timeout = opts.Timeout
		}
		if opts.FirstPollDelay > 0 {
			first = opts.FirstPollDelay
		}
		if opts.PollInterval > 0 {
			poll = opts.PollInterval
		}
		onUpdate = opts.OnUpdate
	}
	if poll < time.Second {
		poll = time.Second
	}
	return timeout, first, poll, onUpdate
}

func delayAfter429(e *Error, poll time.Duration) time.Duration {
	d := poll
	if e.RetryAfter != nil {
		d = *e.RetryAfter
	}
	if d < time.Second {
		d = time.Second
	}
	return d
}

// retryAfterPassesDeadline: the server's Retry-After on a 429 reaches the wait's deadline, so
// no read is allowed before it (SDK_CONTRACT.md §10.18).
func (s *OrdersService) retryAfterPassesDeadline(e *Error, deadline time.Time) bool {
	return e.RetryAfter != nil && !s.c.clock().Add(*e.RetryAfter).Before(deadline)
}

// Wait polls one order until it is completed, refunded or partial. First check after
// FirstPollDelay (default 2 s), then every PollInterval (default 20 s); a 429 sleeps RetryAfter
// and never ends the wait. On timeout (default 10 min) it returns a *Error CodeWaitTimeout with
// Order = the last order seen: the order is not lost, check it later. The last check can end a
// little after the timeout (one read, bounded by that read's own timeout).
func (s *OrdersService) Wait(ctx context.Context, orderID string, opts *WaitOptions) (*Order, error) {
	if s.err != nil {
		return nil, s.err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout, first, poll, onUpdate := pollSettings(opts, 20*time.Second)
	deadline := s.c.clock().Add(timeout)
	var last *Order
	lastPrint := ""
	delay := first
	for {
		remaining := deadline.Sub(s.c.clock())
		if remaining <= 0 {
			break
		}
		if delay > remaining {
			delay = remaining
		}
		if err := s.c.sleep(ctx, delay); err != nil {
			return nil, err
		}
		order, err := s.get(ctx, orderID, true)
		if err != nil {
			var e *Error
			if errors.As(err, &e) && e.Status == 429 {
				if s.retryAfterPassesDeadline(e, deadline) {
					break // the next allowed read is after the deadline: WAIT_TIMEOUT now, no extra read
				}
				delay = delayAfter429(e, poll)
				continue
			}
			return nil, err
		}
		last = order
		if fp := order.fingerprint(); fp != lastPrint {
			lastPrint = fp
			if onUpdate != nil {
				onUpdate(order)
			}
		}
		if order.IsFinished {
			return order, nil
		}
		delay = poll
	}
	state := "not read"
	if last != nil {
		state = string(last.Status)
	}
	e := sdkError(CodeWaitTimeout, fmt.Sprintf(
		"Order is still %s after %s. It is not lost: check it later with Orders.Get or wait for its webhook.", state, timeout))
	e.OrderID = orderID
	e.Order = last
	return nil, e
}

// WaitMany polls many orders with orders/batch (50 ids per call, one call per tick; first
// tick after FirstPollDelay, default 2 s, then every PollInterval, default 30 s) until none is
// pending or the timeout (default 10 min) comes. It never returns an error on timeout:
// unfinished orders are in Pending (or Unchecked when never read).
func (s *OrdersService) WaitMany(ctx context.Context, orderIDs []string, opts *WaitOptions) (*WaitManyResult, error) {
	if s.err != nil {
		return nil, s.err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout, first, poll, onUpdate := pollSettings(opts, 30*time.Second)
	deadline := s.c.clock().Add(timeout)

	seen := map[string]bool{}
	pending := []string{}
	for _, id := range orderIDs {
		if !seen[id] {
			seen[id] = true
			pending = append(pending, id)
		}
	}
	res := &WaitManyResult{Finished: []Order{}, Pending: []Order{}, NotFound: []string{}, Unchecked: []string{}}
	lastSeen := map[string]*Order{}
	prints := map[string]string{}
	cursor := 0
	delay := first

	for len(pending) > 0 {
		remaining := deadline.Sub(s.c.clock())
		if remaining <= 0 {
			break
		}
		if delay > remaining {
			delay = remaining
		}
		if err := s.c.sleep(ctx, delay); err != nil {
			return nil, err
		}
		if cursor >= len(pending) {
			cursor = 0
		}
		end := cursor + batchSize
		if end > len(pending) {
			end = len(pending)
		}
		chunk := append([]string(nil), pending[cursor:end]...)
		inChunk := map[string]bool{}
		for _, id := range chunk {
			inChunk[id] = true
		}
		r, err := s.getMany(ctx, chunk, true)
		if err != nil {
			var e *Error
			if errors.As(err, &e) && e.Status == 429 {
				if s.retryAfterPassesDeadline(e, deadline) {
					break // the next allowed call is after the deadline: return what we have, no extra call
				}
				delay = delayAfter429(e, poll)
				continue
			}
			return nil, err
		}
		delay = poll
		done := map[string]bool{}
		for i := range r.Orders {
			o := r.Orders[i]
			if !inChunk[o.ID] {
				continue
			}
			lastSeen[o.ID] = &o
			if fp := o.fingerprint(); prints[o.ID] != fp {
				prints[o.ID] = fp
				if onUpdate != nil {
					onUpdate(&o)
				}
			}
			if o.IsFinished {
				res.Finished = append(res.Finished, o)
				done[o.ID] = true
			}
		}
		for _, id := range r.NotFound {
			if inChunk[id] && !done[id] {
				res.NotFound = append(res.NotFound, id)
				done[id] = true
			}
		}
		kept := 0
		for _, id := range chunk {
			if !done[id] {
				kept++
			}
		}
		next := pending[:0:0]
		for _, id := range pending {
			if !done[id] {
				next = append(next, id)
			}
		}
		pending = next
		cursor += kept
	}
	for _, id := range pending {
		if o, ok := lastSeen[id]; ok {
			res.Pending = append(res.Pending, *o)
		} else {
			res.Unchecked = append(res.Unchecked, id)
		}
	}
	return res, nil
}
