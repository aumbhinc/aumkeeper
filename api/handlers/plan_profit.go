package handlers

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// Limits on what the calculator accepts, so every amount stays exact in
// int64 cents.
const (
	planProfitMaxCents  = 100_000_000_00 // $100 million a month
	planProfitMaxHours  = 100_000        // staff hours a month
	planProfitMaxPlaces = 100            // locations
)

// parseCents reads a dollar amount ("1,234.50", "$80") as whole cents.
func parseCents(s string) (int64, bool) {
	s = strings.NewReplacer(",", "", "$", "", " ", "").Replace(strings.TrimSpace(s))
	if s == "" {
		return 0, true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || v < 0 || v*100 > planProfitMaxCents {
		return 0, false
	}
	return int64(math.Round(v * 100)), true
}

// parseScaled reads a number from 0 to max, multiplied by scale and rounded
// (percent × 100 = basis points; hours × 10 = tenths). Empty is zero.
func parseScaled(s string, scale, max float64) (int64, bool) {
	s = strings.TrimSuffix(strings.TrimSpace(s), "%")
	if s == "" {
		return 0, true
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || v < 0 || v > max {
		return 0, false
	}
	return int64(math.Round(v * scale)), true
}

func centsText(c int64) string { return render.USD(float64(c) / 100) }

func tenthsText(t int64) string {
	if t%10 == 0 {
		return strconv.FormatInt(t/10, 10)
	}
	return fmt.Sprintf("%d.%d", t/10, t%10)
}

// calculatePlanProfit validates the form and fills the view.
func calculatePlanProfit(v render.PlanProfitView) render.PlanProfitView {
	// Set first: the form's wording depends on it, results or not.
	v.EarlyAccess = domain.EarlyAccess
	var in domain.PlanProfitInput
	ok := true
	check := func(good bool) {
		if !good {
			ok = false
		}
	}
	var good bool
	in.SalesCents, good = parseCents(v.Sales)
	check(good)
	in.ProductCostBP, good = parseScaled(v.ProductCost, 100, 100)
	check(good)
	in.LaborTenths, good = parseScaled(v.Hours, 10, planProfitMaxHours)
	check(good)
	in.WageCents, good = parseCents(v.Wage)
	check(good)
	in.OtherCents, good = parseCents(v.Other)
	check(good)
	in.WasteBP, good = parseScaled(v.Waste, 100, 100)
	check(good)
	in.PaidHoursCutTenths, good = parseScaled(v.PaidHoursCut, 10, planProfitMaxHours)
	check(good)
	in.AddedSalesCents, good = parseCents(v.AddedSales)
	check(good)
	if strings.TrimSpace(v.ProductCost) == "" {
		// An empty product cost would read as zero and imply a 100% gross
		// margin, so it must be entered, even as 0.
		v.Error = "Enter your product cost as a share of sales. Enter 0 only if you sell no goods."
		return v
	}
	if !ok {
		v.Error = "Enter amounts of zero or more (up to $100 million), shares from 0 to 100 and hours up to 100,000 a month."
		return v
	}
	loc, err := strconv.Atoi(strings.TrimSpace(v.Locations))
	if strings.TrimSpace(v.Locations) == "" {
		loc, err = 1, nil
	}
	if err != nil || loc < 1 || loc > planProfitMaxPlaces {
		v.Error = "Enter a whole number of locations from 1 to 100."
		return v
	}
	in.Locations = int64(loc)
	in.WastePaidOnly, in.HoursPaidOnly, in.SalesPaidOnly = v.WastePaidOnly, v.HoursPaidOnly, v.SalesPaidOnly
	if in.SalesCents == 0 {
		v.Error = "Enter your monthly sales to compare the plans."
		return v
	}
	if in.PaidHoursCutTenths > in.LaborTenths {
		v.Error = "Paid hours cut can't be more than the paid staff hours you entered."
		return v
	}

	r := domain.CalculatePlanProfit(in)
	b := r.Baseline
	v.Baseline = []render.PlanProfitStat{
		{Label: "Sales", Value: centsText(in.SalesCents)},
		{Label: "Product cost", Value: centsText(b.ProductCostCents)},
		{Label: "Gross profit", Value: centsText(b.GrossProfitCents), Loss: b.GrossProfitCents < 0},
		{Label: "Gross margin", Value: fmt.Sprintf("%d.%02d%%", b.GrossMarginBP/100, b.GrossMarginBP%100)},
		{Label: "Staff and other expenses", Value: centsText(b.ExpensesCents)},
		{Label: "Net profit", Value: centsText(b.NetProfitCents), Loss: b.NetProfitCents < 0},
	}
	im := r.Improvement
	v.HasImprovement = im.TotalCents > 0
	v.Improvement = []render.PlanProfitStat{
		{Label: "Less waste and overstock", Value: centsText(im.WasteCents)},
		{Label: "Paid staff hours cut", Value: centsText(im.LaborCents)},
		{Label: "Gross profit on added sales", Value: centsText(im.AddedGrossCents)},
	}
	v.ImprovementTotal = centsText(im.TotalCents)
	v.HasPaidOnly = im.FreeCents != im.TotalCents
	v.ImprovementFree = centsText(im.FreeCents)
	for _, p := range r.Plans {
		row := render.PlanProfitRowView{
			Name: p.Name, Cost: centsText(p.CostCents), NetChange: centsText(p.NetChangeCents),
			NetProfit: centsText(p.NetProfitCents), ChangeLoss: p.NetChangeCents < 0, NetLoss: p.NetProfitCents < 0,
			BreakEvenHours: "—", BreakEvenSales: "—", BreakEvenHoursOver: p.BreakEvenHoursOverStaff,
		}
		if p.HasBreakEvenHours {
			row.BreakEvenHours = tenthsText(p.BreakEvenHoursTenths) + " hours"
		}
		if p.HasBreakEvenSales {
			row.BreakEvenSales = centsText(p.BreakEvenSalesCents)
		}
		switch {
		case p.ComingSoon:
			// Coming soon has no price anywhere on the site.
			row.Cost, row.NetChange, row.NetProfit = "—", "—", "—"
			row.Note = "Coming soon."
		case p.FreeInEarlyAccess:
			row.Note = "Free during early access, with every feature. AumKeeper will email before any pricing starts."
		case p.CostCents == 0:
			row.Note = "Free forever. No AI assistant."
			if v.EarlyAccess {
				row.Note = "Free forever. On Free after early access: no AI assistant."
			}
			if v.HasPaidOnly {
				row.Note += " Leaves out the gains you marked as needing a paid plan."
			}
		default:
			row.Note = centsText(p.PriceCents) + " a " + string(p.Interval)
			if p.PerLocation {
				row.Note += " per location"
				if loc > 1 {
					row.Note += fmt.Sprintf(", %d locations", loc)
				}
			}
			row.Note += "."
			if p.Key == domain.PlanStandard {
				row.Note += " Includes Aum, the AI assistant."
			}
		}
		v.Plans = append(v.Plans, row)
	}
	v.Ready = true
	return v
}

// PlanProfitHandler serves the free plan profitability calculator
// (GET and POST /tools/plan-profit-calculator, #625).
type PlanProfitHandler struct{ Renderer *render.Renderer }

func NewPlanProfitHandler(r *render.Renderer) *PlanProfitHandler {
	return &PlanProfitHandler{Renderer: r}
}

func (h *PlanProfitHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	v := render.PlanProfitView{Sales: "20000", ProductCost: "60", Hours: "320", Wage: "15.50", Other: "3500", Locations: "1"}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		f := r.PostForm.Get
		v = render.PlanProfitView{Sales: f("sales"), ProductCost: f("product_cost"), Hours: f("hours"), Wage: f("wage"),
			Other: f("other"), Locations: f("locations"), Waste: f("waste"), PaidHoursCut: f("paid_hours_cut"), AddedSales: f("added_sales"),
			WastePaidOnly: f("waste_paid") != "", HoursPaidOnly: f("hours_paid") != "", SalesPaidOnly: f("sales_paid") != ""}
		v.Submitted = true
	}
	v = calculatePlanProfit(v)
	if v.Error != "" && v.Submitted {
		status = http.StatusBadRequest
	}
	w.Header().Set("Cache-Control", "no-store")
	h.Renderer.RenderStatus(w, status, "plan_profit", &render.RenderData{
		Title: "Plan Profitability Calculator | AumKeeper", Page: "tool-plan-profit", PlanProfit: &v,
	})
}
