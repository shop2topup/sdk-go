package shop2topup

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Every model keeps the server object untouched in Raw, so a new server field is never lost.

// Account is GET /account.
type Account struct {
	Email string
	// Balance is the wallet balance (six-decimal USD).
	Balance Money
	Raw     json.RawMessage
}

// Game is a game (API: big category), e.g. "Mobile Games".
type Game struct {
	ID          int64
	Name        string
	Description string // "" when none
	ImageURL    string // only with WithImages
	Raw         json.RawMessage
}

// Category is one game or brand (API: category), e.g. "Free Fire Diamonds (Global)".
type Category struct {
	ID          int64
	Name        string
	Description string
	ImageURL    string
	GameID      int64
	GameName    string
	// RegionNote says who can order from this category (countries, account or edition,
	// sign-in needs), in plain English; "" when none is written.
	RegionNote string
	Raw        json.RawMessage
}

// Pack types.
const (
	PackTypeTopup   = "topup"   // credited to a player account
	PackTypeVoucher = "voucher" // gift card: the order returns codes
)

// Pack is the thing you buy (API: subcategory), e.g. "FF 100 Diamonds".
type Pack struct {
	// ID is the API item_id: pass it as PackID.
	ID           int64
	Name         string
	Description  string
	ImageURL     string
	CategoryID   int64
	CategoryName string
	// Type is PackTypeTopup or PackTypeVoucher.
	Type string
	// InStock can be up to 5 minutes old in a list; it is not a reservation.
	InStock bool
	// Price is your unit price from the list, formatted to six decimals; "" when PricesLocked.
	// The list sends a number: Catalog.Price is the exact value to show and pass as ExpectedPrice.
	Price Money
	// PricesLocked is true when the account's prices are hidden (never reloaded, first 7 days
	// over): reload the wallet.
	PricesLocked bool
	Raw          json.RawMessage
}

// PackPrice is GET /catalog/subcategory/{packId}/price: the exact price for your account.
type PackPrice struct {
	PackID   int64
	PackName string
	// Price is what one unit costs you. Show it, store it, pass it unchanged as ExpectedPrice.
	Price Money
	// ListPrice is the undiscounted price, "" when none.
	ListPrice Money
	// Discount already applied (USD), "" when none.
	Discount Money
	InStock  bool
	// At is when the price was computed, nil when not sent.
	At  *time.Time
	Raw json.RawMessage
}

// Field is one input the buyer must fill for a category (player id, zone, server...).
type Field struct {
	// Name is the key to use in Fields (Orders.Buy, Players.Check).
	Name string
	// Type is text, number, single_select or multi_select.
	Type        string
	Placeholder string
	// Options are the allowed values for select types; empty otherwise.
	Options []string
	Raw     json.RawMessage
}

// PlayerCheck is the result of Players.Check.
type PlayerCheck struct {
	// Needed is false when this pack needs no player check (a success: go on and buy).
	Needed   bool
	PlayerID string
	// PlayerName is the in-game name: show it to the buyer before payment.
	PlayerName string
	Region     string
	ZoneID     string
	Raw        json.RawMessage
}

// OrderStatus is pending, completed, refunded or partial (or a newer status).
type OrderStatus string

// Order statuses.
const (
	StatusPending   OrderStatus = "pending"   // being delivered: keep waiting
	StatusCompleted OrderStatus = "completed" // everything delivered
	StatusRefunded  OrderStatus = "refunded"  // nothing delivered, money back in the wallet
	StatusPartial   OrderStatus = "partial"   // some delivered, the rest refunded to your wallet
)

// Code is a gift-card code. Treat it like cash.
type Code struct {
	Code      string
	Serial    string // "" when none
	ExpiresAt *time.Time
	Raw       json.RawMessage
}

// Unit is one of the Quantity deliveries of an order.
type Unit struct {
	// N is the position in the order, 1…n.
	N          int
	Status     OrderStatus
	PlayerID   string
	PlayerName string
	Amount     Money
	CreatedAt  time.Time
	FinishedAt *time.Time
	Codes      []Code
	Raw        json.RawMessage
}

// OrderSummary counts the units: Completed + Pending + Refunded = Total.
type OrderSummary struct {
	Total     int
	Completed int
	Pending   int
	Refunded  int
}

// Order is an order with its units and codes.
type Order struct {
	// ID is your order id (UUID).
	ID string
	// Status is pending until every unit is delivered or refunded; then completed, refunded or partial.
	Status OrderStatus
	// IsFinished is Status != pending.
	IsFinished bool
	PlayerID   string
	PlayerName string
	PackName   string
	Quantity   int
	// Charged is the total debited from the wallet.
	Charged    Money
	Currency   string
	CreatedAt  time.Time
	FinishedAt *time.Time
	// Codes are the gift-card codes (empty for top-ups and in Orders.List). When the order is
	// completed, all its codes are here. On partial, gift cards from stock have their delivered
	// codes here; packs delivered per unit (top-ups, and some gift-card packs) have them in each
	// Unit's Codes. Collect from both; do not decide from the pack type.
	Codes []Code
	// Units is the per-unit breakdown (from Orders.Get): top-ups and packs delivered per unit;
	// empty for gift cards from stock. On partial, the refunded amount is the sum of Amount over
	// the units with status refunded.
	Units   []Unit
	Summary *OrderSummary
	// AlreadyExisted is true when Orders.Buy found the order already created with the same
	// OrderID: you were charged once.
	AlreadyExisted bool
	Raw            json.RawMessage
}

// OrderPage is one page of Orders.List.
type OrderPage struct {
	Orders     []Order
	Page       int
	Limit      int
	Total      int
	TotalPages int
}

// WebhookEvent is a verified webhook delivery. Top-up orders send one event per unit delivered
// (order.completed) or refunded (order.refunded); gift-card orders send one when the order
// settles (order.refunded also for a partly delivered order, status partial, with the delivered
// codes in Order.Codes). Order.Status is always the whole order's status.
type WebhookEvent struct {
	// Type is order.completed, order.refunded, webhook.test, or a newer event name.
	Type string
	// SentAt is the body timestamp.
	SentAt time.Time
	// Order is set for order.* events; nil for webhook.test.
	Order *Order
	// Message is data.message of a test event, else "".
	Message string
	Raw     json.RawMessage
}

// Webhook event types.
const (
	EventOrderCompleted = "order.completed"
	EventOrderRefunded  = "order.refunded"
	EventWebhookTest    = "webhook.test"
)

// ---- mappers ----------------------------------------------------------------------------

func toAccount(raw json.RawMessage, o object) *Account {
	// The caller (AccountService.Get) refuses an answer without a wallet: no made-up zero here.
	return &Account{Email: str(o["email"]), Balance: moneyFromJSON(o["wallet"]), Raw: copyRaw(raw)}
}

func toGame(raw json.RawMessage, o object) Game {
	return Game{ID: intOr(o["id"], 0), Name: str(o["name"]), Description: str(o["description"]), ImageURL: str(o["image_url"]), Raw: copyRaw(raw)}
}

func toCategory(raw json.RawMessage, o object) Category {
	return Category{
		ID: intOr(o["id"], 0), Name: str(o["name"]), Description: str(o["description"]), ImageURL: str(o["image_url"]),
		GameID: intOr(o["big_category_id"], 0), GameName: str(o["big_category_name"]),
		RegionNote: str(o["region_note"]), Raw: copyRaw(raw),
	}
}

func toPack(raw json.RawMessage, o object, locked bool) Pack {
	typ, ok := asString(o["product_type"])
	if !ok {
		typ = PackTypeTopup
		if v, _ := asBool(o["returns_voucher"]); v {
			typ = PackTypeVoucher
		}
	}
	idRaw := o["item_id"]
	if isNull(idRaw) {
		idRaw = o["id"]
	}
	inStock, _ := asBool(o["in_stock"])
	p := Pack{
		ID: intOr(idRaw, 0), Name: str(o["name"]), Description: str(o["description"]), ImageURL: str(o["image_url"]),
		CategoryID: intOr(o["category_id"], 0), CategoryName: str(o["category_name"]), Type: typ, InStock: inStock,
		PricesLocked: locked, Raw: copyRaw(raw),
	}
	if !locked {
		p.Price = moneyFromJSON(o["price"])
	}
	return p
}

func toPackPrice(raw json.RawMessage, o object) *PackPrice {
	price := moneyFromJSON(o["unit_price"])
	if price == "" {
		return nil
	}
	inStock, _ := asBool(o["in_stock"])
	return &PackPrice{
		PackID: intOr(o["item_id"], 0), PackName: str(o["item_name"]), Price: price,
		ListPrice: moneyFromJSON(o["original_price"]), Discount: moneyFromJSON(o["discount_applied"]),
		InStock: inStock, At: timePtr(o["timestamp"]), Raw: copyRaw(raw),
	}
}

func toField(raw json.RawMessage, o object) Field {
	f := Field{Name: str(o["field_name"]), Type: str(o["data_type"]), Placeholder: str(o["placeholder"]), Options: []string{}, Raw: copyRaw(raw)}
	if f.Type == "" {
		f.Type = "text"
	}
	if arr, ok := asArray(o["select_options"]); ok {
		for _, item := range arr {
			if s, ok := asString(item); ok {
				f.Options = append(f.Options, s)
			} else if !isNull(item) {
				f.Options = append(f.Options, string(item))
			}
		}
	}
	return f
}

func toPlayerCheck(raw json.RawMessage, o object, askedPlayerID string) *PlayerCheck {
	if v, ok := asBool(o["validated"]); ok && !v && str(o["reason"]) == "NO_PLAYER_VALIDATION_REQUIRED" {
		return &PlayerCheck{Needed: false, Raw: copyRaw(raw)}
	}
	pid := str(o["player_id"])
	if pid == "" {
		pid = askedPlayerID
	}
	return &PlayerCheck{Needed: true, PlayerID: pid, PlayerName: str(o["player_name"]), Region: str(o["region"]), ZoneID: str(o["zone_id"]), Raw: copyRaw(raw)}
}

func toCode(raw json.RawMessage) (Code, bool) {
	if s, ok := asString(raw); ok {
		b, _ := json.Marshal(map[string]string{"code": s})
		return Code{Code: s, Raw: b}, true
	}
	o, ok := asObject(raw)
	if !ok {
		return Code{}, false
	}
	c, ok := asString(o["code"])
	if !ok {
		return Code{}, false
	}
	return Code{Code: c, Serial: str(o["serial_number"]), ExpiresAt: timePtr(o["expiry_date"]), Raw: copyRaw(raw)}, true
}

func toCodes(raw json.RawMessage) []Code {
	out := []Code{}
	arr, ok := asArray(raw)
	if !ok {
		return out
	}
	for _, item := range arr {
		if c, ok := toCode(item); ok {
			out = append(out, c)
		}
	}
	return out
}

func toUnit(raw json.RawMessage, o object) Unit {
	status := str(o["status"])
	if status == "" {
		status = string(StatusPending)
	}
	return Unit{
		N: int(intOr(o["id"], 0)), Status: OrderStatus(status), PlayerID: str(o["player_id"]), PlayerName: str(o["player_name"]),
		Amount: moneyFromJSON(o["amount"]), CreatedAt: timeOf(o["created_at"]), FinishedAt: timePtr(o["completed_at"]),
		Codes: toCodes(o["voucher_codes"]), Raw: copyRaw(raw),
	}
}

// looksLikeOrder: an object with an order_id string and a status string.
func looksLikeOrder(raw json.RawMessage) (object, bool) {
	o, ok := asObject(raw)
	if !ok {
		return nil, false
	}
	if _, ok := asString(o["order_id"]); !ok {
		return nil, false
	}
	if _, ok := asString(o["status"]); !ok {
		return nil, false
	}
	return o, true
}

func toOrder(raw json.RawMessage, o object) *Order {
	status := str(o["status"])
	if status == "" {
		status = string(StatusPending)
	}
	currency := str(o["currency"])
	if currency == "" {
		currency = "USD"
	}
	ord := &Order{
		ID: str(o["order_id"]), Status: OrderStatus(status), IsFinished: status != string(StatusPending),
		PlayerID: str(o["player_id"]), PlayerName: str(o["player_name"]), PackName: str(o["subcategory_name"]),
		Quantity: int(intOr(o["quantity"], 1)), Charged: moneyFromJSON(o["charged_amount"]), Currency: currency,
		CreatedAt: timeOf(o["created_at"]), FinishedAt: timePtr(o["completed_at"]),
		Codes: toCodes(o["vouchers"]), Units: []Unit{}, Raw: copyRaw(raw),
	}
	if s, ok := asObject(o["sub_transaction_summary"]); ok {
		ord.Summary = &OrderSummary{
			Total: int(intOr(s["total"], 0)), Completed: int(intOr(s["completed"], 0)),
			Pending: int(intOr(s["pending"], 0)), Refunded: int(intOr(s["refunded"], 0)),
		}
	}
	if arr, ok := asArray(o["sub_transactions"]); ok {
		for _, item := range arr {
			if uo, ok := asObject(item); ok {
				ord.Units = append(ord.Units, toUnit(item, uo))
			}
		}
	}
	return ord
}

// fingerprint changes when the order's status, units or codes change (drives OnUpdate).
func (o *Order) fingerprint() string {
	var b strings.Builder
	b.WriteString(string(o.Status))
	b.WriteByte('|')
	if s := o.Summary; s != nil {
		b.WriteString(strconv.Itoa(s.Total) + "/" + strconv.Itoa(s.Completed) + "/" + strconv.Itoa(s.Pending) + "/" + strconv.Itoa(s.Refunded))
	} else {
		b.WriteByte('-')
	}
	b.WriteByte('|')
	for i, u := range o.Units {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(string(u.Status))
	}
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(len(o.Codes)))
	return b.String()
}
