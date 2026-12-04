//go:build go1.23

package shop2topup

import (
	"context"
	"iter"
)

// All is ListAll for range-over-func (Go 1.23+). The error, if any, comes last with a nil order.
//
//	for o, err := range c.Orders.All(ctx, nil) {
//		if err != nil { return err }
//		...
//	}
func (s *OrdersService) All(ctx context.Context, p *ListParams) iter.Seq2[*Order, error] {
	return func(yield func(*Order, error) bool) {
		it := s.ListAll(ctx, p)
		for it.Next() {
			if !yield(it.Order(), nil) {
				return
			}
		}
		if err := it.Err(); err != nil {
			yield(nil, err)
		}
	}
}
