package handlers

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/render"
)

// marginResult is the calculator's view (render.MarginView).
type marginResult = render.MarginView

func calculateMargin(cost, price, units string) marginResult {
	d := marginResult{Cost: cost, Price: price, Units: units}
	c, e1 := strconv.ParseFloat(cost, 64)
	p, e2 := strconv.ParseFloat(price, 64)
	q, e3 := strconv.ParseFloat(units, 64)
	if e1 != nil || e2 != nil || e3 != nil || math.IsNaN(c) || math.IsNaN(p) || math.IsNaN(q) || c < 0 || p <= 0 || q < 0 || c > 1e9 || p > 1e9 || q > 1e9 || math.Trunc(q) != q {
		d.Error = "Enter a nonnegative cost, positive price and whole number of units (each at most one billion)."
		return d
	}
	d.UnitPrice = p
	d.Profit = p - c
	d.Margin = d.Profit / p * 100
	d.HasMarkup = c > 0
	if d.HasMarkup {
		d.Markup = d.Profit / c * 100
	}
	d.Revenue = p * q
	d.Total = d.Profit * q
	if math.IsInf(d.Margin, 0) || math.IsInf(d.Markup, 0) {
		d.Error = "Enter a price and cost within a reasonable range."
		return d
	}
	d.Ready = true
	return d
}

// applyTarget solves for the lowest price that reaches the target gross
// margin (price = cost / (1 - target)), rounded up to the cent so the
// realized margin is never below the target. It runs only on a valid
// calculation; an empty target leaves the result unchanged.
func applyTarget(d *marginResult, target string) {
	target = strings.TrimSpace(target)
	d.Target = target
	if target == "" || !d.Ready {
		return
	}
	fail := func(msg string) { d.Error, d.Ready, d.HasTarget = msg, false, false }
	t, err := strconv.ParseFloat(target, 64)
	if err != nil || math.IsNaN(t) || t < 0 || t >= 100 {
		fail("Enter a target gross margin from 0 up to 100 (not including 100), or leave it empty.")
		return
	}
	c, _ := strconv.ParseFloat(d.Cost, 64)
	q, _ := strconv.ParseFloat(d.Units, 64)
	if c <= 0 {
		fail("Enter a unit cost above zero to find a price for a target margin.")
		return
	}
	minPrice := math.Ceil(c/(1-t/100)*100-1e-6) / 100
	if minPrice > 1e9 || math.IsInf(minPrice, 0) {
		fail("Enter a target margin and cost within a reasonable range.")
		return
	}
	profit := minPrice - c
	d.HasTarget = true
	d.TargetMargin = t
	d.MinPrice = minPrice
	d.MinProfit = profit
	d.MinMargin = profit / minPrice * 100
	d.MinMarkup = profit / c * 100
	d.MinTotal = profit * q
	revenue := math.Round(minPrice * q)
	if revenue <= planMaxAmount {
		d.CanHandoff = true
		d.HandoffMargin = int(math.Round(t))
		d.HandoffRevenue = int64(revenue)
	}
}

// ProfitMarginHandler serves the free profit margin calculator
// (GET and POST /tools/profit-margin-calculator) on the shared site layout.
type ProfitMarginHandler struct{ Renderer *render.Renderer }

func NewProfitMarginHandler(r *render.Renderer) *ProfitMarginHandler {
	return &ProfitMarginHandler{Renderer: r}
}

func (h *ProfitMarginHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d := calculateMargin("6", "10", "100")
	status := http.StatusOK
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		d = calculateMargin(r.PostForm.Get("cost"), r.PostForm.Get("price"), r.PostForm.Get("units"))
		d.Submitted = true
		applyTarget(&d, r.PostForm.Get("target"))
		if d.Error != "" {
			status = http.StatusBadRequest
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	h.Renderer.RenderStatus(w, status, "profit_margin", &render.RenderData{
		Title: "Free Retail Profit Margin Calculator | AumKeeper", Page: "tool-profit-margin", Margin: &d,
	})
}
