package shop2topup

import (
	"bytes"
	"encoding/json"
	"math/big"
	"regexp"
	"strings"
)

// Money is a six-decimal USD amount kept as text, for example "0.950000".
//
// Never convert it to float64: floats lose cents. Store it as text or NUMERIC(18,6) and
// compute with integer micro-units or a decimal library.
type Money string

// String returns the amount as sent by the API.
func (m Money) String() string { return string(m) }

var (
	decimalRe         = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	unsignedDecimalRe = regexp.MustCompile(`^\d+(\.\d+)?$`)
)

// isDecimalString reports whether s is a plain unsigned decimal such as "0.950000" or "12".
func isDecimalString(s string) bool { return unsignedDecimalRe.MatchString(s) }

// padMoney pads a decimal string to six decimals without ever rounding it.
func padMoney(s string) Money {
	dot := strings.IndexByte(s, '.')
	if dot == -1 {
		return Money(s + ".000000")
	}
	decimals := len(s) - dot - 1
	if decimals >= 6 {
		return Money(s)
	}
	return Money(s + strings.Repeat("0", 6-decimals))
}

// moneyFromJSON turns a server value into Money ("" when it is absent, null or not a number).
//   - a decimal string is kept as sent (padded to six decimals, never rounded);
//   - a JSON number (the pack list and discount_applied send numbers) is formatted to six
//     decimals from its exact text, without passing through float64.
func moneyFromJSON(raw json.RawMessage) Money {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return ""
	}
	if t[0] == '"' {
		var s string
		if err := json.Unmarshal(t, &s); err != nil {
			return ""
		}
		return moneyFromString(s)
	}
	return moneyFromNumberText(string(t))
}

func moneyFromString(s string) Money {
	s = strings.TrimSpace(s)
	if !decimalRe.MatchString(s) {
		return ""
	}
	return padMoney(s)
}

func moneyFromNumberText(text string) Money {
	r, ok := new(big.Rat).SetString(text)
	if !ok {
		return ""
	}
	return Money(r.FloatString(6))
}

// moneyFromAny formats a value decoded with UseNumber (json.Number or string).
func moneyFromAny(v any) Money {
	switch x := v.(type) {
	case string:
		return moneyFromString(x)
	case json.Number:
		return moneyFromNumberText(x.String())
	}
	return ""
}
