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
		Orders:  2, Sales: 40, AverageOrder: 20, Invoiced: 30, Outstanding: 30, Overdue: 30, OverdueCount: 1,
		Days:      []render.DayBar{{Label: "Dec 1"}, {Label: "Dec 2", Amount: 30, Pct: 100}},
		AxisStart: "Dec 1", AxisEnd: "Dec 2",
		TopProducts: []render.RankRow{{Name: "Rice", Quantity: 3, Amount: 30, Pct: 100}},
		LowStock:    []render.LowStockRow{{Name: "Rice", SKU: "RICE", Unit: "bag", Stock: 14, Reorder: 15}},
		StaffHours:  "10.0", ActiveStaff: 1,
	}})
	body := rec.Body.String()
	for _, want := range []string{"Dec 1, 2026 – Dec 6, 2026", `class="on"`, "$40.00", "avg $20.00", "1 invoice<", "height:100%", "Rice", "× 3", "14 bag", "10.0", `value="2026-12-01"`} {
		if !strings.Contains(body, want) {
			t.Errorf("executive page missing %q", want)
		}
	}
}
