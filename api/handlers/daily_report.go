package handlers

import (
	"context"
	"log"
	"math"
	"net/http"
	"strconv"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// DailyReportPath is the owner's daily report (#1100).
const DailyReportPath = "/executive/today"

// DailyReportReader reads today's report for a workspace.
type DailyReportReader interface {
	Today(ctx context.Context, workspaceID int) (domain.DailyReport, error)
}

// DailyReportHandler serves GET /executive/today: one page with today's
// sales, profit, expenses, stock, staff and open orders, and the
// exceptions that need a person. It only reads; every suggested action is
// a link to the page where an owner or staff member does it.
type DailyReportHandler struct {
	Renderer *render.Renderer
	Reports  DailyReportReader // nil when no database is configured
}

func NewDailyReportHandler(r *render.Renderer, reports DailyReportReader) *DailyReportHandler {
	return &DailyReportHandler{Renderer: r, Reports: reports}
}

func (h *DailyReportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	// Sales, profit, expenses and stock value: the same money the
	// executive report keeps to owners and admins (#547).
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can see the daily report.", http.StatusForbidden)
		return
	}
	data := &render.RenderData{Title: "Today", Description: "Today's business report", Page: "daily-report"}
	v := &data.DailyReport
	if h.Reports == nil {
		v.Unavailable = true
	} else if rep, err := h.Reports.Today(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ Daily report error:", err)
		v.Unavailable = true
	} else {
		fillDailyReport(v, rep)
	}
	data.Account = accountFor(r)
	h.Renderer.OK(w, "daily_report", data)
}

func fillDailyReport(v *render.DailyReportView, r domain.DailyReport) {
	v.Label = r.Day.Format("Monday, Jan 2, 2006")
	v.SalesToday, v.SalesYesterday = r.SalesToday, r.SalesYesterday
	v.OrdersToday, v.OrdersYesterday = r.OrdersToday, r.OrdersYesterday
	v.Change, v.HasChange = r.Change()
	v.CounterSales, v.OnlineSales, v.Collected = r.CounterSales, r.OnlineSales, r.CollectedToday
	v.GrossProfit, v.GrossProfitKnown, v.MissingSalesCosts = r.GrossProfit, r.GrossProfitKnown, r.MissingSalesCosts
	v.Expenses = r.ExpensesToday
	v.EstimatedNet, v.NetKnown = r.EstimatedNet()
	v.InventoryCost, v.StockedProducts, v.ProductsCostUnset = r.InventoryCost, r.StockedProducts, r.ProductsCostUnset
	v.OutOfStock, v.AtReorder = r.OutOfStock, r.AtReorder
	v.StaffHours = strconv.FormatFloat(math.Round(r.StaffHours*10)/10, 'f', 1, 64)
	v.ClockedIn, v.TasksDue = r.ClockedIn, r.TasksDue
	v.OpenCounterOrders, v.PickupsWaiting, v.PickupsReady = r.OpenCounterOrders, r.PickupsWaiting, r.PickupsReady
	v.PendingDecisions = r.PendingDecisions
	for _, e := range r.Exceptions {
		v.Exceptions = append(v.Exceptions, render.DailyExceptionView{
			Severity: e.Severity, Kind: e.Kind, Title: e.Title, Detail: e.Detail, Action: e.Action, Link: e.Link,
		})
		if e.Severity == domain.SeverityHigh {
			v.HighCount++
		}
	}
}
