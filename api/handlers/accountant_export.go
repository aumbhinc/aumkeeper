package handlers

import (
	"encoding/csv"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// AccountantExportHandler serves GET /executive/export.csv, which downloads
// a date range's sales and tax (kind=sales) or payments received
// (kind=payments) for the business's accountant. Owners, admins and
// accountants only.
// Customer names are included only with names=1. The export reads the same
// records as the executive report and never writes.
type AccountantExportHandler struct {
	DB repository.AccountantQueryer
}

func NewAccountantExportHandler(db repository.AccountantQueryer) *AccountantExportHandler {
	return &AccountantExportHandler{DB: db}
}

func (h *AccountantExportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !acct.CanSeeBooks() {
		http.Error(w, "Only owners and admins can download reports for the accountant.", http.StatusForbidden)
		return
	}
	q := r.URL.Query()
	from, err1 := time.Parse(time.DateOnly, q.Get("from"))
	to, err2 := time.Parse(time.DateOnly, q.Get("to"))
	if err1 != nil || err2 != nil {
		http.Error(w, "Enter dates such as 2026-12-01.", http.StatusBadRequest)
		return
	}
	if to.Before(from) || to.Sub(from) > (services.MaxReportDays-1)*24*time.Hour {
		http.Error(w, "Choose a start date on or before the end date, at most a year apart.", http.StatusBadRequest)
		return
	}
	withNames := q.Get("names") == "1"
	ws := acct.Workspace.ID
	code := currency.For(acct.Workspace.Currency).Code

	var write func(*csv.Writer) error
	switch q.Get("kind") {
	case "sales":
		sales, err := repository.AccountantSales(r.Context(), h.DB, ws, from, to, withNames)
		if err != nil {
			log.Println("❌ Accountant sales export error:", err)
			http.Error(w, "The report could not be downloaded. Please try again.", http.StatusInternalServerError)
			return
		}
		write = func(cw *csv.Writer) error { return writeAccountantSales(cw, sales, withNames, code) }
	case "payments":
		payments, err := repository.AccountantPayments(r.Context(), h.DB, ws, from, to, withNames)
		if err != nil {
			log.Println("❌ Accountant payments export error:", err)
			http.Error(w, "The report could not be downloaded. Please try again.", http.StatusInternalServerError)
			return
		}
		write = func(cw *csv.Writer) error { return writeAccountantPayments(cw, payments, withNames, code) }
	default:
		http.Error(w, "Choose sales and tax, or payments received.", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s-to-%s.csv"`,
		q.Get("kind"), from.Format(time.DateOnly), to.Format(time.DateOnly)))
	cw := csv.NewWriter(w)
	if err := write(cw); err != nil {
		log.Println("❌ Accountant export write error:", err)
	}
}

// csvMoney formats cents as dollars with two decimals, e.g. -1250 → "-12.50".
func csvMoney(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

var accountantKinds = map[string]string{"sale": "Sale", "refund": "Refund", "void": "Void", "payment": "Payment"}

func accountantKind(k string) string {
	if label, ok := accountantKinds[k]; ok {
		return label
	}
	return k
}

func methodLabels(keys []string) string {
	labels := make([]string, len(keys))
	for i, k := range keys {
		labels[i] = domain.PaymentMethodLabel(k)
	}
	return strings.Join(labels, "; ")
}

// writeAccountantSales writes one row per sale, refund and void, oldest
// first, then the totals and the tax collected at each rate. Net and tax
// totals equal the executive report's net sales and net sales tax. When any
// sale's prices included tax, a last column says which: their subtotal less
// discount is the total, not the net. When any sale had its tax taken out of
// the price, another says how much of its discount that was. When any sale
// had products in a tax category (#1536), columns split its net and tax by
// rate. Without these the file is as it always was.
func writeAccountantSales(cw *csv.Writer, sales []repository.AccountantSale, withNames bool, code string) error {
	mixed := slices.ContainsFunc(sales, func(s repository.AccountantSale) bool { return s.TaxInclusive })
	removed := slices.ContainsFunc(sales, func(s repository.AccountantSale) bool { return s.TaxRemovedCents != 0 })
	inside, taken := "", "" // the row's answers in those columns
	var rates []domain.TaxAmount
	if slices.ContainsFunc(sales, func(s repository.AccountantSale) bool {
		return slices.ContainsFunc(s.ByRate, func(a domain.TaxAmount) bool { return a.Category != "" })
	}) {
		for _, s := range sales {
			rates = append(rates, s.ByRate...)
		}
		rates = domain.SumTax(rates)
	}
	var split []string // the row's net and tax at each of rates
	row := func(cells ...string) []string {
		if !withNames {
			cells = append(cells[:4:4], cells[5:]...) // drop Customer
		}
		if mixed {
			cells = append(cells, inside)
		}
		if removed {
			cells = append(cells, taken)
		}
		if len(rates) > 0 {
			cells = append(cells, split...)
		}
		return append(cells, code) // the currency of the row's amounts
	}
	inside, taken = "Prices include tax", "Tax removed (in discount)"
	split = rateColumns(rates)
	header := row("Date", "Type", "Order", "Invoice", "Customer", "Subtotal", "Discount", "Net sales", "Tax rate (%)", "Tax", "Total", "Paid by")
	header[len(header)-1] = "Currency"
	cw.Write(header)
	inside, taken = "", ""

	type rateTotal struct{ net, tax int64 }
	byRate := map[string]*rateTotal{}
	var subtotal, discount, net, tax int64
	for _, s := range sales {
		invoice := ""
		if s.InvoiceNumber > 0 {
			invoice = domain.Invoice{Number: s.InvoiceNumber}.Code()
		}
		sub, disc := "", ""
		if s.Kind == "sale" {
			sub, disc = csvMoney(s.SubtotalCents), csvMoney(s.DiscountCents)
		}
		inside = "No"
		if s.TaxInclusive {
			inside = "Yes"
		}
		taken = ""
		if s.TaxRemovedCents != 0 {
			taken = csvMoney(s.TaxRemovedCents)
		}
		rate := s.TaxRate
		if len(rates) > 0 {
			split = rateCells(rates, s.ByRate)
			if len(s.ByRate) > 1 {
				rate = "Mixed"
			}
		}
		cw.Write(row(s.Date.Format(time.DateOnly), accountantKind(s.Kind),
			domain.Order{Number: s.OrderNumber}.Code(), invoice, csvSafe(s.Customer),
			sub, disc, csvMoney(s.NetCents), rate, csvMoney(s.TaxCents),
			csvMoney(s.NetCents+s.TaxCents), methodLabels(s.Methods)))
		subtotal += s.SubtotalCents
		discount += s.DiscountCents
		net += s.NetCents
		tax += s.TaxCents
		t := byRate[s.TaxRate]
		if t == nil {
			t = &rateTotal{}
			byRate[s.TaxRate] = t
		}
		t.net += s.NetCents
		t.tax += s.TaxCents
	}

	inside, taken, split = "", "", rateCells(rates, rates)
	cw.Write(nil)
	cw.Write(row("", "Total", "", "", "", csvMoney(subtotal), csvMoney(discount), csvMoney(net), "", csvMoney(tax), csvMoney(net+tax), ""))
	split = make([]string, len(split))
	if len(rates) > 0 {
		for _, a := range rates {
			label, rate := "Tax at rate", fmt.Sprintf("%.3f", a.Rate)
			if a.Kind != domain.TaxTaxable {
				label, rate = a.Treatment()+" sales", ""
			}
			cw.Write(row("", label, "", "", "", "", "", csvMoney(a.Net), rate, csvMoney(a.TaxCents), csvMoney(a.Net+a.TaxCents), ""))
		}
		cw.Flush()
		return cw.Error()
	}
	byName := make([]string, 0, len(byRate))
	for r := range byRate {
		byName = append(byName, r)
	}
	sort.Strings(byName)
	for _, r := range byName {
		t := byRate[r]
		cw.Write(row("", "Tax at rate", "", "", "", "", "", csvMoney(t.net), r, csvMoney(t.tax), csvMoney(t.net+t.tax), ""))
	}
	cw.Flush()
	return cw.Error()
}

// rateColumns heads the columns that split a sale by rate: net and tax at
// each rate, and the net alone where no tax is charged.
func rateColumns(rates []domain.TaxAmount) []string {
	var out []string
	for _, a := range rates {
		switch {
		case a.Kind != domain.TaxTaxable:
			out = append(out, a.Treatment()+" sales")
		case a.Rate == 0:
			out = append(out, "Sales with no tax")
		default:
			out = append(out, "Net at "+a.Treatment(), "Tax at "+a.Treatment())
		}
	}
	return out
}

// rateCells is a row's amounts under rateColumns, blank where it has none.
func rateCells(rates, amounts []domain.TaxAmount) []string {
	var out []string
	for _, r := range rates {
		net, tax := "", ""
		for _, a := range amounts {
			if a.Code() == r.Code() {
				net, tax = csvMoney(a.Net), csvMoney(a.TaxCents)
			}
		}
		if out = append(out, net); r.Rate > 0 {
			out = append(out, tax)
		}
	}
	return out
}

// writeAccountantPayments writes one row per payment received and per
// refund or void paid back, oldest first, then the total, which equals
// the executive report's net collections.
func writeAccountantPayments(cw *csv.Writer, payments []repository.AccountantPayment, withNames bool, code string) error {
	row := func(cells ...string) []string {
		if !withNames {
			cells = cells[:6:6] // drop Customer
		}
		return append(cells, code) // the currency of the row's amount
	}
	header := row("Date", "Type", "Method", "Amount", "Invoice", "Order", "Customer")
	header[len(header)-1] = "Currency"
	cw.Write(header)
	var total int64
	for _, p := range payments {
		cw.Write(row(p.Date.Format(time.DateOnly), accountantKind(p.Kind), domain.PaymentMethodLabel(p.Method),
			csvMoney(p.Cents), domain.Invoice{Number: p.InvoiceNumber}.Code(),
			domain.Order{Number: p.OrderNumber}.Code(), csvSafe(p.Customer)))
		total += p.Cents
	}
	cw.Write(nil)
	cw.Write(row("", "Total", "", csvMoney(total), "", "", ""))
	cw.Flush()
	return cw.Error()
}
