package handlers

import (
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// WithResults adds the before-and-after page.
func (h *RoutinesHandler) WithResults(s *services.ResultsService) *RoutinesHandler {
	h.Results = s
	return h
}

func (h *RoutinesHandler) results(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	data := &render.RenderData{Title: "Before and after", Description: "What changed since your routines started", Page: "routines", Account: accountFor(r)}
	v := &data.Results
	if h.Results == nil {
		v.Unavailable = true
		h.Renderer.OK(w, "routine_results", data)
		return
	}
	res, err := h.Results.Compare(r.Context(), acct)
	if err != nil {
		log.Println("❌ routine results:", err)
		v.Unavailable = true
		h.Renderer.OK(w, "routine_results", data)
		return
	}
	const day = "Jan 2, 2006"
	b := res.Before
	v.Before = b.From.Format(day) + " to " + b.To.Format(day)
	if !res.Started.IsZero() {
		v.Started, v.Ready = res.Started.Format(day), res.Ready.Format(day)
	}
	if res.After != nil {
		v.After, v.AfterDays = res.After.From.Format(day)+" to "+res.After.To.Format(day), res.After.Days
	}
	v.Rows = resultRows(b, res.After)
	v.Records = resultRecords(b)
	v.NewSales, v.RanBefore = newToSales(b), ranBefore(b)
	v.Old = !res.Started.IsZero() && res.Ready.AddDate(1, 0, 0).Before(h.Service.Now(r.Context()))
	h.Renderer.OK(w, "routine_results", data)
}

// enoughDays is how many of the days need records before a figure means
// something: one missed day a week.
func enoughDays(have, of int) bool { return of > 0 && have*7 >= of*6 }

// resultRecords says how complete the four weeks before are, because a
// comparison is worth no more than its baseline.
func resultRecords(b domain.ResultPeriod) []render.ResultRecord {
	return []render.ResultRecord{
		{Name: "Sales", OK: enoughDays(b.SalesDays, b.Days), Have: fmt.Sprintf("Recorded on %d of %d days", b.SalesDays, b.Days), Need: "Ring up every sale in AumKeeper"},
		{Name: "Costs", OK: b.GrossProfitKnown && b.SalesDays > 0, Have: yesNo(b.GrossProfitKnown && b.SalesDays > 0, costsHave(b), yesNo(b.SalesDays == 0, "No sales to check yet", "Some items sold have no cost")), Need: "Add what you pay for each product"},
		{Name: "Hours worked", OK: hoursWhy(b) == "", Have: fmt.Sprintf("Someone clocked in on %d of %d days", b.ClockDays, b.Days) + yesNo(b.LongShifts > 0, fmt.Sprintf(". Shifts over 16 hours: %d", b.LongShifts), ""), Need: "Everyone clocks in and out, and a forgotten clock-out is corrected"},
		{Name: "Waste", OK: wasteWhy(b) == "", Have: yesNo(b.WasteDays > 0, fmt.Sprintf("Recorded on %d of %d days", b.WasteDays, b.Days)+yesNo(b.WasteUnknown > 0, ", some of it without a cost", ""), "Nothing recorded"), Need: "Record what is thrown out, damaged or lost, every day"},
	}
}

// costsHave describes costs that are all recorded. A dish made to order
// has the owner's own estimate as its cost, not what it cost to make, so
// its margin is incomplete (#1158; founder rule, 25 Dec 2026).
func costsHave(p domain.ResultPeriod) string {
	if p.EstimatedFoodCost != 0 {
		return "Every item sold has a cost, but dishes use your own cost estimates, so gross profit is incomplete"
	}
	return "Every item sold has a cost"
}

// estimatedNote qualifies a gross profit that rests on the owner's
// estimates for dishes made to order (#1158).
const estimatedNote = "Incomplete: includes your own cost estimates for dishes, not what they cost to make"

// hoursWhy says why the clocked hours can't be used, or "".
func hoursWhy(p domain.ResultPeriod) string {
	switch {
	case !enoughDays(p.ClockDays, p.Days) || p.StaffHours <= 0:
		return fmt.Sprintf("Clocked in on only %d of %d days", p.ClockDays, p.Days)
	case p.LongShifts > 0:
		return "A shift runs over 16 hours. Correct the clock-out first"
	}
	return ""
}

// wasteWhy says why the waste can't be used, or "". Twice a week is the
// least that looks like a habit.
func wasteWhy(p domain.ResultPeriod) string {
	switch {
	case p.WasteDays == 0:
		return "Nothing recorded, which rarely means nothing was wasted"
	case p.WasteDays*7 < p.Days*2:
		return fmt.Sprintf("Recorded on only %d of %d days", p.WasteDays, p.Days)
	case p.WasteUnknown > 0:
		return "Some of it has no cost"
	}
	return ""
}

// newToSales reports that the business began ringing up sales here less
// than four weeks before the baseline, or during it. More sales on record
// can then be more ringing up, not more selling.
func newToSales(b domain.ResultPeriod) bool {
	return b.FirstSale != nil && b.FirstSale.After(b.From.AddDate(0, 0, -28))
}

// ranBefore reports that routines already ran in the weeks before, as they
// do when a set is removed and prepared again. Those weeks are no "before".
func ranBefore(b domain.ResultPeriod) bool { return b.Rounds > 0 }

func yesNo(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}

// resultRows puts both sides next to each other, a day at a time, so four
// weeks and one week can be compared. A figure that would mislead is left
// out and says why. up is +1 when more is better, -1 when less is, and 0
// when the page should not judge.
func resultRows(b domain.ResultPeriod, a *domain.ResultPeriod) []render.ResultRow {
	dollars := func(v float64) string { return render.USD(v) }
	percent := func(v float64) string { return fmt.Sprintf("%d%%", int(v)) } // rounded down: 100% means all
	plain := func(v float64) string { return fmt.Sprintf("%.1f", v) }
	type get func(p domain.ResultPeriod) (float64, string) // the figure, or why there is none
	row := func(name, about string, up int, show func(float64) string, g get) render.ResultRow {
		out := render.ResultRow{Name: name, About: about}
		before, why := g(b)
		out.Before = show(before)
		if why != "" {
			out.Before, out.WhyBefore = "", why
		}
		if a == nil {
			return out
		}
		after, whyAfter := g(*a)
		out.After = show(after)
		if whyAfter != "" {
			out.After, out.WhyAfter = "", whyAfter
		}
		if why != "" || whyAfter != "" {
			return out
		}
		diff := after - before
		if show(before) == show(after) || up != 0 && math.Abs(diff) < math.Abs(before)/50 { // under 2% is noise
			out.Change = "About the same"
			return out
		}
		word := "more"
		if diff < 0 {
			word = "less"
		}
		out.Change = show(math.Abs(diff)) + " " + word
		if strings.HasSuffix(out.Before, "%") {
			out.Change = fmt.Sprintf("%d points %s", int(math.Abs(float64(int(after)-int(before)))), word)
		}
		if up != 0 && !ranBefore(b) {
			out.Better, out.Worse = diff*float64(up) > 0, diff*float64(up) < 0
		}
		return out
	}
	sales := func(p domain.ResultPeriod) string {
		if !enoughDays(p.SalesDays, p.Days) {
			return fmt.Sprintf("Sales on only %d of %d days", p.SalesDays, p.Days)
		}
		return ""
	}
	judge := 1
	if newToSales(b) {
		judge = 0
	}
	rows := []render.ResultRow{
		row("Sales", "a day, without tax", judge, dollars, func(p domain.ResultPeriod) (float64, string) { return p.PerDay(p.Sales), sales(p) }),
		row("Gross profit", "a day: sales less what the goods cost", judge, dollars, func(p domain.ResultPeriod) (float64, string) {
			if why := sales(p); why != "" {
				return 0, why
			}
			if !p.GrossProfitKnown {
				return 0, "Some items sold have no cost"
			}
			return p.PerDay(p.GrossProfit), ""
		}),
		row("Waste", "a day, at cost", 0, dollars, func(p domain.ResultPeriod) (float64, string) {
			if why := wasteWhy(p); why != "" {
				return 0, why
			}
			return p.PerDay(float64(p.WasteCents) / 100), ""
		}),
		row("Sales for each hour worked", "sales divided by hours clocked", judge, dollars, func(p domain.ResultPeriod) (float64, string) {
			if why := sales(p); why != "" {
				return 0, why
			}
			if why := hoursWhy(p); why != "" {
				return 0, why
			}
			return p.Sales / p.StaffHours, ""
		}),
		row("Hours worked", "a day, everyone together", 0, plain, func(p domain.ResultPeriod) (float64, string) {
			if why := hoursWhy(p); why != "" {
				return 0, why
			}
			return p.PerDay(p.StaffHours), ""
		}),
		row("Required checks done on time", "those a rule or safety asks for", 0, percent, func(p domain.ResultPeriod) (float64, string) {
			if p.Required == 0 {
				return 0, "Not recorded in AumKeeper"
			}
			return 100 * float64(p.OnTime) / float64(p.Required), ""
		}),
		row("Repairs asked for and finished", "found on a round", 0, percent, func(p domain.ResultPeriod) (float64, string) {
			if p.Repairs == 0 {
				return 0, "None asked for on a round"
			}
			return 100 * float64(p.RepairsDone) / float64(p.Repairs), ""
		}),
	}
	// A gross profit built on the owner's estimates for dishes is shown as
	// incomplete and never called better or worse (#1158).
	for i := range rows {
		if rows[i].Name != "Gross profit" {
			continue
		}
		shown := rows[i].WhyBefore == "" && b.EstimatedFoodCost != 0
		judged := b.EstimatedFoodCost != 0
		if a != nil {
			shown = shown || rows[i].WhyAfter == "" && a.EstimatedFoodCost != 0
			judged = judged || a.EstimatedFoodCost != 0
		}
		if shown {
			rows[i].Note = estimatedNote
		}
		if judged {
			rows[i].Better, rows[i].Worse = false, false
		}
	}
	// A share says little without the number behind it: 100% can be one check.
	for i := range rows {
		counts := func(p domain.ResultPeriod) (int, int) { return p.OnTime, p.Required }
		switch rows[i].Name {
		case "Repairs asked for and finished":
			counts = func(p domain.ResultPeriod) (int, int) { return p.RepairsDone, p.Repairs }
		case "Required checks done on time":
		default:
			continue
		}
		with := func(text string, p domain.ResultPeriod) string {
			if text == "" {
				return ""
			}
			n, of := counts(p)
			return fmt.Sprintf("%s (%d of %d)", text, n, of)
		}
		rows[i].Before = with(rows[i].Before, b)
		if a != nil {
			rows[i].After = with(rows[i].After, *a)
		}
	}
	return rows
}
