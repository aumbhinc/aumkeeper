package handlers

import (
	"testing"

	"aumkeeper/internal/repository"
)

func TestDashboardLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, stage, href string
		counts            repository.DashboardCounts
	}{
		{"new founder", "idea", businessPlanURL, repository.DashboardCounts{}},
		{"plan saved", "launch", "/addproduct?next=order", repository.DashboardCounts{HasStartupPlan: true}},
		{"catalog", "selling", "/addorder", repository.DashboardCounts{Products: 1}},
		{"orders to review", "selling", "/orders", repository.DashboardCounts{Orders: 1}},
		{"existing shop", "operations", "/checklists", repository.DashboardCounts{HasSale: true}},
		{"staffed shop", "review", "/executive", repository.DashboardCounts{HasSale: true, HasShifts: true}},
		{"selling online", "growth", "/online-store", repository.DashboardCounts{HasSale: true, HasPublishedStore: true}},
		{"owner override", "validation", businessPlanURL, repository.DashboardCounts{HasSale: true, LifecycleStage: "validation"}},
		{"unknown override", "operations", "/checklists", repository.DashboardCounts{HasSale: true, LifecycleStage: "unsupported"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := dashboardLifecycle(tc.counts).Stage
			if got.Key != tc.stage || got.Href != tc.href {
				t.Errorf("stage = %+v, want %s at %s", got, tc.stage, tc.href)
			}
		})
	}
}
