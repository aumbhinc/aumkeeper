package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/render"
)

// TrialBalancePath is the trial balance (?date=YYYY-MM-DD[&format=csv]),
// linked from the ledger (#585).
const TrialBalancePath = "/ledger/trial-balance"

// trialBalance shows every account's balance in the double-entry books at
// the end of a day, or downloads the same rows with ?format=csv. ServeHTTP
// has already turned away anyone but an owner or administrator; the books
// check the person's role again in the database. It only reads.
func (h *LedgerHandler) trialBalance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	v := render.TrialBalanceView{}
	page := func(status int) {
		h.Renderer.RenderStatus(w, status, "trial_balance", &render.RenderData{
			Title: "Trial balance", Description: "Check that your books balance", Page: "trial-balance",
			Account: accountFor(r), TrialBalance: v,
		})
	}
	acct, ok := AccountFrom(r.Context())
	if h.Books == nil || h.Ledger == nil || !ok || acct.Workspace == nil {
		v.Unavailable = true
		page(http.StatusOK)
		return
	}

	// Today where the business is, not in UTC.
	asOf := h.Ledger.Today(r.Context())
	v.Date = asOf.Format(time.DateOnly)
	if d := strings.TrimSpace(r.URL.Query().Get("date")); d != "" {
		t, err := time.Parse(time.DateOnly, d)
		if err != nil || t.IsZero() {
			v.Error = "That date could not be read. Enter a date such as 2026-12-31."
			page(http.StatusBadRequest)
			return
		}
		asOf = t
	}
	v.Date, v.Label = asOf.Format(time.DateOnly), asOf.Format("Jan 2, 2006")

	tb, err := h.Books.TrialBalance(r.Context(), acct.Workspace.ID, acct.User.ID, asOf)
	switch {
	case errors.Is(err, accounting.ErrNotApprover):
		// The same answer as the ledger gives.
		http.Error(w, "Only an owner or administrator can see the ledger.", http.StatusForbidden)
		return
	case errors.Is(err, accounting.ErrOutOfBalance):
		log.Printf("❌ Trial balance, workspace %d: %v", acct.Workspace.ID, err)
		v.OutOfBalance = true
		page(http.StatusInternalServerError)
		return
	case err != nil:
		log.Println("❌ Trial balance error:", err)
		v.Error = "The trial balance could not be loaded. Please try again."
		page(http.StatusInternalServerError)
		return
	}

	if r.URL.Query().Get("format") == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="trial-balance-%s.csv"`, v.Date))
		if err := tb.WriteCSV(w); err != nil {
			log.Println("❌ Trial balance CSV error:", err)
		}
		return
	}

	cents := businessCurrency(r).Cents
	side := func(n int64) string {
		if n == 0 {
			return "" // the balance is on the other side
		}
		return cents(n)
	}
	for _, row := range tb.Rows {
		v.Rows = append(v.Rows, render.TrialBalanceRow{Code: row.Code, Name: row.Name, Group: accounting.GroupNames[row.Group],
			Debit: side(row.Debit), Credit: side(row.Credit)})
	}
	v.TotalDebit, v.TotalCredit = cents(tb.TotalDebit), cents(tb.TotalCredit)
	v.CSVURL = TrialBalancePath + "?" + url.Values{"date": {v.Date}, "format": {"csv"}}.Encode()
	page(http.StatusOK)
}
