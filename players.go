package shop2topup

import (
	"context"
	"encoding/json"
	"net/http"
)

// PlayersService is c.Players.
type PlayersService struct {
	c   *core
	err error
}

// CheckParams is the input of Players.Check.
type CheckParams struct {
	PackID   int64
	PlayerID string
	// Fields are extra inputs from Catalog.Fields (zone_id, server...), sent at the top level.
	Fields map[string]string
}

// Check checks the player for a pack, to show the player name to the buyer before payment.
// Needed false means this pack needs no check (a success). Refusals are *Error:
// CodePlayerNotFound, CodeRegionMismatch, CodePlayerCheckUnavailable, CodeRateLimitExceeded
// (the daily quota per account and pack)... A Check never creates an order, but its errors carry
// OrderMayExist like any other call (true for a transport error or a 5xx such as
// PLAYER_CHECK_UNAVAILABLE): it says nothing about your orders.
func (s *PlayersService) Check(ctx context.Context, p CheckParams) (*PlayerCheck, error) {
	if s.err != nil {
		return nil, s.err
	}
	payload := map[string]any{}
	for k, v := range p.Fields {
		payload[k] = v
	}
	payload["sub_category_id"] = p.PackID
	payload["player_id"] = p.PlayerID
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	res, raw, err := s.c.do(ctx, request{method: http.MethodPost, path: "/player/validate", body: body})
	if err != nil {
		return nil, err
	}
	o, ok := asObject(res["data"])
	if !ok {
		return nil, s.c.shapeError(raw, "no `data` object")
	}
	return toPlayerCheck(res["data"], o, p.PlayerID), nil
}
