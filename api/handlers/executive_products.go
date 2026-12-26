package handlers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

const (
	productReportPath    = "/executive/products"
	productReportPerPage = 100
)

// Products serves GET /executive/products (#1653): every product sold in a
// date range with units, sales, cost, gross profit and margin, as a page or,
// with format=csv, a download. Owners and admins only; it only reads.
func (h *ExecutiveHandler) Products(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	// The same people, and the same refusal, as the executive report.
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can see reports.", http.StatusForbidden)
		return
	}
	data := &render.RenderData{Title: "Products report", Description: "What sells and what earns", Page: "executive"}
	view := &data.ProductReport
	if h.Reports == nil {
		view.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.OK(w, "executive_products", data)
		return
	}

	q := r.URL.Query()
	from, to := h.Reports.MonthToDate(r.Context())
	if q.Get("from") != "" || q.Get("to") != "" {
		f, err1 := time.Parse(time.DateOnly, q.Get("from"))
		t, err2 := time.Parse(time.DateOnly, q.Get("to"))
		if err1 != nil || err2 != nil {
			view.Error = "Enter dates such as 2026-12-01."
		} else {
			from, to = f, t
		}
	}
	order := q.Get("sort")
	switch order {
	case domain.ProductSortUnits, domain.ProductSortProfit, domain.ProductSortMargin:
	default:
		order = domain.ProductSortSales
	}
	channel := q.Get("channel")
	if channel != domain.OrderChannelCounter && channel != domain.OrderChannelOnlinePickup {
		channel = ""
	}
	view.From, view.To = from.Format(time.DateOnly), to.Format(time.DateOnly)
	view.Label = from.Format("Jan 2, 2006") + " – " + to.Format("Jan 2, 2006")
	view.Sort, view.Channel = order, channel

	// link is this page for the same dates with another sort, channel or page.
	link := func(order, channel string, page int) string {
		v := url.Values{"from": {view.From}, "to": {view.To}, "sort": {order}}
		if channel != "" {
			v.Set("channel", channel)
		}
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		return productReportPath + "?" + v.Encode()
	}
	view.Presets = rangePresets(productReportPath, h.Reports.Today(r.Context()), from, to)
	for i := range view.Presets {
		view.Presets[i].URL += "&sort=" + order
		if channel != "" {
			view.Presets[i].URL += "&channel=" + channel
		}
	}
	for _, o := range []struct{ key, label string }{
		{domain.ProductSortSales, "Sales"}, {domain.ProductSortUnits, "Units"},
		{domain.ProductSortProfit, "Profit"}, {domain.ProductSortMargin, "Margin"},
	} {
		view.Sorts = append(view.Sorts, render.ReportPreset{Label: o.label, URL: link(o.key, channel, 1), Active: o.key == order})
	}
	for _, c := range []struct{ key, label string }{
		{"", "All sales"}, {domain.OrderChannelCounter, "Counter"}, {domain.OrderChannelOnlinePickup, "Online"},
	} {
		view.Channels = append(view.Channels, render.ReportPreset{Label: c.label, URL: link(order, c.key, 1), Active: c.key == channel})
	}

	var report domain.ProductReport
	if view.Error == "" {
		var err error
		report, err = h.Reports.ProductReport(r.Context(), workspaceID(r), from, to, channel, order)
		switch {
		case errors.Is(err, services.ErrReportRange):
			view.Error = "Choose a start date on or before the end date, at most a year apart."
		case err != nil:
			log.Println("❌ Products report error:", err)
			view.Unavailable = true
		}
	}

	if q.Get("format") == "csv" {
		switch {
		case view.Error != "":
			http.Error(w, view.Error, http.StatusBadRequest)
		case view.Unavailable:
			http.Error(w, "The report could not be downloaded. Please try again.", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="products-%s-to-%s.csv"`, view.From, view.To))
			if err := writeProductReport(csv.NewWriter(w), report, businessCurrency(r).Code); err != nil {
				log.Println("❌ Products report write error:", err)
			}
		}
		return
	}

	if view.Error == "" && !view.Unavailable {
		pages := max(1, (len(report.Rows)+productReportPerPage-1)/productReportPerPage)
		page, _ := strconv.Atoi(q.Get("page"))
		page = min(max(page, 1), pages)
		start := (page - 1) * productReportPerPage
		for _, p := range report.Rows[start:min(start+productReportPerPage, len(report.Rows))] {
			view.Rows = append(view.Rows, productReportRow(p))
		}
		view.Count, view.Page, view.Pages = len(report.Rows), page, pages
		view.Products, view.MissingUnlisted = report.Products(), report.MissingCostUnlisted
		if page > 1 {
			view.PrevURL = link(order, channel, page-1)
		}
		if page < pages {
			view.NextURL = link(order, channel, page+1)
		}
		view.Total = productReportRow(report.Total)
		view.MissingProducts, view.MissingSales = report.MissingCostProducts, report.MissingCostSales
		view.MissingAmount = float64(report.MissingCostSalesCents) / 100
		view.CSVURL = link(order, channel, 1) + "&format=csv"
	}

	status := http.StatusOK
	if view.Error != "" {
		status = http.StatusBadRequest
	}
	data.Account = accountFor(r)
	h.Renderer.RenderStatus(w, status, "executive_products", data)
}

func productReportRow(p domain.ProductReportRow) render.ProductReportRow {
	row := render.ProductReportRow{
		Name: p.Name, SKU: p.SKU, Units: p.Units,
		Sales: float64(p.SalesCents) / 100, CostKnown: p.CostKnown, MadeToOrder: p.MadeToOrder,
	}
	if p.ProductID > 0 {
		row.URL = "/products/" + strconv.Itoa(p.ProductID)
	} else if p.Name == "" {
		row.Name = "Sales with no products listed"
	}
	if profit, ok := p.Profit(); ok {
		row.Cost, row.Profit = float64(p.CostCents)/100, float64(profit)/100
		row.Margin, row.HasMargin = p.Margin()
	}
	return row
}

// writeProductReport writes one row per product in the order given, then the
// totals. Cost, profit and margin are left empty when the cost isn't known.
// A dish's cost is the owner's estimate (#1158), so its Note says so and that
// its margin is incomplete, or missing with no estimate. The last column
// names the currency of the row's amounts. There is no byte-order mark, as in
// the other CSV downloads.
func writeProductReport(cw *csv.Writer, report domain.ProductReport, code string) error {
	row := func(name, sku string, p domain.ProductReportRow) []string {
		cost, profit, margin, note := "", "", "", "cost missing"
		if p.MadeToOrder {
			note = "made to order: no cost estimate, margin missing"
		}
		if v, ok := p.Profit(); ok {
			cost, profit, note = csvMoney(p.CostCents), csvMoney(v), ""
			if p.MadeToOrder {
				note = "made to order: cost is your estimate, margin incomplete"
			}
		}
		if m, ok := p.Margin(); ok {
			margin = m
		}
		return []string{name, sku, strconv.Itoa(p.Units), csvMoney(p.SalesCents), cost, profit, margin, note, code}
	}
	cw.Write([]string{"Product", "SKU", "Units sold", "Sales", "Cost", "Gross profit", "Margin (%)", "Note", "Currency"})
	for _, p := range report.Rows {
		cw.Write(row(csvSafe(productReportRow(p).Name), csvSafe(p.SKU), p))
	}
	if len(report.Rows) > 0 {
		cw.Write(nil)
		total := row("Total", "", report.Total)
		if report.Total.MadeToOrder {
			if report.Total.CostKnown {
				total[7] = "includes your cost estimates for dishes, margin incomplete"
			} else {
				total[7] = "cost missing; includes dishes"
			}
		}
		cw.Write(total)
	}
	cw.Flush()
	return cw.Error()
}
