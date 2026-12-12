package handlers

import (
	"math"
	"net/http"
	"strconv"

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
		if d.Error != "" {
			status = http.StatusBadRequest
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	h.Renderer.RenderStatus(w, status, "profit_margin", &render.RenderData{
		Title: "Free Retail Profit Margin Calculator | AumKeeper", Page: "tool-profit-margin", Margin: &d,
	})
}
