package handlers

import (
	"testing"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// #940: the getting-started steps are the path to a paying business and
// tick only when the record exists; the card hides once all are done.
func TestGettingStartedTicksFromRecords(t *testing.T) {
	labels := []string{"Set your business time zone", "Add a product", "Make your first sale", "Publish your online store"}
	cases := []struct {
		name    string
		setUp   bool
		counts  repository.DashboardCounts
		done    []bool
		allDone bool
	}{
		{"new business", false, repository.DashboardCounts{}, []bool{false, false, false, false}, false},
		{"time zone only", true, repository.DashboardCounts{}, []bool{true, false, false, false}, false},
		{"customers and staff do not count", false, repository.DashboardCounts{Customers: 3, Staff: 2, Members: 2}, []bool{false, false, false, false}, false},
		{"product and sale", true, repository.DashboardCounts{Products: 1, Orders: 1}, []bool{true, true, true, false}, false},
		{"everything", true, repository.DashboardCounts{Products: 1, Orders: 1, HasPublishedStore: true}, []bool{true, true, true, true}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := render.DashboardView{CanManage: true, BusinessSetUp: c.setUp}
			fillDashboard(&v, services.Overview{Counts: c.counts})
			if len(v.Setup) != len(labels) {
				t.Fatalf("%d steps, want %d", len(v.Setup), len(labels))
			}
			n := 0
			for i, s := range v.Setup {
				if s.Label != labels[i] || s.Done != c.done[i] {
					t.Errorf("step %d = %q done=%v, want %q done=%v", i, s.Label, s.Done, labels[i], c.done[i])
				}
				if s.Done {
					n++
				}
			}
			if v.SetupDone != n || (v.SetupDone == len(v.Setup)) != c.allDone {
				t.Errorf("SetupDone=%d of %d, allDone want %v", v.SetupDone, len(v.Setup), c.allDone)
			}
		})
	}
}
