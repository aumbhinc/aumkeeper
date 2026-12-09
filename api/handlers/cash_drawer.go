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

	"aumkeeper/internal/config"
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
	if !ok || !acct.CanManageTeam() {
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
	status := http.StatusOK
	switch r.Method {
	case http.MethodGet:
		if date := r.URL.Query().Get("date"); date != "" {
			var err error
			day, err = time.Parse(time.DateOnly, date)
			if err != nil || day.After(today) {
				http.Error(w, "Choose the current business date or a previous date.", http.StatusBadRequest)
				return
			}
		}
	case http.MethodPost:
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
		if err == nil {
			err = h.store.Record(r.Context(), acct.Workspace.ID, acct.User.ID, day, action)
		}
		switch {
		case err == nil:
			http.Redirect(w, r, "/cash-drawer?date="+day.Format(time.DateOnly), http.StatusSeeOther)
			return
		case errors.Is(err, repository.ErrDrawerRole):
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		case errors.Is(err, repository.ErrDrawerChanged):
			action.Counted = nil
			message, status = err.Error(), http.StatusConflict
		case errors.Is(err, repository.ErrDrawerClosed), errors.Is(err, repository.ErrDrawerNotOpen),
			errors.Is(err, repository.ErrDrawerCounts), errors.Is(err, repository.ErrDrawerNote),
			errors.Is(err, repository.ErrDrawerAlreadyOpen),
			errors.Is(err, repository.ErrDrawerAmount):
			message, status = err.Error(), http.StatusUnprocessableEntity
		default:
			log.Printf("record cash drawer: %v", err)
			http.Error(w, "The cash drawer could not be saved.", http.StatusInternalServerError)
			return
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	drawer, err := h.store.Read(r.Context(), acct.Workspace.ID, day)
	if err != nil {
		log.Printf("read cash drawer: %v", err)
		http.Error(w, "The cash drawer could not be loaded.", http.StatusInternalServerError)
		return
	}
	view := drawerView(drawer, today, loc, action)
	view.Error = message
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
	if a.Kind != "close" {
		cents, ok := drawerCents(r.PostForm.Get("amount"))
		if !ok {
			return a, repository.ErrDrawerAmount
		}
		a.Cents = cents
		return a, nil
	}
	a.Counted = make(map[string]int64)
	for _, m := range domain.PaymentMethods {
		values := r.PostForm["counted-"+m.Key]
		if len(values) == 0 {
			continue
		}
		if len(values) == 1 && strings.TrimSpace(values[0]) == "" {
			continue
		}
		cents, ok := drawerCents(values[0])
		if !ok || len(values) != 1 {
			return a, repository.ErrDrawerCounts
		}
		a.Counted[m.Key] = cents
	}
	return a, nil
}

func drawerView(d domain.CashDrawer, today time.Time, loc *time.Location, action domain.DrawerAction) render.CashDrawerView {
	money := func(amount int64) string { return render.USD(domain.Dollars(amount)) }
	v := render.CashDrawerView{
		Day: d, Date: d.Date.Format(time.DateOnly), Today: today.Format(time.DateOnly), Location: loc.String(),
		Opened: !d.OpenedAt.IsZero(), Closed: !d.ClosedAt.IsZero(), Token: newFormToken(),
		Opening: money(d.OpeningCents), PaidIn: money(d.CashPaidIn), PaidOut: money(d.CashPaidOut),
		SubmittedNote: action.Note,
	}
	if v.Closed {
		v.ClosedTime = d.ClosedAt.In(loc).Format("Jan 2, 2006, 3:04 PM MST")
	}
	for _, t := range d.Tenders {
		row := render.CashDrawerTender{
			Required: t.Method == domain.PayCash || t.Receipts != 0 || t.Refunds != 0,
			Key:      t.Method, Name: domain.PaymentMethodLabel(t.Method), Expected: money(t.Expected),
			Receipts: money(t.Receipts), Refunds: money(t.Refunds), Counted: money(t.Counted),
			Diff: money(t.Counted - t.Expected),
		}
		if n, ok := action.Counted[t.Method]; ok {
			row.Input = domain.DecimalString(n)
		}
		v.Tenders = append(v.Tenders, row)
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
