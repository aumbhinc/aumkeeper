package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// #1177: the tour tells an owner where they are, and stays out of the way of
// a business that has been running for a while.
func TestFirstSaleTourView(t *testing.T) {
	cases := []struct {
		name    string
		in      repository.FirstSaleTour
		nilView bool
		state   string
		done    int
		next    int
	}{
		{"older business that never used it", repository.FirstSaleTour{HasProduct: true, HasSale: true}, true, "", 0, 0},
		{"already sells and never saw the tour", repository.FirstSaleTour{NewBusiness: true, HasProduct: true, HasSale: true}, true, "", 0, 0},
		{"new business, nothing yet", repository.FirstSaleTour{NewBusiness: true}, false, "active", 0, 0},
		{"rings up open orders and never saw the tour", repository.FirstSaleTour{NewBusiness: true, HasProduct: true, HasOrder: true}, true, "", 0, 0},
		{"open order is not a completed sale", repository.FirstSaleTour{Started: true, NewBusiness: true, HasProduct: true, HasOrder: true}, false, "active", 1, 1},
		{"product added", repository.FirstSaleTour{NewBusiness: true, HasProduct: true}, false, "active", 1, 1},
		{"sale rung, not yet looked at", repository.FirstSaleTour{Started: true, NewBusiness: true, HasProduct: true, HasSale: true}, false, "active", 2, 2},
		{"report seen before any sale does not count", repository.FirstSaleTour{NewBusiness: true, HasProduct: true, ReportSeen: true}, false, "active", 1, 1},
		{"all three", repository.FirstSaleTour{Started: true, NewBusiness: true, HasProduct: true, HasSale: true, ReportSeen: true}, false, "done", 3, 0},
		{"finished and closed", repository.FirstSaleTour{Started: true, Skipped: true, NewBusiness: true, HasProduct: true, HasSale: true, ReportSeen: true}, true, "", 0, 0},
		{"skipped keeps its place", repository.FirstSaleTour{Started: true, Skipped: true, HasProduct: true}, false, "skipped", 1, 1},
		{"sale but no active product, never saw the tour", repository.FirstSaleTour{NewBusiness: true, HasSale: true}, true, "", 0, 0},
		{"sale but no active product keeps step 1", repository.FirstSaleTour{Started: true, NewBusiness: true, HasSale: true}, false, "active", 2, 2},
		{"order but no active product keeps step 1", repository.FirstSaleTour{Started: true, NewBusiness: true, HasOrder: true, DraftProduct: 7}, false, "active", 1, 1},
		{"started older business shows", repository.FirstSaleTour{Started: true}, false, "active", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := firstSaleTourView(c.in)
			if c.nilView {
				if v != nil {
					t.Fatalf("view = %+v, want none", v)
				}
				return
			}
			if v == nil {
				t.Fatal("no view")
			}
			if v.State != c.state || v.Done != c.done || v.Next != c.next || v.Active != (c.state == "active") {
				t.Errorf("state=%q done=%d next=%d active=%v, want %q %d %d", v.State, v.Done, v.Next, v.Active, c.state, c.done, c.next)
			}
		})
	}
}

// #1328: the product from the onboarding photo has no stock, and the counter
// refuses an out-of-stock product. Step 1 sends the owner to its stock form
// instead of ticking and sending them to a sale they can't ring up.
func TestFirstSaleTourStockStep(t *testing.T) {
	unstocked := repository.FirstSaleTour{NewBusiness: true, HasProduct: true, StockProduct: 42}
	v := firstSaleTourView(unstocked)
	if v == nil {
		t.Fatal("no view")
	}
	first := v.Steps[0]
	if first.Done || first.Href != "/products/42#stock" || first.Label != stockFirstLabel {
		t.Errorf("step 1 = %+v, want the stock form of product 42, not done", first)
	}
	if v.Done != 0 || v.Next != 0 || v.State != "active" {
		t.Errorf("done=%d next=%d state=%q, want 0 0 active", v.Done, v.Next, v.State)
	}

	// Once a sale exists, selling the last unit doesn't undo step 1.
	sold := unstocked
	sold.Started, sold.HasSale = true, true
	v = firstSaleTourView(sold)
	if v == nil || !v.Steps[0].Done || v.Steps[0].Href != "/addproduct?next=order" || v.Done != 2 {
		t.Fatalf("after a sale = %+v, want steps 1 and 2 done", v)
	}
	if _, ok := stockFirstHref(sold); ok {
		t.Error("stock step offered after a sale")
	}

	// Nor does an open order that took the last unit, such as an online
	// pickup or a pay-later sale (review of #1329).
	open := unstocked
	open.Started, open.HasOrder = true, true
	v = firstSaleTourView(open)
	if v == nil || !v.Steps[0].Done || v.Done != 1 || v.Next != 1 {
		t.Fatalf("after an open order = %+v, want step 1 done and step 2 next", v)
	}
	if _, ok := stockFirstHref(open); ok {
		t.Error("stock step offered after an open order")
	}
}

// #1329: with only a draft, step 1 and the first-sale card both go to its
// review, never to New sale; with no draft either, to the add-product page.
func TestFirstSaleDraftOnly(t *testing.T) {
	for _, c := range []struct {
		name        string
		in          repository.FirstSaleTour
		href, label string
	}{
		{"draft", repository.FirstSaleTour{NewBusiness: true, DraftProduct: 7}, "/start/review?id=7", reviewDraftLabel},
		{"nothing for sale", repository.FirstSaleTour{NewBusiness: true}, "/addproduct?next=order", "Add your first product"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := &render.DashboardView{FirstSaleShow: true, FirstSaleHref: "/addorder", FirstSaleLabel: firstSaleLabel}
			firstSaleCard(v, c.in)
			if v.FirstSaleHref != c.href || v.FirstSaleLabel != c.label {
				t.Errorf("card = %q %q, want %q %q", v.FirstSaleHref, v.FirstSaleLabel, c.href, c.label)
			}
			first := firstSaleTourView(c.in).Steps[0]
			if first.Done || first.Href != c.href || first.Label != c.label {
				t.Errorf("step 1 = %+v, want %q %q, not done", first, c.href, c.label)
			}
		})
	}
}

// fakeTourDB answers the tour's read with fixed flags and counts writes.
type fakeTourDB struct {
	hasSale bool
	execs   int
}

type fakeTourRow struct{ vals []any }

func (r fakeTourRow) Scan(dest ...any) error {
	if len(dest) != len(r.vals) {
		return errors.New("unexpected column count")
	}
	for i, d := range dest {
		switch d := d.(type) {
		case *bool:
			*d = r.vals[i].(bool)
		case *int:
			*d = r.vals[i].(int)
		default:
			return errors.New("unexpected column type")
		}
	}
	return nil
}

func (f *fakeTourDB) QueryRow(context.Context, string, ...any) pgx.Row {
	// started, skipped, product, product to stock, draft, sale, order, report seen, new business
	return fakeTourRow{[]any{true, false, true, 0, 0, f.hasSale, f.hasSale, false, true}}
}

func (f *fakeTourDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	f.execs++
	return pgconn.CommandTag{}, nil
}

// The "see your sale" step cannot be ticked by posting to it before a sale
// exists: the owner is just sent to the sales list.
func TestTourReportNeedsASale(t *testing.T) {
	for _, c := range []struct {
		name    string
		hasSale bool
		execs   int
	}{{"no sale yet", false, 0}, {"sale exists", true, 1}} {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeTourDB{hasSale: c.hasSale}
			h := &FirstSaleTourHandler{Tours: repository.NewFirstSaleTourRepository(fake)}
			acct := domain.Account{User: domain.User{ID: 1}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
			req := httptest.NewRequest(http.MethodPost, TourReportPath, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), acct)))
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/orders" {
				t.Fatalf("%d to %q, want 303 to /orders", rec.Code, rec.Header().Get("Location"))
			}
			if fake.execs != c.execs {
				t.Errorf("%d writes, want %d", fake.execs, c.execs)
			}
		})
	}
}
