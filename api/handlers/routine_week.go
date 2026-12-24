package handlers

import (
	"encoding/csv"
	"fmt"
	"log"
	"net/http"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

func (h *RoutinesHandler) week(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	data := &render.RenderData{Title: "Your week", Description: "What got better, what it cost and what is not solved", Page: "routines", Account: accountFor(r)}
	v := &data.Week
	if h.Results == nil {
		v.Unavailable = true
		h.Renderer.OK(w, "routine_week", data)
		return
	}
	res, err := h.Results.Week(r.Context(), acct)
	if err != nil {
		log.Println("❌ routine week:", err)
		v.Unavailable = true
		h.Renderer.OK(w, "routine_week", data)
		return
	}
	const day = "Jan 2"
	span := func(p domain.ResultPeriod) string { return p.From.Format(day) + " to " + p.To.Format(day+", 2006") }
	v.Started, v.Compare, v.Period = !res.Started.IsZero(), res.Compare, span(res.Week)
	if v.Compare {
		v.Before, v.NewSales = span(res.Before), newToSales(res.Before)
		v.RanBefore = ranBefore(res.Before)
		for _, row := range resultRows(res.Before, &res.Week) {
			switch {
			case row.Name == "Hours worked": // a cost, below
			case row.Better:
				v.Better = append(v.Better, row)
			case row.Worse:
				v.Worse = append(v.Worse, row)
			default:
				v.Other = append(v.Other, row)
			}
		}
		v.Costs = weekCosts(res.Before, res.Week, res.LaborBefore, res.LaborNow)
	} else {
		// One week alone: the figures stand in the first column.
		v.Other = resultRows(res.Week, nil)
	}
	for _, x := range res.Problems.Repairs {
		v.Repairs = append(v.Repairs, render.WeekProblem{Title: x.Title, Critical: x.Critical, Detail: "Asked for on " + h.Service.InZone(r.Context(), x.Since).Format(day)})
	}
	v.RepairCount = res.Problems.RepairCount
	times := func(list []domain.TitleCount) (out []render.WeekProblem) {
		for _, x := range list {
			out = append(out, render.WeekProblem{Title: x.Title, Detail: fmt.Sprintf("%d %s", x.Count, yesNo(x.Count == 1, "time", "times"))})
		}
		return out
	}
	v.Missed, v.OutOfRange = times(res.Problems.Missed), times(res.Problems.OutOfRange)
	v.Overdue, v.Reports = times(res.Problems.Overdue), times(res.Problems.Reports)
	h.Renderer.OK(w, "routine_week", data)
}

// weekCosts says what the week took: more hours, and what they cost.
func weekCosts(b, a domain.ResultPeriod, before, now domain.LaborCost) []render.ResultRow {
	hours, pay := render.ResultRow{Name: "Hours worked", About: "in a week, everyone together"}, render.ResultRow{Name: "Pay for those hours", About: "in a week, at today's wages, before overtime and payroll taxes"}
	if x, y := hoursWhy(b), hoursWhy(a); x != "" || y != "" {
		x, y = yesNo(x == "", "On record", x), yesNo(y == "", "On record", y)
		hours.WhyBefore, hours.WhyAfter, pay.WhyBefore, pay.WhyAfter = x, y, x, y
		return []render.ResultRow{hours, pay}
	}
	change := func(d float64, text string) string { return text + yesNo(d > 0, " more", " less") + " a week" }
	was, is := b.PerDay(b.StaffHours)*7, a.PerDay(a.StaffHours)*7
	hours.Before, hours.After = fmt.Sprintf("%.1f", was), fmt.Sprintf("%.1f", is)
	if hours.Before != hours.After {
		hours.Change = change(is-was, fmt.Sprintf("%.1f hours", max(is-was, was-is)))
	}
	if !before.Known || !now.Known {
		why := "Someone who worked has no hourly wage on the staff list"
		pay.WhyBefore, pay.WhyAfter = why, why
		return []render.ResultRow{hours, pay}
	}
	was, is = b.PerDay(float64(before.Cents)/100)*7, a.PerDay(float64(now.Cents)/100)*7
	pay.Before, pay.After = render.USD(was), render.USD(is)
	if pay.Before != pay.After {
		pay.Change = change(is-was, render.USD(max(is-was, was-is)))
	}
	return []render.ResultRow{hours, pay}
}

// exportOwn downloads the routines the business wrote itself, in the form
// the import reads, so another store can start from them. Those from the
// library stay out: each store prepares its own, for its own place.
func (h *RoutinesHandler) exportOwn(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	rows, err := h.Service.OwnCSV(r.Context(), acct)
	if err != nil {
		log.Println("❌ own routines:", err)
		http.Error(w, "The file can't be made right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="our-routines.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	cw := csv.NewWriter(w)
	for _, rec := range rows {
		for i := range rec {
			rec[i] = csvSafe(rec[i])
		}
		_ = cw.Write(rec)
	}
	cw.Flush()
}
