package repository

import (
	"context"
	"fmt"
	"math/rand"
	"testing"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// Whatever is bought, sold, returned and restocked, in any order, every cent
// is on the shelf or in the cost of goods, and an empty shelf holds none.
func TestStockValueNeverLosesACent(t *testing.T) {
	for seed := int64(0); seed < 400; seed++ {
		r := rand.New(rand.NewSource(seed))
		s := &stockValue{}
		s.settle()
		var in, out int64 // cents bought; cents in the cost of goods
		type sale struct{ units, cents int64 }
		var sales []sale
		for step := 0; step < 300; step++ {
			switch k := r.Intn(6); {
			case k == 0 || s.qty == 0:
				units := 1 + r.Int63n(400)
				cents := units * (1 + r.Int63n(900))
				if r.Intn(4) == 0 {
					cents = 1 + r.Int63n(5000) // a case price that doesn't divide
				}
				if s.qty > 0 && s.cost == 0 {
					continue // unknown cost: nothing to conserve
				}
				s.receive(units, cents)
				in += cents
			case k == 1 && len(sales) > 0:
				i := r.Intn(len(sales))
				units := 1 + r.Int63n(sales[i].units)
				cents := allocatedCents(sales[i].cents, units, sales[i].units)
				if s.cost == 0 {
					continue
				}
				s.restore(units, cents)
				out -= cents
				if sales[i].units -= units; sales[i].units == 0 {
					sales = append(sales[:i], sales[i+1:]...)
				} else {
					sales[i].cents -= cents
				}
			default:
				units := 1 + r.Int63n(s.qty)
				c := s.take(units)
				if c < 0 {
					t.Fatalf("seed %d step %d: negative cost of goods %d", seed, step, c)
				}
				out += c
				sales = append(sales, sale{units, c})
			}
			// As stored and read back between requests.
			if s.qty == 0 {
				s.carry = 0
			}
			s.settle()
			if s.cost > 0 && s.at(s.qty) != in-out {
				t.Fatalf("seed %d step %d: shelf worth %d cents, books say %d (%+v)", seed, step, s.at(s.qty), in-out, *s)
			}
		}
	}
}

func TestStockValueLargeAmountsDoNotOverflow(t *testing.T) {
	s := &stockValue{}
	s.settle()
	s.receive(10_000_000, 10_000_000*99_999)
	if c := s.take(9_999_999); c != 9_999_999*99_999 {
		t.Fatalf("cost of goods %d", c)
	}
	if c := s.take(1); c != 99_999 || s.at(s.qty) != 0 {
		t.Fatalf("last unit %d, left %d", c, s.at(s.qty))
	}
}

// The four sellouts from the review of #1019, each of which left a cent in
// inventory with nothing on the shelf.
func TestSelloutsFromReviewClearInventory(t *testing.T) {
	type buy struct {
		units int
		cents int64
	}
	for i, c := range []struct {
		name  string
		buys  []buy
		sell  int
		total int64
	}{
		{"200 at 3.00 and 100 at 4.00", []buy{{200, 300}, {100, 400}}, 300, 100000},
		{"100 at 1.00 and 200 at 1.01", []buy{{100, 100}, {200, 101}}, 300, 30200},
		{"200 at 3.00 and 1 at 3.01", []buy{{200, 300}, {1, 301}}, 201, 60301},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newPOFixture(t, fmt.Sprintf("m07-review-%d", i))
			if err := f.orders.SetTaxRate(context.Background(), f.ws.ID, f.actor.ID, 0); err != nil {
				t.Fatal(err)
			}
			inv0, cogs0 := f.ledgerNet(t, f.ws.ID, "1160"), f.ledgerNet(t, f.ws.ID, "5100")
			p := f.poProduct(t, "SELLOUT", 0, 0, 0)
			for j, b := range c.buys {
				f.buyBilled(t, p, fmt.Sprintf("m07-rv%d-%d", i, j), b.units, b.cents)
			}
			f.sellOn(t, f.ws, fmt.Sprintf("m07-review-sale-%d", i), []domain.OrderItem{{ProductID: p.ID, Quantity: c.sell}}, float64(5*c.sell))
			f.wantCleared(t, p, inv0, cogs0, c.total)
		})
	}
}

// Fifteen teas, sell four, put back only three one at a time, sell the 14.
func TestPartialRestockThenSelloutClearsInventory(t *testing.T) {
	f := newPOFixture(t, "m07-three-back")
	ctx := context.Background()
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, f.actor.ID, 0); err != nil {
		t.Fatal(err)
	}
	inv0, cogs0 := f.ledgerNet(t, f.ws.ID, "1160"), f.ledgerNet(t, f.ws.ID, "5100")
	tea := f.poProduct(t, "TEA", 0, 0, 0)
	f.buyBilled(t, tea, "m07-3b-1", 10, 300)
	f.buyBilled(t, tea, "m07-3b-2", 5, 400)
	sale := f.sellOn(t, f.ws, "m07-3b-four", []domain.OrderItem{{ProductID: tea.ID, Quantity: 4}}, 20)
	got, err := f.orders.Get(ctx, f.ws.ID, sale.ID)
	if err != nil || len(got.Items) != 1 {
		t.Fatalf("read sale: %v", err)
	}
	for i := range 3 {
		f.reverse(t, f.ws, sale.ID, "m07-3b-back-"+string(rune('a'+i)), domain.SaleRefund, 20,
			map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}})
	}
	if cost, stock := f.costAndStock(t, tea); cost != "3.3333" || stock != 14 {
		t.Errorf("after the returns: cost %s stock %d, want 3.3333 and 14", cost, stock)
	}
	f.sellOn(t, f.ws, "m07-3b-rest", []domain.OrderItem{{ProductID: tea.ID, Quantity: 14}}, 70)
	f.wantCleared(t, tea, inv0, cogs0, 5000)
}

// A unit sold at $3.00 and returned after the average rose to $5.00 comes
// back at $3.00, as the books post it, and moves the average.
func TestReturnAtAnOlderCostClearsInventory(t *testing.T) {
	f := newPOFixture(t, "m07-old-cost")
	ctx := context.Background()
	if err := f.orders.SetTaxRate(ctx, f.ws.ID, f.actor.ID, 0); err != nil {
		t.Fatal(err)
	}
	inv0, cogs0 := f.ledgerNet(t, f.ws.ID, "1160"), f.ledgerNet(t, f.ws.ID, "5100")
	p := f.poProduct(t, "OLD", 0, 0, 0)
	f.buyBilled(t, p, "m07-oc-1", 1, 300)
	sale := f.sellOn(t, f.ws, "m07-oc-sale", []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}, 5)
	f.buyBilled(t, p, "m07-oc-2", 2, 500)
	got, err := f.orders.Get(ctx, f.ws.ID, sale.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.reverse(t, f.ws, sale.ID, "m07-oc-back", domain.SaleRefund, 20,
		map[int]domain.ReturnItem{got.Items[0].ID: {Quantity: 1, Restock: true}})
	if cost, stock := f.costAndStock(t, p); cost != "4.3333" || stock != 3 {
		t.Errorf("after the return: cost %s stock %d, want 4.3333 and 3", cost, stock)
	}
	f.sellOn(t, f.ws, "m07-oc-rest", []domain.OrderItem{{ProductID: p.ID, Quantity: 3}}, 15)
	f.wantCleared(t, p, inv0, cogs0, 1300)
}

// wantCleared checks that p sold out, inventory is back where it started and
// everything billed is in the cost of goods.
func (f poFixture) wantCleared(t *testing.T, p domain.Product, inv0, cogs0, billed int64) {
	t.Helper()
	if _, stock := f.costAndStock(t, p); stock != 0 {
		t.Fatalf("stock %d, want 0", stock)
	}
	if inv := f.ledgerNet(t, f.ws.ID, "1160") - inv0; inv != 0 {
		t.Errorf("inventory holds %d cents with nothing on the shelf", inv)
	}
	if cogs := f.ledgerNet(t, f.ws.ID, "5100") - cogs0; cogs != billed {
		t.Errorf("cost of goods %d cents, billed %d", cogs, billed)
	}
	f.checkBooksBalance(t, f.ws, "after the sellout")
}

// The history line shows an averaged cost in the business's currency, with
// the digits past the cent it is kept to (#578), and the waste report can
// read the cost back to the cent.
func TestCostTextInTheBusinessCurrency(t *testing.T) {
	usd, npr := currency.For("USD"), currency.For("NPR")
	for _, tc := range []struct {
		cur  currency.Currency
		v    float64
		want string
	}{
		{usd, 3, "$3.00"}, {usd, 3.3333, "$3.3333"}, {usd, 1.096, "$1.096"}, {usd, 1234.5, "$1234.50"},
		{npr, 3.3333, "Rs 3.3333"}, {npr, 123456.789, "Rs 1,23,456.789"}, {npr, 2.5, "Rs 2.50"},
	} {
		if got := costText(tc.cur, tc.v); got != tc.want {
			t.Errorf("costText(%s, %v) = %q, want %q", tc.cur.Code, tc.v, got, tc.want)
		}
	}
	line := fmt.Sprintf("Cost %s → %s from a delivery of 5 (average with 10 on hand)", costText(usd, 3.3333), costText(usd, 3.5))
	if got, ok := domain.CostBeforeChange(line); !ok || got != 333 {
		t.Errorf("waste report reads %q as %d, %v; want 333", line, got, ok)
	}
}
