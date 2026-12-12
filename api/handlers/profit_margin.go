package handlers

import (
	"html/template"
	"math"
	"net/http"
	"strconv"

	"aumkeeper/internal/adtag"
)

type marginResult struct {
	Cost, Price, Units                     string
	Error                                  string
	Ready, HasMarkup                       bool
	Margin, Markup, Profit, Revenue, Total float64
}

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

var marginPage = template.Must(template.New("margin").Funcs(template.FuncMap{"adsTag": adtag.Tag}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Free Retail Profit Margin Calculator | AumKeeper</title>
<meta name="description" content="Calculate retail gross profit margin, markup, revenue and gross profit with a free calculator. No account required.">
<link rel="canonical" href="https://aumkeeper.com/tools/profit-margin-calculator">
<meta property="og:type" content="website">
<meta property="og:title" content="Free Retail Profit Margin Calculator | AumKeeper">
<meta property="og:description" content="Calculate gross profit, markup and revenue without an account.">
<meta property="og:url" content="https://aumkeeper.com/tools/profit-margin-calculator">
<link rel="stylesheet" href="/static/css/tokens.css?v=fa9db4f1">
<style>body{font:var(--text-body)/var(--leading-body) var(--font);color:var(--text);background:var(--bg);margin:0;border-top:3px solid var(--brand)}main,header{max-width:680px;margin:auto;padding:24px}a{color:var(--action)}label{display:block;margin:16px 0 4px}input{box-sizing:border-box;width:100%;padding:12px;font:inherit;border:1px solid var(--field-border);border-radius:6px}button,.cta{display:inline-block;padding:14px 20px;background:var(--action);color:var(--on-action);border:0;border-radius:6px;font:inherit;margin-top:16px}dt{margin-top:12px}dd{margin:4px 0;font-weight:bold;font-size:1.3rem}section{border-top:1px solid var(--line);margin-top:24px;padding-top:16px}</style>{{ adsTag }}</head>
<body><header><a href="/">AumKeeper</a> / Free business tools · <a href="/dashboard">Dashboard</a></header><main>
<h1>Free Retail Profit Margin Calculator</h1><p>Understand how much you earn on every sale. No account required.</p>
<form method="post" action="/tools/profit-margin-calculator">
<label for="cost">Unit cost ($)</label><input id="cost" name="cost" type="number" min="0" step="any" required value="{{.Cost}}">
<label for="price">Selling price ($)</label><input id="price" name="price" type="number" min="0.000001" step="any" required value="{{.Price}}">
<label for="units">Monthly units sold</label><input id="units" name="units" type="number" min="0" step="1" required value="{{.Units}}">
<button type="submit">Calculate profit</button></form>
{{if .Error}}<p role="alert">{{.Error}}</p>{{end}}
{{if .Ready}}<section aria-label="Results"><h2>Your results</h2><dl>
<dt>Gross profit margin</dt><dd>{{printf "%.2f" .Margin}}%</dd>
<dt>Markup</dt><dd>{{if .HasMarkup}}{{printf "%.2f" .Markup}}%{{else}}Not applicable (zero cost){{end}}</dd>
<dt>Gross profit per unit</dt><dd>${{printf "%.2f" .Profit}}</dd>
<dt>Monthly revenue</dt><dd>${{printf "%.2f" .Revenue}}</dd>
<dt>Monthly gross profit</dt><dd>${{printf "%.2f" .Total}}</dd></dl></section>{{end}}
<section><h2>How to calculate gross profit margin</h2><p>Subtract unit cost from selling price, divide by selling price and multiply by 100. Markup instead divides profit by cost. Gross profit excludes operating expenses and taxes.</p>
<h2>Margin vs. markup: a worked example</h2><p>If a product costs $6 and sells for $10, gross profit is $4 per unit. Gross margin is 40% of the selling price, while markup is 66.67% of cost. Selling 100 units generates $1,000 in revenue and $400 in gross profit before operating expenses.</p><h2>Manage your business with AumKeeper</h2><p>Explore tools for inventory, sales and business performance.</p><a class="cta" href="/">Start for Free</a></section></main></body></html>`))

func ProfitMarginCalculator(w http.ResponseWriter, r *http.Request) {
	d := calculateMargin("6", "10", "100")
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form", http.StatusBadRequest)
			return
		}
		d = calculateMargin(r.PostForm.Get("cost"), r.PostForm.Get("price"), r.PostForm.Get("units"))
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = marginPage.Execute(w, d)
}
