package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestDashboardTrend(t *testing.T) {
	for _, c := range []struct {
		now, before float64
		want        string
		up, down    bool
	}{
		{120, 100, "▲ 20% vs last Tuesday", true, false},
		{50, 100, "▼ 50% vs last Tuesday", false, true},
		{100, 100, "Same as last Tuesday", false, false},
		{100, 0, "", false, false}, // nothing to compare with
	} {
		got := trend(c.now, c.before, "last Tuesday")
		if got.Text != c.want || got.Up != c.up || got.Down != c.down {
			t.Errorf("trend(%v, %v) = %+v, want %q", c.now, c.before, got, c.want)
		}
	}
}

func TestRelativeDay(t *testing.T) {
	loc := time.FixedZone("CST", -6*3600)
	now := time.Date(2026, 12, 8, 23, 30, 0, 0, loc) // late evening, already the 9th in UTC
	date := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		d    time.Time
		want string
	}{
		{date(2026, 12, 8), "Today"},
		{date(2026, 12, 7), "Yesterday"},
		{date(2026, 11, 30), "Nov 30"},
		{date(2025, 12, 30), "Dec 30, 2025"},
	} {
		if got := relativeDay(c.d, now); got != c.want {
			t.Errorf("relativeDay(%s) = %q, want %q", c.d.Format("2006-01-02"), got, c.want)
		}
	}
}

func TestDashboardWords(t *testing.T) {
	if got := initials("jane  van doe"); got != "JV" {
		t.Errorf("initials = %q", got)
	}
	if got := initials("Élodie"); got != "É" {
		t.Errorf("initials = %q", got)
	}
	if got := initials("  "); got != "?" {
		t.Errorf("initials of blank = %q", got)
	}
	if plural(1, "order") != "1 order" || plural(3, "order") != "3 orders" {
		t.Error("plural")
	}
	for h, want := range map[int]string{3: "Good evening", 9: "Good morning", 14: "Good afternoon", 20: "Good evening"} {
		if got := greeting(time.Date(2026, 1, 1, h, 0, 0, 0, time.UTC)); got != want {
			t.Errorf("greeting at %d:00 = %q", h, got)
		}
	}
}

func TestDashboardActionPriorityAndProfitCoverage(t *testing.T) {
	o := services.Overview{
		Now: time.Now(), Money: true,
		Counts:   repository.DashboardCounts{OverdueTasks: 1},
		Business: repository.DashboardBusiness{OverdueCount: 1, OpenOrders: 1, Restock: 1},
		Profit:   &repository.ProfitSnapshot{TotalOrders: 3, MissingOrders: 1},
	}
	var v render.DashboardView
	fillDashboard(&v, o)
	if len(v.Attention) != 5 {
		t.Fatalf("expected five alerts, got %d", len(v.Attention))
	}
	if v.Attention[0].Href != "/invoices" || v.Attention[1].Href != "/tasks" {
		t.Fatal("overdue items must precede routine fulfillment and restocking")
	}
	if v.GrossProfit != "Unavailable" || v.ProfitNote != "2 of 3 fulfilled orders have captured costs. 1 missing; profit cannot be calculated." {
		t.Fatalf("unexpected profit display: %q, %q", v.GrossProfit, v.ProfitNote)
	}
	o.Money = false
	v = render.DashboardView{}
	fillDashboard(&v, o)
	if len(v.Attention) != 1 || v.Attention[0].Href != "/tasks" || v.GrossProfit != "" {
		t.Fatal("financial alerts must not appear without money access")
	}
}

func TestDashboardFirstSaleAction(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name     string
		manage   bool
		counts   repository.DashboardCounts
		wantShow bool
		wantHref string
	}{
		{"no products yet goes through the product form", true, repository.DashboardCounts{}, true, "/addproduct?next=order"},
		{"products but no orders goes to the sale", true, repository.DashboardCounts{Products: 2}, true, "/addorder"},
		{"a workspace with an order does not repeat it", true, repository.DashboardCounts{Products: 2, Orders: 1}, false, ""},
		{"staff without manage rights see no first sale", false, repository.DashboardCounts{}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var v render.DashboardView
			v.CanManage = c.manage
			fillDashboard(&v, services.Overview{Now: now, Counts: c.counts})
			if v.FirstSaleShow != c.wantShow || v.FirstSaleHref != c.wantHref {
				t.Fatalf("FirstSaleShow=%v href=%q, want %v %q", v.FirstSaleShow, v.FirstSaleHref, c.wantShow, c.wantHref)
			}
		})
	}
}

func TestDashboardRendersFirstSaleCard(t *testing.T) {
	r := featureRenderer(t)
	for _, tc := range []struct {
		name string
		show bool
		href string
		want bool
	}{
		{"card shown with product link", true, "/addproduct?next=order", true},
		{"card hidden", false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.OK(rec, "dashboard", &render.RenderData{Dashboard: render.DashboardView{
				CanManage: true, FirstSaleShow: tc.show, FirstSaleHref: tc.href,
				FirstSaleLabel: "Add your first product", FirstSaleHint: "Add one thing you sell, with its price and how many you have. Then you go straight to your first sale.",
			}})
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			body := rec.Body.String()
			if got := strings.Contains(body, `aria-labelledby="first-sale"`); got != tc.want {
				t.Fatalf("first-sale card present = %v, want %v", got, tc.want)
			}
			if tc.want && !strings.Contains(body, `href="/addproduct?next=order"`) {
				t.Fatal("first-sale card does not link to the product form")
			}
		})
	}
}

func TestDashboardKeepsDecisionHistoryCollapsed(t *testing.T) {
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "dashboard", &render.RenderData{Dashboard: render.DashboardView{
		CanManage: true,
		PendingDecisions: []render.DashboardDecision{
			{ID: "pending-1", Title: "Restock the shelf", Status: "pending"},
		},
		DecisionHistory: []render.DashboardDecision{
			{ID: "history-1", Title: "Review the drawer", Status: "approved"},
		},
	}})
	body := rec.Body.String()
	sales := strings.Index(body, `id="sales-today"`)
	decisions := strings.Index(body, `id="decision-center"`)
	history := strings.Index(body, `<details class="decision-history">`)
	if sales < 0 || decisions <= sales || history <= decisions {
		t.Fatal("sales should appear before the owner decisions and collapsed history")
	}
	if !strings.Contains(body, `action="/owner-decisions/pending-1"`) ||
		strings.Contains(body, `action="/owner-decisions/history-1"`) {
		t.Fatal("only pending decisions should have decision controls")
	}
}
