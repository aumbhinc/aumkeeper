package services

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/repository"
)

func TestOwnerRecommendations(t *testing.T) {
	o := Overview{
		Now:      time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Money:    true,
		Business: repository.DashboardBusiness{OverdueCount: 2, Overdue: 75, Restock: 3},
		Counts:   repository.DashboardCounts{OverdueTasks: 4},
		Profit:   &repository.ProfitSnapshot{RevenueCents: 1000, KnownCostCents: 2000},
	}
	got := ownerRecommendations(7, o)
	if len(got) != 4 || got[0].WorkspaceID != 7 || !strings.Contains(got[0].Summary, "$75.00") || !strings.Contains(got[2].Summary, "$10.00") {
		t.Fatalf("recommendations: %+v", got)
	}
	o.MoneyFailed = true
	got = ownerRecommendations(7, o)
	if len(got) != 1 || got[0].Kind != "workforce-tasks" {
		t.Fatalf("failed money source: %+v", got)
	}
}
