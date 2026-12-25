package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/render"
)

func TestExecutiveWithoutDB(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewExecutiveHandler(render.NewRenderer(loadTemplates(t), false), nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/executive", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "executive report is unavailable") {
		t.Errorf("status %d; should explain the report is unavailable", rec.Code)
	}
}

func TestExecutiveTemplateRendersData(t *testing.T) {
	rec := httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "executive", &render.RenderData{Executive: render.ExecutiveView{
		From: "2026-12-01", To: "2026-12-06", Label: "Dec 1, 2026 – Dec 6, 2026",
		Presets: []render.ReportPreset{{Label: "This month", URL: "/executive?from=2026-12-01&to=2026-12-06", Active: true}},
		Orders:  2, Sales: 40, Invoiced: 30, Outstanding: 30, Overdue: 30, OverdueCount: 1,
		Days:      []render.DayBar{{Label: "Dec 1"}, {Label: "Dec 2", Amount: 30, Pct: 100}},
		AxisStart: "Dec 1", AxisEnd: "Dec 2",
		TopProducts: []render.RankRow{{Name: "Rice", Quantity: 3, Amount: 30, Pct: 100}},
		LowStock:    []render.LowStockRow{{Name: "Rice", SKU: "RICE", Unit: "bag", Stock: 14, Reorder: 15}},
		StaffHours:  "10.0", ActiveStaff: 1,
	}})
	body := rec.Body.String()
	for _, want := range []string{"Dec 1, 2026 – Dec 6, 2026", `class="on"`, "$40.00", "Net collections", "1 invoice<", "height:100%", "Rice", "3 units", "14 bag", "10.0", `value="2026-12-01"`} {
		if !strings.Contains(body, want) {
			t.Errorf("executive page missing %q", want)
		}
	}
}

// The waste section (#1117): the total, each product, "Unavailable" with
// its reason, and a plain statement that the cost is not in the books.
func TestExecutiveTemplateRendersWaste(t *testing.T) {
	rec := httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "executive", &render.RenderData{Executive: render.ExecutiveView{
		From: "2026-12-01", To: "2026-12-06", Label: "Dec 1, 2026 – Dec 6, 2026", StaffHours: "0.0",
		WasteShown: true, WasteUnits: 9, WasteCost: 15.75, WasteUnknown: 1,
		Waste: []render.WasteRow{
			{Name: "Milk", SKU: "MILK", Unit: "carton", Units: 4, Cost: 15.75, CostKnown: true},
			{Name: "Eggs", Units: 5, Reason: "No cost was entered for this product when the stock was taken out."},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{"Damaged, expired or lost", "$15.75", "4 carton", "Unavailable", "No cost was entered", "1 product has no cost we can show", "not in gross profit or net profit"} {
		if !strings.Contains(body, want) {
			t.Errorf("waste section missing %q", want)
		}
	}

	rec = httptest.NewRecorder()
	render.NewRenderer(loadTemplates(t), false).OK(rec, "executive", &render.RenderData{Executive: render.ExecutiveView{
		From: "2026-12-01", To: "2026-12-06", StaffHours: "0.0", WasteShown: true,
	}})
	if !strings.Contains(rec.Body.String(), "No stock was marked damaged, expired or lost in this period.") {
		t.Error("empty waste section should say nothing was marked damaged")
	}
}

// When gross profit is unavailable, the page names the products missing a
// cost, links each to its cost field, and says a new cost counts toward new
// sales only (#1294).
func TestExecutiveTemplateNamesMissingCosts(t *testing.T) {
	render1 := func(v render.ExecutiveView) string {
		rec := httptest.NewRecorder()
		render.NewRenderer(loadTemplates(t), false).OK(rec, "executive", &render.RenderData{Executive: v})
		return rec.Body.String()
	}
	body := render1(render.ExecutiveView{
		From: "2026-12-01", To: "2026-12-06", Label: "Dec 1, 2026 – Dec 6, 2026", StaffHours: "0.0",
		MissingSalesCosts: 3, MissingCostMore: true,
		MissingCost: []render.MissingCostRow{
			{Name: "Curry", URL: "/products/7#cost", Lines: 2},
			{Name: "Beans", URL: "/products/9#cost", Lines: 1, CostNow: true},
			{Lines: 1},
		},
	})
	for _, want := range []string{`id="missing-costs"`, "Products missing a cost", `<a href="/products/7#cost">Curry</a>`, `<a href="/products/7#cost">Add a cost</a>`, "On file", "Items not in your product list", "Showing the 3 products with the most sales.", "counts toward new sales", "keep the cost they had"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing-cost section missing %q", want)
		}
	}
	if body := render1(render.ExecutiveView{From: "2026-12-01", To: "2026-12-06", StaffHours: "0.0", GrossProfitKnown: true}); strings.Contains(body, `id="missing-costs"`) {
		t.Error("missing-cost section shown while gross profit is known")
	}
}
