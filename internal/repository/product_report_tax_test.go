package repository

// #1653 with #1536: the products report counts each line's own net sales
// when the products of one sale are taxed in different ways.

import (
	"fmt"
	"math/rand"
	"testing"

	"aumkeeper/internal/domain"
)

// Every sale mixes the standard rate, another rate, zero-rated and exempt
// products, with line and order discounts, and most come back in parts. What
// the report says each product sold must be what its lines and returns
// themselves recorded, with tax added and with tax inside the price.
func TestProductReportFollowsEachLinesOwnNet(t *testing.T) {
	rnd := rand.New(rand.NewSource(1653))
	for _, inclusive := range []bool{false, true} {
		f := newTaxFixture(t)
		f.set(13, inclusive, "", "")
		reduced := f.category("Reduced", domain.TaxTaxable, 5)
		zero := f.category("Zero-rated", domain.TaxZeroRated, 0)
		exempt := f.category("Exempt", domain.TaxExempt, 0)
		var products []domain.Product
		for i := range 6 {
			p := f.product(fmt.Sprintf("P%d", i), float64(1+rnd.Intn(500000))/100, float64(1+rnd.Intn(3000))/100)
			switch i % 4 {
			case 1:
				p = f.assign(p, reduced)
			case 2:
				p = f.assign(p, zero)
			case 3:
				p = f.assign(p, exempt)
			}
			products = append(products, p)
		}
		for range 40 {
			rnd.Shuffle(len(products), func(i, j int) { products[i], products[j] = products[j], products[i] })
			var items []domain.OrderItem
			for _, p := range products[:2+rnd.Intn(5)] {
				items = append(items, domain.OrderItem{ProductID: p.ID, Quantity: 1 + rnd.Intn(6), LineDiscount: domain.Discount{Percent: float64(rnd.Intn(50))}})
			}
			o := f.sale(domain.Discount{Percent: float64(rnd.Intn(40))}, false, items...)
			left := map[int]int{}
			for _, it := range o.Items {
				left[it.ID] = it.Quantity
			}
			for step, steps := 0, rnd.Intn(4); len(left) > 0 && step < steps; step++ {
				piece := map[int]domain.ReturnItem{}
				for id, n := range left {
					if q := rnd.Intn(n + 1); q > 0 {
						piece[id] = domain.ReturnItem{Quantity: q, Restock: true}
						if left[id] -= q; left[id] == 0 {
							delete(left, id)
						}
					}
				}
				if len(piece) > 0 {
					f.reverse(o, domain.SaleRefund, piece)
				}
			}
		}

		// What the lines and the returns recorded, by product.
		want := map[int]int64{}
		rows, err := f.pool.Query(f.ctx, `
			SELECT product_id, SUM(cents)::bigint FROM (
				SELECT i.product_id, i.net_cents AS cents FROM order_items i JOIN orders o ON o.id = i.order_id
				WHERE o.workspace_id = $1
				UNION ALL
				SELECT i.product_id, -ri.net_cents FROM sale_reversal_items ri JOIN order_items i ON i.id = ri.item_id
				JOIN orders o ON o.id = i.order_id WHERE o.workspace_id = $1
			) x GROUP BY product_id`, f.ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		var total int64
		for rows.Next() {
			var id int
			var cents *int64
			if err := rows.Scan(&id, &cents); err != nil {
				t.Fatal(err)
			}
			if cents == nil {
				t.Fatalf("inclusive %v: product %d has a line or a return without its own net", inclusive, id)
			}
			want[id], total = *cents, total+*cents
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}

		got, err := NewReportRepository(f.repos).ProductReport(f.ctx, f.ws.ID, f.day, f.day, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Rows) != len(want) || len(want) != len(products) {
			t.Fatalf("inclusive %v: report has %d products, the lines %d, the shop %d", inclusive, len(got.Rows), len(want), len(products))
		}
		for _, row := range got.Rows {
			if row.SalesCents != want[row.ProductID] {
				t.Errorf("inclusive %v: %s sold %d in the report, %d on its lines and returns", inclusive, row.Name, row.SalesCents, want[row.ProductID])
			}
		}
		if got.Total.SalesCents != total {
			t.Errorf("inclusive %v: report total %d, lines and returns %d", inclusive, got.Total.SalesCents, total)
		}
		// And the same money as the executive report and the books.
		day := f.day
		exec, err := NewReportRepository(f.repos).Executive(f.ctx, f.ws.ID, day, day, day, day, day.AddDate(0, 0, 1))
		if err != nil {
			t.Fatal(err)
		}
		if domain.Cents(exec.Sales) != total {
			t.Errorf("inclusive %v: executive net sales %d, lines and returns %d", inclusive, domain.Cents(exec.Sales), total)
		}
	}
}
