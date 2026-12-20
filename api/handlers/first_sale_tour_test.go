package handlers

import (
	"testing"

	"aumkeeper/internal/repository"
)

// #1177: the tour tells an owner where they are, and stays out of the way of
// a business that has been running for a while.
func TestFirstSaleTourView(t *testing.T) {
	cases := []struct {
		name    string
		in      repository.FirstSaleTour
		nilView bool
		state   string
		done    int
		next    int
	}{
		{"older business that never used it", repository.FirstSaleTour{HasProduct: true, HasSale: true}, true, "", 0, 0},
		{"new business, nothing yet", repository.FirstSaleTour{NewBusiness: true}, false, "active", 0, 0},
		{"product added", repository.FirstSaleTour{NewBusiness: true, HasProduct: true}, false, "active", 1, 1},
		{"sale rung, not yet looked at", repository.FirstSaleTour{NewBusiness: true, HasProduct: true, HasSale: true}, false, "active", 2, 2},
		{"all three", repository.FirstSaleTour{NewBusiness: true, HasProduct: true, HasSale: true, ReportSeen: true}, false, "done", 3, 0},
		{"skipped keeps its place", repository.FirstSaleTour{Started: true, Skipped: true, HasProduct: true}, false, "skipped", 1, 1},
		{"replayed older business shows", repository.FirstSaleTour{Started: true}, false, "active", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := firstSaleTourView(c.in)
			if c.nilView {
				if v != nil {
					t.Fatalf("view = %+v, want none", v)
				}
				return
			}
			if v == nil {
				t.Fatal("no view")
			}
			if v.State != c.state || v.Done != c.done || v.Next != c.next || v.Active != (c.state == "active") {
				t.Errorf("state=%q done=%d next=%d active=%v, want %q %d %d", v.State, v.Done, v.Next, v.Active, c.state, c.done, c.next)
			}
		})
	}
}
