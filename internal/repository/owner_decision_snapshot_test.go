package repository

import (
	"aumkeeper/internal/currency"
	"strings"
	"testing"
	"time"
)

func TestOwnerRecommendations(t *testing.T) {
	today := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	business := DashboardBusiness{OverdueCount: 2, Overdue: 75, Restock: 3}
	counts := DashboardCounts{OverdueTasks: 4}
	profit := ProfitSnapshot{RevenueCents: 1000, KnownCostCents: 2000}
	got := ownerRecommendations(7, currency.For("USD"), today, business, counts, profit, 0)
	if len(got) != 4 || got[0].WorkspaceID != 7 || !strings.Contains(got[0].Summary, "$75.00") || !strings.Contains(got[2].Summary, "$10.00") {
		t.Fatalf("recommendations: %+v", got)
	}
	profit.MissingOrders = 1
	business.Overdue = 70
	changed := ownerRecommendations(7, currency.For("USD"), today, business, counts, profit, 0)
	if changed[0].ID == got[0].ID || changed[2].Kind != "cost-coverage" {
		t.Fatalf("changed recommendations: %+v", changed)
	}
}
