package handlers

import (
	"testing"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// The first-run guide ticks itself off from real records, links the
// rating step straight to the finished task, then lands on the scorecard.
func TestFirstRunGuide(t *testing.T) {
	view := func(c repository.DashboardCounts) render.DashboardView {
		v := render.DashboardView{CanManage: true}
		fillDashboard(&v, services.Overview{Counts: c})
		return v
	}

	v := view(repository.DashboardCounts{})
	if !v.ShowFirstRun || v.FirstRunDone != 0 || len(v.FirstRun) != 3 || v.FirstRun[0].Href != "/addstaff" {
		t.Fatalf("new workspace %+v", v.FirstRun)
	}
	if !v.FirstSaleShow || v.FirstSaleHref != "/addproduct?next=order" {
		t.Errorf("new shop should start with its first product, got %q", v.FirstSaleHref)
	}

	v = view(repository.DashboardCounts{Staff: 1, AssignedTasks: 1})
	if v.FirstRunDone != 2 || v.FirstRunPercent != 66 || v.FirstRun[2].Href != "/tasks" {
		t.Errorf("task not finished yet %+v", v.FirstRun[2])
	}

	v = view(repository.DashboardCounts{Staff: 1, AssignedTasks: 1, TaskToRate: 7, TaskToRateStaff: 3})
	if got := v.FirstRun[2].Href; got != "/performance/tasks/7/review?next=%2Fperformance%2Fstaff%2F3" {
		t.Errorf("rate link %q", got)
	}

	v = view(repository.DashboardCounts{Staff: 1, AssignedTasks: 1, Reviews: 1})
	if v.ShowFirstRun || v.FirstRunDone != 3 {
		t.Errorf("all done should hide the guide: %+v", v)
	}

	v = view(repository.DashboardCounts{FirstRunDismissed: true})
	if v.ShowFirstRun {
		t.Error("dismissed guide should stay hidden")
	}

	member := render.DashboardView{}
	fillDashboard(&member, services.Overview{})
	if member.ShowFirstRun || member.FirstRun != nil {
		t.Error("members don't get the owner's guide")
	}
}
