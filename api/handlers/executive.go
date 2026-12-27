package handlers

import (
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ExecutiveHandler serves the executive report (/executive?from=&to=).
type ExecutiveHandler struct {
	Renderer *render.Renderer
	Reports  *services.ReportService // nil when no database is configured
	// accountantExport shows owners, admins and accountants the CSV
	// downloads for the accountant (#419).
	accountantExport bool
	// targets shows the owner's targets against the real figures (#465).
	targets *services.TargetService
	// taxCategories says whether to link the tax by rate (#1536).
	taxCategories TaxCategoryLister
}

// WithTaxCategories links the tax by rate for a business that has any.
func (h *ExecutiveHandler) WithTaxCategories(l TaxCategoryLister) *ExecutiveHandler {
	h.taxCategories = l
	return h
}

// WithTargets shows targets and their progress on the report.
func (h *ExecutiveHandler) WithTargets(t *services.TargetService) *ExecutiveHandler {
	h.targets = t
	return h
}

func NewExecutiveHandler(r *render.Renderer, svc *services.ReportService) *ExecutiveHandler {
	return &ExecutiveHandler{Renderer: r, Reports: svc}
}

// WithAccountantExport offers the accountant CSV downloads when on is set.
func (h *ExecutiveHandler) WithAccountantExport(on bool) *ExecutiveHandler {
	h.accountantExport = on
	return h
}

func (h *ExecutiveHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	// The report shows sales, gross profit (from costs), collections and
	// who owes what: money that members don't see on the dashboard, the
	// ledger or product costs either (#547). An accountant reads it (#1537). With no account in the context
	// (local mode, no database) there is nothing to protect.
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanSeeBooks() {
		http.Error(w, "Only an owner or administrator can see reports.", http.StatusForbidden)
		return
	}
	data := &render.RenderData{Title: "Executive", Description: "Business summary", Page: "executive"}
	view := &data.Executive

	if h.Reports == nil {
		view.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.OK(w, "executive", data)
		return
	}

	from, to := h.Reports.MonthToDate(r.Context())
	q := r.URL.Query()
	if q.Get("from") != "" || q.Get("to") != "" {
		f, err1 := time.Parse(time.DateOnly, q.Get("from"))
		t, err2 := time.Parse(time.DateOnly, q.Get("to"))
		if err1 != nil || err2 != nil {
			view.Error = "Enter dates such as 2026-12-01."
		} else {
			from, to = f, t
		}
	}
	view.From, view.To = from.Format(time.DateOnly), to.Format(time.DateOnly)
	view.Presets = rangePresets("/executive", h.Reports.Today(r.Context()), from, to)

	if view.Error == "" {
		summary, err := h.Reports.Executive(r.Context(), workspaceID(r), from, to)
		switch {
		case errors.Is(err, services.ErrReportRange):
			view.Error = "Choose a start date on or before the end date, at most a year apart."
		case err != nil:
			log.Println("❌ Executive report error:", err)
			view.Unavailable = true
		default:
			money := currency.For("")
			if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
				money = currency.For(acct.Workspace.Currency)
			}
			fillExecutive(view, summary, money.Format)
			if waste, err := h.Reports.Waste(r.Context(), workspaceID(r), from, to); err != nil {
				log.Println("❌ Executive waste:", err)
			} else {
				fillWaste(view, waste)
			}
			h.taxOnBooks(r, view, from, to)
			if acct, ok := AccountFrom(r.Context()); ok && h.targets != nil && acct.CanManageTeam() {
				if progress, err := h.targets.Progress(r.Context(), workspaceID(r)); err != nil {
					log.Println("❌ Executive targets:", err)
				} else {
					view.Targets = targetRows(progress)
					if len(view.Targets) > 5 {
						view.Targets = view.Targets[:5]
					}
				}
			}
			if acct, ok := AccountFrom(r.Context()); ok && h.accountantExport && acct.CanSeeBooks() {
				view.AccountantExport = true
			}
			if h.taxCategories != nil {
				categories, err := h.taxCategories(r.Context(), workspaceID(r))
				if err != nil {
					log.Println("❌ Executive tax categories:", err)
				}
				view.TaxByRate = len(categories) > 0
			}
		}
	}

	status := http.StatusOK
	if view.Error != "" {
		status = http.StatusBadRequest
	}
	data.Account = accountFor(r)
	h.Renderer.RenderStatus(w, status, "executive", data)
}

// taxOnBooks adds tax on sales and purchases for a business that claims tax
// back, or has in this period (#1538).
func (h *ExecutiveHandler) taxOnBooks(r *http.Request, view *render.ExecutiveView, from, to time.Time) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil {
		return
	}
	t, err := h.Reports.TaxOnBooks(r.Context(), acct.Workspace.ID, from, to)
	if err != nil {
		log.Println("❌ Executive tax on books:", err)
		return
	}
	if acct.Workspace.PurchaseTax != domain.PurchaseTaxRecoverable && t.RecoverableCents == 0 {
		return
	}
	money := currency.For(acct.Workspace.Currency).Cents
	net := t.NetCents()
	view.TaxOnBooks = &render.TaxOnBooksView{Collected: money(t.CollectedCents), Recoverable: money(t.RecoverableCents),
		Net: money(max(net, -net)), Claimable: net < 0}
	if t.OtherCents != 0 {
		view.TaxOnBooks.Other = money(t.OtherCents)
	}
}

// rangePresets are quick date-range links for a report page at path.
func rangePresets(path string, today, from, to time.Time) []render.ReportPreset {
	first := today.AddDate(0, 0, 1-today.Day())
	ranges := []struct {
		label    string
		from, to time.Time
	}{
		{"This month", first, today},
		{"Last month", first.AddDate(0, -1, 0), first.AddDate(0, 0, -1)},
		{"Last 30 days", today.AddDate(0, 0, -29), today},
		{"This year", time.Date(today.Year(), 1, 1, 0, 0, 0, 0, time.UTC), today},
	}
	var out []render.ReportPreset
	for _, p := range ranges {
		out = append(out, render.ReportPreset{
			Label:  p.label,
			URL:    path + "?" + url.Values{"from": {p.from.Format(time.DateOnly)}, "to": {p.to.Format(time.DateOnly)}}.Encode(),
			Active: p.from.Equal(from) && p.to.Equal(to),
		})
	}
	return out
}

func fillExecutive(v *render.ExecutiveView, s domain.ExecutiveSummary, money func(float64) string) {
	v.Label = s.From.Format("Jan 2, 2006") + " – " + s.To.Format("Jan 2, 2006")
	v.Orders, v.Sales = s.Orders, s.Sales
	v.SalesTax, v.GrossProfit, v.GrossProfitKnown = s.SalesTax, s.GrossProfit, s.GrossProfitKnown
	v.EstimatedFoodCost, v.FoodBought, v.UncountedCost = s.EstimatedFoodCost, s.FoodBought, s.UncountedCost
	v.Food = s.EstimatedFoodCost != 0 || s.Food.Any()
	v.FoodInBooks, v.BooksGap = domain.Dollars(s.Food.Posted), s.Food.BooksGap(money)
	v.MissingSalesCosts, v.MissingReturnCosts = s.MissingSalesCosts, s.MissingReturnCosts
	if !s.GrossProfitKnown {
		for _, m := range s.MissingCostProducts {
			row := render.MissingCostRow{Name: m.Name, Lines: m.Lines, CostNow: m.CostNow}
			if m.ProductID > 0 {
				row.URL = "/products/" + strconv.Itoa(m.ProductID) + "#cost"
			}
			v.MissingCost = append(v.MissingCost, row)
		}
		v.MissingCostMore = s.MissingCostMore
	}
	v.Invoiced, v.Collected = s.Invoiced, s.Collected
	v.Outstanding, v.Overdue, v.OverdueCount = s.Outstanding, s.Overdue, s.OverdueCount
	v.StaffHours = strconv.FormatFloat(math.Round(s.StaffHours*10)/10, 'f', 1, 64)
	v.ActiveStaff = s.ActiveStaff

	max := 0.0
	for _, d := range s.DailySales {
		max = math.Max(max, math.Abs(d.Amount))
		v.HasNegativeDays = v.HasNegativeDays || d.Amount < 0
	}
	for _, d := range s.DailySales {
		v.Days = append(v.Days, render.DayBar{Label: d.Day.Format("Jan 2"), Amount: d.Amount, Pct: pct(math.Abs(d.Amount), max)})
	}
	if n := len(v.Days); n > 0 {
		v.AxisStart, v.AxisEnd = v.Days[0].Label, v.Days[n-1].Label
	}
	v.TopProducts = rankRows(s.TopProducts)
	v.TopCustomers = rankRows(s.TopCustomers)
	v.NotCounted = s.NotCounted
	for _, p := range s.LowStock {
		v.LowStock = append(v.LowStock, render.LowStockRow{Name: p.Name, SKU: p.SKU, Unit: p.Unit, Stock: p.StockQuantity, Reorder: p.ReorderLevel})
	}
}

// fillWaste shows damaged, expired or lost stock (#1117). Amounts are
// whole cents from the repository, so the total equals the listed rows.
func fillWaste(v *render.ExecutiveView, w domain.WasteReport) {
	v.WasteShown = true
	v.WasteUnits, v.WasteUnknown = w.Units, w.UnknownLines
	v.WasteCost = float64(w.CostCents) / 100
	for _, l := range w.Lines {
		v.Waste = append(v.Waste, render.WasteRow{
			Name: l.Name, SKU: l.SKU, Unit: l.Unit, Units: l.Units,
			Cost: float64(l.CostCents) / 100, CostKnown: l.CostKnown, Reason: l.Reason,
		})
	}
}

func rankRows(in []domain.RankedAmount) []render.RankRow {
	var out []render.RankRow
	for _, a := range in {
		max := in[0].Amount // sorted by amount, largest first
		out = append(out, render.RankRow{Name: a.Name, Quantity: a.Quantity, Amount: a.Amount, Pct: pct(a.Amount, max)})
	}
	return out
}

func pct(v, max float64) int {
	if max <= 0 {
		return 0
	}
	p := int(math.Round(v / max * 100))
	if v > 0 && p < 2 {
		p = 2 // keep tiny non-zero bars visible
	}
	return p
}
