package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

func TestDailyReportWithoutDB(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewDailyReportHandler(render.NewRenderer(loadTemplates(t), false), nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, handlers.DailyReportPath, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "report is unavailable") {
		t.Errorf("status %d; should explain the report is unavailable", rec.Code)
	}
}

func TestDailyReportRefusesWrites(t *testing.T) {
	rec := httptest.NewRecorder()
	handlers.NewDailyReportHandler(render.NewRenderer(loadTemplates(t), false), nil).
		ServeHTTP(rec, httptest.NewRequest(http.MethodPost, handlers.DailyReportPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST status %d, want 405", rec.Code)
	}
}

type fixedDailyReport domain.DailyReport

func (f fixedDailyReport) Today(context.Context, int) (domain.DailyReport, error) {
	return domain.DailyReport(f), nil
}

func TestDailyReportPageShowsExceptions(t *testing.T) {
	day := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	rep := domain.DailyReport{
		Day: day, Yesterday: day.AddDate(0, 0, -1),
		SalesToday: 250, SalesYesterday: 200, OrdersToday: 9, OrdersYesterday: 8,
		CounterSales: 180, OnlineSales: 70, CollectedToday: 240,
		GrossProfit: 90, GrossProfitKnown: true, ExpensesToday: 30,
		InventoryCost: 1234.5, StockedProducts: 40, OutOfStock: 1, AtReorder: 3,
		StaffHours: 12.25, ClockedIn: 2, TasksDue: 4,
		OpenCounterOrders: 1, PickupsWaiting: 2, PickupsReady: 1, PendingDecisions: 1,
		Exceptions: []domain.OperatingException{
			{Kind: domain.ExceptionStockout, Severity: domain.SeverityHigh, Title: "Milk 1 gal", Detail: "Out of stock · 21 sold in the last 14 days", Action: "Order more", Link: "/purchasing"},
			{Kind: domain.ExceptionExcess, Severity: domain.SeverityLow, Title: "Paper plates", Detail: "Slow mover", Action: "Review stock", Link: "/products/7"},
		},
	}
	rec := httptest.NewRecorder()
	handlers.NewDailyReportHandler(render.NewRenderer(loadTemplates(t), false), fixedDailyReport(rep)).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, handlers.DailyReportPath, nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{"Friday, Dec 18, 2026", "$250.00", "$90.00", "$30.00", "$60.00", "$1,234.50",
		"Milk 1 gal", "Order more", `href="/purchasing"`, "Paper plates", `href="/products/7"`, "12.3"} {
		if !strings.Contains(body, want) {
			t.Errorf("daily report missing %q", want)
		}
	}
	if strings.Contains(body, "Nothing needs you today") {
		t.Error("shows the empty state although two exceptions need attention")
	}

	rec = httptest.NewRecorder()
	handlers.NewDailyReportHandler(render.NewRenderer(loadTemplates(t), false), fixedDailyReport(domain.DailyReport{Day: day})).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, handlers.DailyReportPath, nil))
	if !strings.Contains(rec.Body.String(), "Nothing needs you today") {
		t.Error("a quiet day should say nothing needs the owner")
	}
}
