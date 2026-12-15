package handlers

import (
	"testing"

	"aumkeeper/internal/domain"
)

func TestSalesRowsProfit(t *testing.T) {
	sold := domain.ProductSales{Days: 30, Units: 10, Orders: 1, Revenue: 50, RevenueCents: 3000, CostCents: 1200, ProfitCents: 1800}

	rows := salesRows([]domain.ProductSales{sold}, true)
	if len(rows) != 1 || !rows[0].HasProfit || rows[0].Profit != 18 || rows[0].Margin != 60 || !rows[0].HasMargin || rows[0].ProfitUnknown {
		t.Fatalf("owner row: %+v", rows)
	}

	// A line with no recorded cost: unknown, never a guess.
	missing := sold
	missing.MissingCost = 1
	rows = salesRows([]domain.ProductSales{missing}, true)
	if len(rows) != 1 || rows[0].HasProfit || !rows[0].ProfitUnknown || rows[0].Profit != 0 {
		t.Fatalf("missing cost row: %+v", rows)
	}

	// Everything returned: zero profit, and no margin to divide by.
	none := domain.ProductSales{Days: 90, Units: 4, Orders: 1, Revenue: 20, RevenueCents: 0, CostCents: 0}
	if rows = salesRows([]domain.ProductSales{none}, true); len(rows) != 1 || rows[0].HasProfit || rows[0].ProfitUnknown {
		t.Fatalf("nothing left row: %+v", rows)
	}

	// A loss shows as a negative profit.
	loss := domain.ProductSales{Days: 30, RevenueCents: 500, CostCents: 800, ProfitCents: -300}
	if rows = salesRows([]domain.ProductSales{loss}, true); !rows[0].HasProfit || rows[0].Profit != -3 || rows[0].Margin != -60 {
		t.Fatalf("loss row: %+v", rows)
	}

	// A member sees the sales but no profit, margin or missing-cost notice.
	for _, s := range []domain.ProductSales{sold, missing, loss} {
		rows = salesRows([]domain.ProductSales{s}, false)
		if len(rows) != 1 || rows[0].Profit != 0 || rows[0].Margin != 0 || rows[0].HasProfit || rows[0].HasMargin || rows[0].ProfitUnknown {
			t.Fatalf("member row leaks cost: %+v", rows)
		}
	}
}
