package handlers

import (
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// #1192 WP05: the receipt rings only at the moment a counter sale has been
// committed and paid, never on a repeat submit, a refund or void, an online
// order, an unpaid sale or a later visit.
func TestJustSold(t *testing.T) {
	now := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	sale := domain.Order{Channel: domain.OrderChannelCounter, CreatedAt: now.Add(-5 * time.Second)}
	if !justSold(sale, "paid", false, false, now) {
		t.Fatal("a sale paid seconds ago should ring")
	}
	online := sale
	online.Channel = domain.OrderChannelOnlinePickup
	late := sale
	late.CreatedAt = now.Add(-justSoldWindow)
	future := sale
	future.CreatedAt = now.Add(time.Minute)
	reversed := sale
	reversed.Reversals = []domain.SaleReversal{{}}
	for name, c := range map[string]struct {
		o              domain.Order
		state          string
		again, reverse bool
	}{
		"repeat submit": {sale, "paid", true, false},
		"refund view":   {sale, "paid", false, true},
		"partly paid":   {sale, "partial", false, false},
		"unpaid":        {sale, "unpaid", false, false},
		"online order":  {online, "paid", false, false},
		"later visit":   {late, "paid", false, false},
		"clock skew":    {future, "paid", false, false},
		"reversed sale": {reversed, "paid", false, false},
		"no timestamp":  {domain.Order{Channel: domain.OrderChannelCounter}, "paid", false, false},
	} {
		if justSold(c.o, c.state, c.again, c.reverse, now) {
			t.Errorf("%s: rang", name)
		}
	}
}
