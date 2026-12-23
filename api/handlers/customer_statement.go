package handlers

import (
	"encoding/csv"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// statementMaxDays bounds how much history one statement covers.
const statementMaxDays = 366

// WithStatements turns on /customers/{id}/statement. loc decides what
// "today" is for the default range.
func (h *CustomersHandler) WithStatements(db repository.CommerceDB, loc *time.Location) *CustomersHandler {
	if loc == nil {
		loc = time.UTC
	}
	h.Statements, h.StatementLoc = db, loc
	return h
}

func usdCents(c int64) string { return render.USD(float64(c) / 100) }

// statement shows a customer's account for a date range, or the same rows
// as a CSV download with ?format=csv. Owners and admins only.
func (h *CustomersHandler) statement(w http.ResponseWriter, r *http.Request, c domain.Customer) {
	if !canManage(r) {
		http.Error(w, "Only the workspace owner or an admin can view statements.", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if h.Statements == nil {
		http.Error(w, "Statements are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.StatementLoc)
	today := time.Now().In(loc)
	today = time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	from, to := today.AddDate(0, 0, -89), today
	view := &render.CustomerStatementView{CustomerID: c.ID, CustomerName: services.CustomerName(c)}
	parse := func(key string, dst *time.Time) {
		if v := strings.TrimSpace(r.URL.Query().Get(key)); v != "" {
			if t, err := time.Parse("2006-01-02", v); err == nil {
				*dst = t
			} else {
				view.Error = "Dates must look like 2026-12-31."
			}
		}
	}
	parse("from", &from)
	parse("to", &to)
	switch {
	case view.Error != "":
	case to.Before(from):
		view.Error = "The end date is before the start date."
	case to.Sub(from) > statementMaxDays*24*time.Hour:
		view.Error = "Choose a range of a year or less."
	}
	if view.Error != "" {
		from, to = today.AddDate(0, 0, -89), today
	}
	view.From, view.To = from.Format("2006-01-02"), to.Format("2006-01-02")

	st, err := repository.CustomerStatement(r.Context(), h.Statements, workspaceID(r), c.ID, from, to)
	if err != nil {
		log.Println("❌ CustomerStatement error:", err)
		http.Error(w, "The statement could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	if r.URL.Query().Get("format") == "csv" && view.Error == "" {
		writeStatementCSV(w, c, st)
		return
	}
	view.Opening, view.Closing = usdCents(st.Opening), usdCents(st.Closing)
	view.Invoiced, view.Credited, view.Paid, view.Refunded = usdCents(st.Invoiced), usdCents(st.Credited), usdCents(st.Paid), usdCents(st.Refunded)
	view.Owing, view.Credit = st.Closing > 0, st.Closing < 0
	for _, l := range st.Lines {
		row := render.StatementLineRow{Date: l.Date.Format("Jan 2, 2006"), Description: statementDescription(l), Balance: usdCents(l.Balance)}
		if l.Cents >= 0 {
			row.Charge = usdCents(l.Cents)
		} else {
			row.Reduction = usdCents(-l.Cents)
		}
		view.Lines = append(view.Lines, row)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.OK(w, "customer_statement", &render.RenderData{
		Title: "Statement · " + view.CustomerName, Page: "customer_statement",
		Account: accountFor(r), CustomerStatement: view,
	})
}

func statementDescription(l domain.StatementLine) string {
	inv := domain.Invoice{Number: l.Invoice}.Code()
	switch l.Kind {
	case domain.StatementInvoice:
		return "Invoice " + inv
	case domain.StatementCredit:
		if l.Note == "void" {
			return "Voided sale, credit on " + inv
		}
		return "Return, credit on " + inv
	case domain.StatementPayment:
		return fmt.Sprintf("Payment (%s) on %s", l.Note, inv)
	default:
		return fmt.Sprintf("Refund (%s) on %s", l.Note, inv)
	}
}

func writeStatementCSV(w http.ResponseWriter, c domain.Customer, st domain.CustomerStatement) {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="statement-%d-%s-to-%s.csv"`, c.ID, st.From.Format("2006-01-02"), st.To.Format("2006-01-02")))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"Date", "Description", "Charge", "Payment or credit", "Balance"})
	_ = cw.Write([]string{st.From.Format("2006-01-02"), "Opening balance", "", "", csvCents(st.Opening)})
	for _, l := range st.Lines {
		charge, reduction := "", ""
		if l.Cents >= 0 {
			charge = csvCents(l.Cents)
		} else {
			reduction = csvMagnitude(l.Cents)
		}
		_ = cw.Write([]string{l.Date.Format("2006-01-02"), statementDescription(l), charge, reduction, csvCents(l.Balance)})
	}
	_ = cw.Write([]string{st.To.Format("2006-01-02"), "Closing balance", "", "", csvCents(st.Closing)})
	cw.Flush()
}

// csvCents formats cents as dollars with two decimals. The sign is written
// explicitly: dividing a negative amount under one dollar by 100 gives 0,
// which would otherwise lose the minus sign (-5 must print "-0.05").
func csvCents(c int64) string {
	if c < 0 {
		return "-" + csvMagnitude(c)
	}
	return csvMagnitude(c)
}

// csvMagnitude formats the absolute value of c as dollars with two
// decimals, without a sign. It negates in uint64, so math.MinInt64 does
// not overflow back to a negative number.
func csvMagnitude(c int64) string {
	m := uint64(c)
	if c < 0 {
		m = -m
	}
	return fmt.Sprintf("%d.%02d", m/100, m%100)
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
