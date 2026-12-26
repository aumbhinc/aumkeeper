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

	"aumkeeper/internal/accounting"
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
	Books    BooksLocker             // nil when no database is configured
	// FoodCosts says whether food purchases post to the books (#1540).
	FoodCosts FoodCostStore
}

// BooksLocker closes and reopens the books (#587).
type BooksLocker interface {
	ClosedThrough(ctx context.Context, workspaceID int) (time.Time, bool, error)
	Close(ctx context.Context, workspaceID, userID int, through time.Time) error
	Reopen(ctx context.Context, workspaceID, userID int, through time.Time, reason string) error
	History(ctx context.Context, workspaceID, limit int) ([]accounting.LockEvent, error)
	// TrialBalance reads the books at the end of a day (#585).
	TrialBalance(ctx context.Context, workspaceID, userID int, asOf time.Time) (accounting.TrialBalance, error)
}

// WithBooks adds the close-the-books actions.
func (h *LedgerHandler) WithBooks(b BooksLocker) *LedgerHandler { h.Books = b; return h }

func NewLedgerHandler(r *render.Renderer, svc *services.LedgerService) *LedgerHandler {
	return &LedgerHandler{Renderer: r, Ledger: svc}
}

func (h *LedgerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The ledger holds every sale, expense and payroll payout, so only an
	// owner or administrator may read, change or export it, as with the
	// accountant export and the cash drawer. An accountant reads and
	// exports it (#1537). With no account in the context (local mode, no
	// database) there is nothing to protect.
	if acct, ok := AccountFrom(r.Context()); ok && !mayUseBooks(r, acct) {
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
		if r.URL.Query().Get("add") == "food" {
			form.Category = domain.FoodCategory
		}
		h.page(w, r, status, from, to, errMsg, form, nil)
	case r.URL.Path == "/ledger" && r.Method == http.MethodPost:
		h.add(w, r)
	case (r.URL.Path == "/ledger/close-books" || r.URL.Path == "/ledger/reopen-books") && r.Method == http.MethodPost:
		h.changeLock(w, r)
	case r.URL.Path == TrialBalancePath:
		h.trialBalance(w, r)
	case strings.HasPrefix(r.URL.Path, "/ledger/") && strings.HasSuffix(r.URL.Path, "/delete") && r.Method == http.MethodPost:
		h.delete(w, r)
	case r.URL.Path == "/ledger" || r.URL.Path == "/ledger/close-books" || r.URL.Path == "/ledger/reopen-books" || strings.HasSuffix(r.URL.Path, "/delete"):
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
	if v.Form.RequestKey == "" {
		v.Form.RequestKey = newFormToken()
	}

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
	case "food-in-books":
		v.Notice = "Food purchase added. It is in your accounting books too."
	case "food-not-in-books":
		v.Notice = "Food purchase added to the Ledger. It isn't in your accounting books: see Food cost & accounting."
	case "deleted":
		v.Notice = "Entry deleted."
	case "closed":
		v.Notice = "Books closed."
	case "reopened":
		v.Notice = "Books reopened. The change is recorded."
	}
	if n := listNotice(r, services.ListExpenses); n != "" {
		v.Notice = n
	}
	h.booksPanel(r, v)

	var err error
	if v.SellsFood, err = h.Ledger.SellsFood(r.Context(), ws); err != nil {
		log.Println("❌ Ledger food error:", err) // only a shortcut is missing
	}
	v.AddFood = (r.URL.Query().Get("add") == "food" || r.PostFormValue("food") == "1") && v.Form.Kind == domain.LedgerExpense && v.Form.Category == domain.FoodCategory
	if v.AddFood && h.FoodCosts != nil {
		if methods, err := h.FoodCosts.Methods(r.Context(), ws); err != nil {
			log.Println("❌ Ledger food method:", err)
		} else if spans := domain.FoodSpans(methods); len(spans) > 0 {
			// Whether it posts depends on its date, so the form says which.
			v.FoodPostsWhen = domain.FoodSpanWords(spans)
			if v.Form.PaidFrom == "" {
				v.Form.PaidFrom = spans[0].PayCode
			}
			for _, a := range domain.FoodPayAccounts {
				v.PayAccounts = append(v.PayAccounts, render.FoodAccountOption(a))
			}
		}
	}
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
		// Kept on a re-rendered form, so retrying after a failed save
		// cannot record twice. Empty from an older form: no protection.
		RequestKey: r.PostFormValue("requestKey"),
		PaidFrom:   r.PostFormValue("paidFrom"),
	}
	// Keep the range the user was looking at.
	from, to, _ := h.dateRange(r.Context(), url.Values{"from": {r.PostFormValue("from")}, "to": {r.PostFormValue("to")}})

	entry := domain.LedgerEntry{WorkspaceID: workspaceID(r), Kind: form.Kind, Category: form.Category, Description: form.Description, RequestKey: form.RequestKey, PaidFrom: form.PaidFrom}
	errs := map[string]string{}
	status := http.StatusUnprocessableEntity
	if d, err := time.Parse(time.DateOnly, form.Date); err != nil {
		errs["date"] = "Enter a date such as 2026-12-06."
	} else {
		entry.Date = d
	}
	typed, typedErr := typedMoney(r, form.Amount)
	amount := strings.NewReplacer("$", "", ",", "").Replace(typed)
	if typedErr != nil {
		errs["amount"] = typedErr.Error()
	} else if n, err := strconv.ParseFloat(amount, 64); err != nil {
		errs["amount"] = "Enter an amount such as 120.50."
	} else {
		entry.Amount = n
	}

	if len(errs) == 0 {
		userID := 0
		if acct, ok := AccountFrom(r.Context()); ok {
			userID = acct.User.ID
		}
		saved, err := h.Ledger.AddEntry(r.Context(), entry, userID)
		var fe *services.FieldError
		switch {
		case errors.As(err, &fe):
			errs[fe.Field] = fe.Msg
		case errors.Is(err, accounting.ErrPeriodClosed):
			errs["date"] = err.Error()
		case errors.Is(err, repository.ErrFormKeyUsed):
			// A fresh key, so the owner can add this one after checking.
			status, form.RequestKey = http.StatusConflict, ""
			errs["form"] = "This form was already used to save a different entry, so nothing new was saved. Check your ledger, then add this entry again if you still need it."
		case errors.Is(err, repository.ErrFormKey):
			status, form.RequestKey = http.StatusBadRequest, ""
			errs["form"] = "The page was out of date, so nothing was saved. Check your ledger, then try again."
		case errors.Is(err, repository.ErrFoodAccount):
			errs["form"] = "An account you chose for food is archived in your books, so nothing was saved. Make it active again, or choose another on the Food cost & accounting page."
		case err != nil:
			log.Println("❌ AddEntry error:", err)
			errs["form"] = "The entry could not be saved. Please try again."
		default:
			done := "added"
			if saved.IsFoodPurchase() && h.FoodCosts != nil {
				if done = "food-not-in-books"; saved.InBooks {
					done = "food-in-books"
				}
			}
			http.Redirect(w, r, "/ledger?"+url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}, "done": {done}}.Encode(), http.StatusSeeOther)
			return
		}
	}
	h.page(w, r, status, from, to, "", form, errs)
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
	by := 0
	if acct, ok := AccountFrom(r.Context()); ok {
		by = acct.User.ID
	}
	err = h.Ledger.DeleteEntry(r.Context(), workspaceID(r), id, by)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, accounting.ErrPeriodClosed):
		msg := "This entry was not deleted, because its date is closed."
		var pc *accounting.PeriodClosedError
		if errors.As(err, &pc) {
			msg = fmt.Sprintf("This entry was not deleted, because the books are closed through %s. The owner can reopen them first.", pc.ClosedThrough.Format("2 Jan 2006"))
		}
		from, to, _ := h.dateRange(r.Context(), url.Values{"from": {r.PostFormValue("from")}, "to": {r.PostFormValue("to")}})
		h.page(w, r, http.StatusUnprocessableEntity, from, to, msg, render.LedgerForm{Kind: domain.LedgerExpense, Date: h.Ledger.Today(r.Context()).Format(time.DateOnly)}, nil)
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

// booksPanel fills the owner's close-the-books panel (#587).
func (h *LedgerHandler) booksPanel(r *http.Request, v *render.LedgerView) {
	acct, ok := AccountFrom(r.Context())
	if h.Books == nil || !ok || acct.Workspace == nil || acct.Role != domain.RoleOwner {
		return
	}
	ws := workspaceID(r)
	through, closed, err := h.Books.ClosedThrough(r.Context(), ws)
	if err != nil {
		log.Println("❌ Books lock error:", err)
		return
	}
	v.Books = render.BooksLockView{Show: true, Closed: closed, MaxDate: h.Ledger.Today(r.Context()).Format(time.DateOnly)}
	if closed {
		v.Books.ClosedThrough = through.Format(time.DateOnly)
		v.Books.ClosedLabel = through.Format("2 Jan 2006")
	}
	events, err := h.Books.History(r.Context(), ws, 10)
	if err != nil {
		log.Println("❌ Books lock history error:", err)
		return
	}
	for _, e := range events {
		what := "Closed through " + dayLabel(e.NewThrough)
		if e.Action == "reopen" {
			what = "Reopened, closed through " + dayLabel(e.NewThrough)
			if e.NewThrough == nil {
				what = "Reopened, nothing closed"
			}
		}
		v.Books.History = append(v.Books.History, render.BooksLockRow{When: e.At.Format("2 Jan 2006 15:04 UTC"), What: what, Reason: e.Reason})
	}
}

func dayLabel(t *time.Time) string {
	if t == nil {
		return "none"
	}
	return t.Format("2 Jan 2006")
}

// changeLock closes (POST /ledger/close-books) or reopens
// (POST /ledger/reopen-books) the books. Only the owner may; the date is a
// calendar day no later than today in the business's time zone.
func (h *LedgerHandler) changeLock(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if h.Books == nil || h.Ledger == nil {
		http.Error(w, "Closing the books is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if !ok || acct.Workspace == nil || acct.Role != domain.RoleOwner {
		http.Error(w, "Only the owner can close or reopen the books.", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	from, to, _ := h.dateRange(r.Context(), url.Values{"from": {r.PostFormValue("from")}, "to": {r.PostFormValue("to")}})
	fail := func(msg string, status int) {
		h.page(w, r, status, from, to, msg, render.LedgerForm{Kind: domain.LedgerExpense, Date: h.Ledger.Today(r.Context()).Format(time.DateOnly)}, nil)
	}
	closing := r.URL.Path == "/ledger/close-books"
	var through time.Time
	if d := strings.TrimSpace(r.PostFormValue("through")); d != "" || closing {
		t, err := time.Parse(time.DateOnly, d)
		if err != nil {
			fail("Enter the date to close through, such as 2026-11-30.", http.StatusUnprocessableEntity)
			return
		}
		through = t
	}
	var err error
	if closing {
		if through.After(h.Ledger.Today(r.Context())) {
			fail("Books cannot be closed through a date that has not happened yet.", http.StatusUnprocessableEntity)
			return
		}
		err = h.Books.Close(r.Context(), workspaceID(r), acct.User.ID, through)
	} else {
		err = h.Books.Reopen(r.Context(), workspaceID(r), acct.User.ID, through, r.PostFormValue("reason"))
	}
	switch {
	case errors.Is(err, accounting.ErrLockNotOwner):
		http.Error(w, "Only the owner can close or reopen the books.", http.StatusForbidden)
	case errors.Is(err, accounting.ErrLockDirection):
		fail("That date does not change anything: closing must be later than the current close date, and reopening earlier.", http.StatusUnprocessableEntity)
	case errors.Is(err, accounting.ErrLockReason):
		fail("Say why you are reopening the books, in up to 500 characters.", http.StatusUnprocessableEntity)
	case errors.Is(err, accounting.ErrLockDate):
		fail("Enter a valid date.", http.StatusUnprocessableEntity)
	case err != nil:
		log.Println("❌ Books lock error:", err)
		http.Error(w, "The books could not be updated. Please try again.", http.StatusInternalServerError)
	default:
		done := "reopened"
		if closing {
			done = "closed"
		}
		http.Redirect(w, r, "/ledger?"+url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}, "done": {done}}.Encode(), http.StatusSeeOther)
	}
}
