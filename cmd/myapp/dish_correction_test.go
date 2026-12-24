package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Correcting a made-to-order dish the way the receipt says leaves its
// estimated food cost counted once, and one that was cooked keeps it.
func TestDishCorrectionCountsFoodOnce(t *testing.T) {
	ctx := context.Background()
	pool := isolatedPool(t, ctx, largeCatalogDB(t), "dish_correction")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	reports, ok := repository.NewDashboardRepository(repository.New(pool)).(interface {
		Profit(ctx context.Context, ws int, from, to time.Time) (repository.ProfitSnapshot, error)
	})
	if !ok {
		t.Fatal("no profit report")
	}
	const dishBox, stockBox = "This food wasn’t made", "Put returned items back in stock"
	run := func(name, items string, dishes []string, tick bool) (first, last repository.ProfitSnapshot) {
		shop := newWarnShop(t, ctx, pool, app, name)
		for _, sku := range dishes {
			if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = false, stock_quantity = 0 WHERE id = $1`, shop.ids[sku]); err != nil {
				t.Fatal(err)
			}
		}
		profit := func() repository.ProfitSnapshot {
			p, err := reports.Profit(ctx, shop.ws, time.Now().AddDate(0, 0, -5), time.Now().AddDate(0, 0, 5))
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		key := shop.key()
		shop.sell(shop.owner, key, "charge", basket{items: items, method: "cash"})
		order := shop.order(key)
		// No longer today's, so it can only be refunded.
		if _, err := pool.Exec(ctx, `UPDATE orders SET order_date = order_date - 1 WHERE id = $1`, order); err != nil {
			t.Fatal(err)
		}
		first = profit()
		at := "/orders/" + order + "/receipt"
		page := shop.owner.page(at + "?again=tender")
		mixed := len(dishes) < len(items)
		switch {
		case mixed && !strings.Contains(page, "with the box under each item ticked"):
			t.Errorf("%s: the warning doesn't say to tick both boxes", name)
		case !mixed && !strings.Contains(page, "with “"+dishBox):
			t.Errorf("%s: the warning doesn't name the dish's box", name)
		}
		if strings.Count(page, "> "+dishBox) != len(dishes) || strings.Contains(page, "> "+stockBox) != mixed {
			t.Errorf("%s: a dish should have its own box and stocked items theirs", name)
		}
		shop.giveBack(shop.owner, at, order, "refund", items, tick)
		want := ": made</li>"
		if tick {
			want = ": not made</li>"
		}
		if after := shop.owner.page(at); strings.Count(after, want) != len(dishes) {
			t.Errorf("%s: the receipt doesn't say %q for each dish", name, want)
		}
		if tick {
			shop.sell(shop.owner, shop.key(), "charge", basket{items: items, method: "card"})
		}
		return first, profit()
	}
	for _, c := range []struct {
		name, items string
		dishes      []string
	}{{"dish", "a", []string{"a"}}, {"mixed", "ab", []string{"a"}}} {
		first, last := run(c.name, c.items, c.dishes, true)
		if first.EstimatedCostCents == 0 || last.RevenueCents != first.RevenueCents ||
			last.KnownCostCents != first.KnownCostCents || last.EstimatedCostCents != first.EstimatedCostCents {
			t.Errorf("%s: corrected %+v, want the sums of one sale %+v", c.name, last, first)
		}
	}
	// Refunded after it was cooked: the money goes back, the food is gone.
	first, last := run("cooked", "a", []string{"a"}, false)
	if last.RevenueCents != 0 || last.EstimatedCostCents != first.EstimatedCostCents {
		t.Errorf("cooked and refunded: %+v, want no revenue and the food cost of %+v", last, first)
	}
}
