package handlers

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// usAmounts records how each form of a US business reads an amount (#1337).
// The columns disagree with each other. That is how the forms behave now, and
// this table is here so that a change to any of them is on purpose. "no" is
// refused, "blank" is left out, and the drawer, purchase and review columns
// are whole cents.
//
//	purchase  purchase order costs, bills and payments (poParseCents)
//	money     wage and online price (parseMoney)
//	product   product and pack prices (amount)
//	optional  wholesale price and delivery cost (optAmount)
//	drawer    cash drawer (drawerCents)
//	review    prices on /review-business (parseReferencePrice)
//	add       the add-product form (productFromForm)
//	ledger    a ledger entry (LedgerHandler), after its service's checks
var usAmounts = []struct{ in, purchase, money, product, optional, drawer, review, add, ledger string }{
	{"", "no", "0", "0", "blank", "no", "blank", "0", "no"},
	{"0", "0", "0", "0", "0", "0", "0", "0", "no"},
	{"12", "1200", "12", "12", "12", "1200", "1200", "12", "12"},
	{"12.5", "1250", "12.5", "12.5", "12.5", "1250", "1250", "12.5", "12.5"},
	{"$12.50", "1250", "12.5", "12.5", "12.5", "no", "no", "12.5", "12.5"},
	{"$ 12.50", "no", "no", "12.5", "12.5", "no", "no", "no", "no"},
	{"$$12.50", "no", "no", "12.5", "12.5", "no", "no", "no", "12.5"},
	{"12.50$", "no", "no", "12.5", "12.5", "no", "no", "no", "12.5"},
	{"1,234.56", "123456", "no", "1234.56", "1234.56", "no", "no", "no", "1234.56"},
	{"1,23,456.50", "12345650", "no", "123456.5", "123456.5", "no", "no", "no", "123456.5"},
	{"1,2,3", "12300", "no", "123", "123", "no", "no", "no", "123"},
	{"1 234", "no", "no", "1234", "1234", "no", "no", "no", "no"},
	{"-3", "no", "no", "-3", "-3", "-300", "no", "-3", "no"},
	{"-$3", "no", "no", "-3", "-3", "no", "no", "no", "no"},
	{"$-3", "no", "no", "-3", "-3", "no", "no", "-3", "no"},
	{"-0", "no", "-0", "no", "no", "0", "no", "-0", "no"},
	{"+3", "no", "3", "3", "3", "no", "no", "3", "3"},
	{".5", "no", "0.5", "0.5", "0.5", "no", "no", "0.5", "0.5"},
	{"5.", "no", "5", "5", "5", "no", "500", "5", "5"},
	{"1.234", "no", "1.234", "1.234", "1.234", "no", "no", "1.234", "1.23"},
	{"1e3", "no", "1000", "1000", "1000", "no", "no", "1000", "1000"},
	{"1_000", "no", "1000", "1000", "1000", "no", "no", "1000", "1000"},
	{"NaN", "no", "no", "no", "no", "no", "no", "NaN", "no"},
	{"Inf", "no", "no", "no", "no", "no", "no", "+Inf", "no"},
	{"$", "no", "0", "0", "0", "no", "no", "no", "no"},
	{",", "no", "no", "0", "0", "no", "no", "no", "no"},
	{"12345678", "1234567800", "12345678", "12345678", "12345678", "1234567800", "no", "12345678", "12345678"},
	{"12.50 USD", "no", "no", "no", "no", "no", "no", "no", "no"},
	{"USD 12.50", "no", "no", "no", "no", "no", "no", "no", "no"},
	{"Rs 50", "no", "no", "no", "no", "no", "no", "no", "no"},
	{"रु 50", "no", "no", "no", "no", "no", "no", "no", "no"},
	{"१२", "no", "no", "no", "no", "no", "no", "no", "no"},
	{"€5", "no", "no", "no", "no", "no", "no", "no", "no"},
	{"abc", "no", "no", "no", "no", "no", "no", "no", "no"},
}

func shownFloat(v float64, ok bool) string {
	if !ok {
		return "no"
	}
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func shownCents(v int64, ok bool) string {
	if !ok {
		return "no"
	}
	return strconv.FormatInt(v, 10)
}

func TestUSAmountsAreReadAsBefore(t *testing.T) {
	rnd := featureRenderer(t)
	for _, tc := range usAmounts {
		check := func(form, got, want string) {
			t.Helper()
			if got != want {
				t.Errorf("%s reads %q as %s, want %s", form, tc.in, got, want)
			}
		}
		check("purchase", shownCents(poParseCents(tc.in)), tc.purchase)
		check("money", shownFloat(parseMoney(tc.in)), tc.money)
		check("product", shownFloat(amount(tc.in)), tc.product)
		opt := "blank"
		if v, ok := optAmount(tc.in); !ok {
			opt = "no"
		} else if v != nil {
			opt = shownFloat(*v, true)
		}
		check("optional", opt, tc.optional)
		check("drawer", shownCents(drawerCents(tc.in)), tc.drawer)
		review := "blank"
		if v, ok := parseReferencePrice(tc.in); !ok {
			review = "no"
		} else if v != nil {
			review = shownCents(*v, true)
		}
		check("review", review, tc.review)
		p, errs := productFromForm(render.ProductFormData{Price: tc.in})
		check("add", shownFloat(p.Price, errs["price"] == ""), tc.add)
		check("ledger", ledgerSaves(t, rnd, "USD", tc.in), tc.ledger)
	}
}

type ledgerSpy struct {
	repository.LedgerRepository
	saved *domain.LedgerEntry
}

func (s *ledgerSpy) Create(_ context.Context, e domain.LedgerEntry, _ int) (domain.LedgerEntry, error) {
	s.saved = &e
	return e, nil
}

func (s *ledgerSpy) List(context.Context, int, time.Time, time.Time) ([]domain.LedgerEntry, error) {
	return nil, nil
}

func (s *ledgerSpy) Categories(context.Context, int) ([]string, []string, error) {
	return nil, nil, nil
}

func (s *ledgerSpy) SellsFood(context.Context, int) (bool, error) {
	return false, nil
}

// inBusiness signs a request in as the owner of a business in currency.
func inBusiness(r *http.Request, currency string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), accountKey{}, domain.Account{
		User: domain.User{ID: 1}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 1, Currency: currency}}))
}

func postIn(currency, path string, form url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return inBusiness(r, currency)
}

func postLedger(rnd *render.Renderer, currency, typed string) (*domain.LedgerEntry, *httptest.ResponseRecorder) {
	repo := &ledgerSpy{}
	h := NewLedgerHandler(rnd, services.NewLedgerService(repo, nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, postIn(currency, "/ledger", url.Values{
		"kind": {"expense"}, "date": {"2026-12-01"}, "category": {"Rent"}, "amount": {typed}}))
	return repo.saved, rec
}

func ledgerSaves(t *testing.T, rnd *render.Renderer, currency, typed string) string {
	t.Helper()
	saved, rec := postLedger(rnd, currency, typed)
	if saved == nil {
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("ledger %q: status %d", typed, rec.Code)
		}
		return "no"
	}
	return shownFloat(saved.Amount, true)
}
