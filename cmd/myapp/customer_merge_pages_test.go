package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// The duplicate review and merge pages render, and a blocked merge offers
// no merge button (#437).
func TestCustomerMergePages(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	ana := render.MergeCustomerCard{ID: 1, Name: "Ana Lee", Email: "ana@example.test", Orders: 2, Sales: "$65.00", Balance: "$0.00", PriceLevel: "retail", Status: "active", Since: "Jan 2, 2026"}
	guest := render.MergeCustomerCard{ID: 2, Name: "Ana Lee", Phone: "555-0100", Orders: 1, Sales: "$12.50", Balance: "$10.00", PriceLevel: "retail", Status: "active", Since: "Dec 1, 2026"}

	rec := httptest.NewRecorder()
	r.OK(rec, "customer_duplicates", &render.RenderData{Title: "Possible duplicate customers", Page: "customers",
		CustomerMerge: render.CustomerMergeView{Pairs: []render.DuplicatePairRow{{A: ana, B: guest, Reasons: "same name, same phone number"}}}})
	page := rec.Body.String()
	for _, want := range []string{"Why: same name, same phone number", "/customers/merge?keep=1&amp;drop=2", "/customers/merge?keep=2&amp;drop=1"} {
		if !strings.Contains(page, want) {
			t.Errorf("duplicates page missing %q", want)
		}
	}

	rec = httptest.NewRecorder()
	r.OK(rec, "customer_merge", &render.RenderData{Title: "Merge customers", Page: "customers",
		CustomerMerge: render.CustomerMergeView{Keep: ana, Drop: guest, Version: "v1", CanMerge: true, SwapLink: "/customers/merge?keep=2&drop=1"}})
	page = rec.Body.String()
	for _, want := range []string{`name="version" value="v1"`, `name="confirm" value="yes" required`, "Merge customers", "$10.00"} {
		if !strings.Contains(page, want) {
			t.Errorf("merge page missing %q", want)
		}
	}

	rec = httptest.NewRecorder()
	r.OK(rec, "customer_merge", &render.RenderData{Title: "Merge customers", Page: "customers",
		CustomerMerge: render.CustomerMergeView{Keep: ana, Drop: guest, Blockers: []string{"They have different price levels."}}})
	page = rec.Body.String()
	if !strings.Contains(page, "Can't merge yet") || strings.Contains(page, `action="/customers/merge"`) {
		t.Error("a blocked merge still offers the merge form")
	}
}
