package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/domain"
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

// fakeTourDB answers the tour's read with fixed flags and counts writes.
type fakeTourDB struct {
	hasSale bool
	execs   int
}

type fakeTourRow struct{ vals []bool }

func (r fakeTourRow) Scan(dest ...any) error {
	if len(dest) != len(r.vals) {
		return errors.New("unexpected column count")
	}
	for i, d := range dest {
		*(d.(*bool)) = r.vals[i]
	}
	return nil
}

func (f *fakeTourDB) QueryRow(context.Context, string, ...any) pgx.Row {
	// started, skipped, product, sale, order, report seen, new business
	return fakeTourRow{[]bool{true, false, true, f.hasSale, f.hasSale, false, true}}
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
