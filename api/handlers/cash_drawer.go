package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

type CashDrawerStore interface {
	Read(context.Context, int, time.Time) (domain.CashDrawer, error)
	Record(context.Context, int, int, time.Time, domain.DrawerAction) error
}

type CashDrawerHandler struct {
	renderer *render.Renderer
	store    CashDrawerStore
	fallback *time.Location
	now      func() time.Time
}

func NewCashDrawerHandler(r *render.Renderer, store CashDrawerStore, fallback *time.Location) *CashDrawerHandler {
	return &CashDrawerHandler{renderer: r, store: store, fallback: fallback, now: time.Now}
}

func (h *CashDrawerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !mayUseBooks(r, acct) {
		http.Error(w, "Only an owner or administrator can manage the cash drawer.", http.StatusForbidden)
		return
	}
	if h.store == nil {
		http.Error(w, "The cash drawer is unavailable.", http.StatusServiceUnavailable)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.fallback)
	today := config.BusinessDate(h.now(), loc)
	day := today
	var action domain.DrawerAction
	var message string
	var reviewing, editing bool
	status := http.StatusOK
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if date := r.URL.Query().Get("date"); date != "" {
			var err error
			day, err = time.Parse(time.DateOnly, date)
			if err != nil || day.After(today) {
				http.Error(w, "Choose the current business date or a previous date.", http.StatusBadRequest)
				return
			}
		}
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid cash drawer form.", http.StatusBadRequest)
			return
		}
		var err error
		day, err = time.Parse(time.DateOnly, r.PostForm.Get("date"))
		if err != nil || day.After(today) {
			http.Error(w, "Choose the current business date or a previous date.", http.StatusBadRequest)
			return
		}
		action, err = drawerAction(r)
		reviewing = action.Kind == "review"
		editing = action.Kind == "edit-counts"
		if err == nil && !reviewing && !editing {
			err = h.store.Record(r.Context(), acct.Workspace.ID, acct.User.ID, day, action)
		}
		switch {
		case err == nil:
			if !reviewing && !editing {
				http.Redirect(w, r, "/cash-drawer?date="+day.Format(time.DateOnly), http.StatusSeeOther)
				return
			}
		case errors.Is(err, repository.ErrDrawerRole):
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		case errors.Is(err, repository.ErrDrawerChanged):
			action.Counted = nil
			message, status = err.Error(), http.StatusConflict
		case errors.Is(err, accounting.ErrPeriodClosed):
			message, status = err.Error()+" Nothing was saved.", http.StatusUnprocessableEntity
		case errors.Is(err, repository.ErrDrawerClosed), errors.Is(err, repository.ErrDrawerNotOpen),
			errors.Is(err, repository.ErrDrawerCounts), errors.Is(err, repository.ErrDrawerNote),
			errors.Is(err, repository.ErrDrawerAlreadyOpen),
			errors.Is(err, repository.ErrDrawerAmount), errors.As(err, new(*currency.InputError)):
			message, status = err.Error(), http.StatusUnprocessableEntity
		default:
			log.Printf("record cash drawer: %v", err)
			http.Error(w, "The cash drawer could not be saved.", http.StatusInternalServerError)
			return
		}
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	drawer, err := h.store.Read(r.Context(), acct.Workspace.ID, day)
	if err != nil {
		log.Printf("read cash drawer: %v", err)
		http.Error(w, "The cash drawer could not be loaded.", http.StatusInternalServerError)
		return
	}
	if status == http.StatusOK && (reviewing || editing) {
		if err := repository.CheckDrawerCounts(drawer, action); err != nil {
			message, status = err.Error(), http.StatusUnprocessableEntity
			if errors.Is(err, repository.ErrDrawerChanged) {
				action.Counted = nil
				status = http.StatusConflict
			}
		}
	}
	if action.Kind == "close" && status == http.StatusUnprocessableEntity && action.Counted != nil &&
		repository.CheckDrawerCounts(drawer, action) == nil {
		reviewing = true
	}
	view := drawerView(drawer, today, loc, action, reviewing && (status == http.StatusOK || action.Kind == "close"), businessCurrency(r))
	view.Error = message
	if o, ok := h.store.(interface {
		CashOpening(context.Context, int) (repository.CashOpening, error)
	}); ok {
		// The opening adjustment was confirmed, and cash for days before the
		// first drawer day changed since: say so here, where the owner works
		// every day, not only on the opening page (#1657).
		state, err := o.CashOpening(r.Context(), acct.Workspace.ID)
		switch {
		case err == nil && state.Adjusted && state.HistoryCents != 0:
			off := state.HistoryCents
			if off < 0 {
				off = -off
			}
			view.OpeningOff, view.OpeningMore = businessCurrency(r).Cents(off), state.HistoryCents > 0
		case err != nil && !errors.Is(err, repository.ErrOpeningNoAnchor):
			log.Printf("read cash opening: %v", err)
		}
	}
	switch action.Kind {
	case "open":
		view.OpeningInput = r.PostForm.Get("amount")
	case "paid_in", "paid_out":
		view.MovementInput, view.MovementNote = r.PostForm.Get("amount"), action.Note
	}
	h.renderer.RenderStatus(w, status, "cash_drawer", &render.RenderData{
		Account: accountBar(acct), Title: "Cash drawer", Description: "Count and reconcile tenders",
		Page: "cash-drawer", CashDrawer: view,
	})
}

var drawerAmountPattern = regexp.MustCompile(`^-?[0-9]{1,10}(\.[0-9]{1,2})?$`)

func drawerCents(value string) (int64, bool) {
	value = strings.TrimSpace(value)
	if !drawerAmountPattern.MatchString(value) {
		return 0, false
	}
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(value, "-"), ".")
	major, _ := strconv.ParseInt(whole, 10, 64)
	minor, _ := strconv.ParseInt((fraction + "00")[:2], 10, 64)
	cents := major*100 + minor
	if strings.HasPrefix(value, "-") {
		cents = -cents
	}
	return cents, true
}

func drawerAction(r *http.Request) (domain.DrawerAction, error) {
	a := domain.DrawerAction{
		Kind: r.PostForm.Get("action"), Token: r.PostForm.Get("token"), Review: r.PostForm.Get("review"),
		Note: strings.TrimSpace(r.PostForm.Get("note")),
	}
	if a.Kind != "close" && a.Kind != "review" && a.Kind != "edit-counts" {
		typed, err := typedMoney(r, r.PostForm.Get("amount"))
		if err != nil {
			return a, err
		}
		cents, ok := drawerCents(typed)
		if !ok {
			return a, repository.ErrDrawerAmount
		}
		a.Cents = cents
		return a, nil
	}
	a.Counted = make(map[string]int64)
	var countErr error
	for _, m := range domain.PaymentMethods {
		values := r.PostForm["counted-"+m.Key]
		if len(values) == 0 {
			continue
		}
		if len(values) == 1 && strings.TrimSpace(values[0]) == "" {
			continue
		}
		typed, err := typedMoney(r, values[0])
		if err != nil {
			countErr = err
			continue
		}
		cents, ok := drawerCents(typed)
		if !ok || len(values) != 1 {
			countErr = repository.ErrDrawerCounts
			continue
		}
		a.Counted[m.Key] = cents
	}
	return a, countErr
}

func drawerView(d domain.CashDrawer, today time.Time, loc *time.Location, action domain.DrawerAction, reviewing bool, cur currency.Currency) render.CashDrawerView {
	money := func(amount int64) string { return cur.Format(domain.Dollars(amount)) }
	v := render.CashDrawerView{
		Day: d, Date: d.Date.Format(time.DateOnly), DateLabel: d.Date.Format("Monday, Jan 2, 2006"),
		Today: today.Format(time.DateOnly), Location: loc.String(), Reviewing: reviewing,
		Opened: !d.OpenedAt.IsZero(), Closed: !d.ClosedAt.IsZero(), Token: newFormToken(),
		Opening: money(d.OpeningCents), PaidIn: money(d.CashPaidIn), PaidOut: money(d.CashPaidOut),
	}
	if action.Kind == "close" || action.Kind == "review" || action.Kind == "edit-counts" {
		v.SubmittedNote = action.Note
	}
	if previous := d.Date.AddDate(0, 0, -1); previous.Year() > 0 {
		v.PreviousDate = previous.Format(time.DateOnly)
	}
	if d.Date.Before(today) {
		v.NextDate = d.Date.AddDate(0, 0, 1).Format(time.DateOnly)
	}
	if v.Opened {
		v.OpeningTime = d.OpenedAt.In(loc).Format("Jan 2, 2006, 3:04 PM MST")
	}
	if v.Closed {
		v.ClosedTime = d.ClosedAt.In(loc).Format("Jan 2, 2006, 3:04 PM MST")
	}
	for _, t := range d.Tenders {
		required := t.Method == domain.PayCash || t.Receipts != 0 || t.Refunds != 0
		if t.Method == domain.PayCash {
			v.ExpectedCash = money(t.Expected)
		}
		counted, hasInput := action.Counted[t.Method]
		if reviewing {
			if !required && counted == 0 {
				continue
			}
			t.Counted = counted
		}
		row := render.CashDrawerTender{
			Required: required, Key: t.Method, Name: domain.PaymentMethodLabel(t.Method),
			Expected: money(t.Expected), Receipts: money(t.Receipts), Refunds: money(t.Refunds),
			Counted: money(t.Counted), Diff: "Balanced",
		}
		if difference := t.Counted - t.Expected; v.Closed || reviewing {
			switch {
			case difference < 0:
				row.Diff = money(-difference) + " short"
			case difference > 0:
				row.Diff = money(difference) + " over"
			}
			v.HasVariance = v.HasVariance || difference != 0
		}
		if hasInput {
			row.Input = domain.DecimalString(counted)
		}
		if !v.Closed && !reviewing && !required {
			v.UnusedTenders = append(v.UnusedTenders, row)
			v.ShowUnused = v.ShowUnused || hasInput
		} else {
			v.Tenders = append(v.Tenders, row)
		}
	}
	for _, s := range d.Sources {
		row := render.CashDrawerSource{
			InvoiceID: s.InvoiceID, Invoice: fmt.Sprintf("INV-%04d", s.Number),
			Kind: "Payment", ID: s.PaymentID, Method: domain.PaymentMethodLabel(s.Method), Amount: money(s.Cents),
		}
		if s.ReversalID != 0 {
			row.Kind, row.ID = "Reversal", s.ReversalID
		}
		v.Sources = append(v.Sources, row)
	}
	for _, m := range d.Movements {
		kind := "Paid in"
		if m.Kind == "paid_out" {
			kind = "Paid out"
		}
		v.Movements = append(v.Movements, render.CashDrawerMovement{
			Kind: kind, Amount: money(m.Cents), Reason: m.Reason, By: m.RecordedBy,
			When: m.RecordedAt.In(loc).Format("Jan 2, 3:04 PM MST"),
		})
	}
	return v
}
