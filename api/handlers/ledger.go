package handlers

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// LedgerHandler serves the ledger (/ledger?from=&to=[&format=csv]),
// adding entries (POST /ledger) and deleting them (POST /ledger/{id}/delete).
type LedgerHandler struct {
	Renderer *render.Renderer
	Ledger   *services.LedgerService // nil when no database is configured
}

func NewLedgerHandler(r *render.Renderer, svc *services.LedgerService) *LedgerHandler {
	return &LedgerHandler{Renderer: r, Ledger: svc}
}

func (h *LedgerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The ledger holds every sale, expense and payroll payout, so only an
	// owner or administrator may read, change or export it, as with the
	// accountant export and the cash drawer. With no account in the
	// context (local mode, no database) there is nothing to protect.
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can see the ledger.", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/ledger" && r.Method == http.MethodGet:
		from, to, errMsg := h.dateRange(r.Context(), r.URL.Query())
		if r.URL.Query().Get("format") == "csv" && errMsg == "" && h.Ledger != nil {
			h.csv(w, r, from, to)
			return
		}
		status := http.StatusOK
		if errMsg != "" {
			status = http.StatusBadRequest
		}
		form := render.LedgerForm{Kind: domain.LedgerExpense}
		if h.Ledger != nil {
			form.Date = h.Ledger.Today(r.Context()).Format(time.DateOnly)
		}
		h.page(w, r, status, from, to, errMsg, form, nil)
	case r.URL.Path == "/ledger" && r.Method == http.MethodPost:
		h.add(w, r)
	case strings.HasPrefix(r.URL.Path, "/ledger/") && strings.HasSuffix(r.URL.Path, "/delete") && r.Method == http.MethodPost:
		h.delete(w, r)
	case r.URL.Path == "/ledger" || strings.HasSuffix(r.URL.Path, "/delete"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

// dateRange reads from/to (YYYY-MM-DD), defaulting to month to date.
func (h *LedgerHandler) dateRange(ctx context.Context, q url.Values) (from, to time.Time, errMsg string) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if h.Ledger != nil {
		today = h.Ledger.Today(ctx)
	}
	from, to = today.AddDate(0, 0, 1-today.Day()), today
	if q.Get("from") == "" && q.Get("to") == "" {
		return from, to, ""
	}
	f, err1 := time.Parse(time.DateOnly, q.Get("from"))
	t, err2 := time.Parse(time.DateOnly, q.Get("to"))
	if err1 != nil || err2 != nil {
		return from, to, "Enter dates such as 2026-12-01."
	}
	return f, t, ""
}

func (h *LedgerHandler) page(w http.ResponseWriter, r *http.Request, status int, from, to time.Time, errMsg string, form render.LedgerForm, errs map[string]string) {
	data := &render.RenderData{Title: "Ledger", Description: "Income and expenses", Page: "ledger", Errors: errs}
	v := &data.Ledger
	v.From, v.To = from.Format(time.DateOnly), to.Format(time.DateOnly)
	v.Error, v.Form = errMsg, form

	if h.Ledger == nil {
		v.Unavailable = true
		data.Account = accountFor(r)
		h.Renderer.RenderStatus(w, status, "ledger", data)
		return
	}
	ws := workspaceID(r)
	v.Presets = rangePresets("/ledger", h.Ledger.Today(r.Context()), from, to)
	v.CSVURL = "/ledger?" + url.Values{"from": {v.From}, "to": {v.To}, "format": {"csv"}}.Encode()
	switch r.URL.Query().Get("done") {
	case "added":
		v.Notice = "Entry added."
	case "deleted":
		v.Notice = "Entry deleted."
	}

	var err error
	if v.IncomeCategories, v.ExpenseCategories, err = h.Ledger.Categories(r.Context(), ws); err != nil {
		log.Println("❌ Ledger categories error:", err)
		v.Unavailable = true
	}
	if errMsg == "" && !v.Unavailable {
		sum, err := h.Ledger.Ledger(r.Context(), ws, from, to)
		switch {
		case errors.Is(err, services.ErrReportRange):
			v.Error = "Choose a start date on or before the end date, at most a year apart."
			if status == http.StatusOK {
				status = http.StatusBadRequest
			}
		case err != nil:
			log.Println("❌ Ledger error:", err)
			v.Unavailable = true
		default:
			v.Label = from.Format("Jan 2, 2006") + " – " + to.Format("Jan 2, 2006")
			v.Income, v.Expenses, v.Net = sum.Income, sum.Expenses, sum.Net()
			v.IncomeByCategory = categoryRows(sum.IncomeByCategory)
			v.ExpenseByCategory = categoryRows(sum.ExpenseByCategory)
			for _, e := range sum.Entries {
				row := render.LedgerRow{ID: e.ID, Date: e.Date.Format("Jan 2, 2006"), Kind: e.Kind, Category: e.Category,
					Description: e.Description, Amount: e.Amount, InvoiceID: e.InvoiceID, PayrollRunID: e.PayrollRunID}
				if e.FromInvoice() {
					row.InvoiceCode = domain.Invoice{Number: e.InvoiceNumber}.Code()
				}
				v.Entries = append(v.Entries, row)
			}
		}
	}
	data.Account = accountFor(r)
	h.Renderer.RenderStatus(w, status, "ledger", data)
}

func categoryRows(in []services.CategoryTotal) []render.RankRow {
	var out []render.RankRow
	for _, c := range in {
		out = append(out, render.RankRow{Name: c.Category, Amount: c.Amount, Pct: pct(c.Amount, in[0].Amount)})
	}
	return out
}

func (h *LedgerHandler) add(w http.ResponseWriter, r *http.Request) {
	if h.Ledger == nil {
		http.Error(w, "The ledger is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	form := render.LedgerForm{
		Kind:        r.PostFormValue("kind"),
		Date:        strings.TrimSpace(r.PostFormValue("date")),
		Category:    r.PostFormValue("category"),
		Description: r.PostFormValue("description"),
		Amount:      strings.TrimSpace(r.PostFormValue("amount")),
	}
	// Keep the range the user was looking at.
	from, to, _ := h.dateRange(r.Context(), url.Values{"from": {r.PostFormValue("from")}, "to": {r.PostFormValue("to")}})

	entry := domain.LedgerEntry{WorkspaceID: workspaceID(r), Kind: form.Kind, Category: form.Category, Description: form.Description}
	errs := map[string]string{}
	if d, err := time.Parse(time.DateOnly, form.Date); err != nil {
		errs["date"] = "Enter a date such as 2026-12-06."
	} else {
		entry.Date = d
	}
	amount := strings.NewReplacer("$", "", ",", "").Replace(form.Amount)
	if n, err := strconv.ParseFloat(amount, 64); err != nil {
		errs["amount"] = "Enter an amount such as 120.50."
	} else {
		entry.Amount = n
	}

	if len(errs) == 0 {
		userID := 0
		if acct, ok := AccountFrom(r.Context()); ok {
			userID = acct.User.ID
		}
		_, err := h.Ledger.AddEntry(r.Context(), entry, userID)
		var fe *services.FieldError
		switch {
		case errors.As(err, &fe):
			errs[fe.Field] = fe.Msg
		case err != nil:
			log.Println("❌ AddEntry error:", err)
			errs["form"] = "The entry could not be saved. Please try again."
		default:
			http.Redirect(w, r, "/ledger?"+url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}, "done": {"added"}}.Encode(), http.StatusSeeOther)
			return
		}
	}
	h.page(w, r, http.StatusUnprocessableEntity, from, to, "", form, errs)
}

func (h *LedgerHandler) delete(w http.ResponseWriter, r *http.Request) {
	if h.Ledger == nil {
		http.Error(w, "The ledger is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/ledger/"), "/delete"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	err = h.Ledger.DeleteEntry(r.Context(), workspaceID(r), id)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ DeleteEntry error:", err)
		http.Error(w, "The entry could not be deleted. Please try again.", http.StatusInternalServerError)
	default:
		from, to, _ := h.dateRange(r.Context(), url.Values{"from": {r.PostFormValue("from")}, "to": {r.PostFormValue("to")}})
		http.Redirect(w, r, "/ledger?"+url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}, "done": {"deleted"}}.Encode(), http.StatusSeeOther)
	}
}

func (h *LedgerHandler) csv(w http.ResponseWriter, r *http.Request, from, to time.Time) {
	sum, err := h.Ledger.Ledger(r.Context(), workspaceID(r), from, to)
	if errors.Is(err, services.ErrReportRange) {
		http.Error(w, "Choose a start date on or before the end date, at most a year apart.", http.StatusBadRequest)
		return
	} else if err != nil {
		log.Println("❌ Ledger CSV error:", err)
		http.Error(w, "The ledger could not be exported. Please try again.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="ledger-%s-to-%s.csv"`,
		from.Format(time.DateOnly), to.Format(time.DateOnly)))
	cw := csv.NewWriter(w)
	cw.Write([]string{"Date", "Type", "Category", "Description", "Amount", "Invoice"})
	// Oldest first, as accountants expect.
	for i := len(sum.Entries) - 1; i >= 0; i-- {
		e := sum.Entries[i]
		amount := strconv.FormatFloat(e.Amount, 'f', 2, 64)
		if e.Kind == domain.LedgerExpense {
			amount = "-" + amount
		}
		inv := ""
		if e.FromInvoice() {
			inv = domain.Invoice{Number: e.InvoiceNumber}.Code()
		} else if e.FromPayroll() {
			inv = "Payroll"
		}
		cw.Write([]string{e.Date.Format(time.DateOnly), e.Kind, csvSafe(e.Category), csvSafe(e.Description), amount, inv})
	}
	cw.Flush()
}
