package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"
)

// An invoice moved to an earlier day (#1766) takes its sale, tax and cost
// with it: the old day ends at zero, the new one holds them, totals do not
// change, and voiding it afterwards still clears everything.
func TestSetInvoiceDatesMovesTheBooks(t *testing.T) {
	f := newPOSFixture(t, "redate")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 10); err != nil {
		t.Fatal(err)
	}
	invoices := NewInvoiceRepository(f.repos)
	inv := f.invoiceFor(t, "DESK")
	next := f.day.AddDate(0, 0, 1)
	later := f.day.AddDate(0, 0, 2)
	due := f.day.AddDate(0, 0, 60)
	on := func(day time.Time, code string) (n int64) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `
			SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint FROM accounting_journals j
			JOIN accounting_lines l ON l.workspace_id = j.workspace_id AND l.journal_id = j.id
			JOIN accounting_accounts a ON a.workspace_id = l.workspace_id AND a.id = l.account_id
			WHERE j.workspace_id = $1 AND j.posted AND j.entry_date = $2 AND a.code = $3`, f.ws.ID, day, code).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	codes := []string{"1150", "4090", "2130", "5100", "1160"}
	start := map[string]int64{}
	for _, c := range codes {
		start[c] = on(f.day, c)
	}
	if start["4090"] != -4000 || start["2130"] != -400 || start["5100"] != 1500 {
		t.Fatalf("the invoice posted %v", start)
	}
	books := f.accountTotals(t, f.ws.ID)

	move := func(from, to time.Time, when string) {
		t.Helper()
		if err := invoices.SetDates(ctx, f.ws.ID, inv.ID, to, due, f.actor.ID); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		for _, c := range codes {
			if on(from, c) != 0 || on(to, c) != start[c] {
				t.Errorf("%s: account %s has %d on the old day and %d on the new, want 0 and %d", when, c, on(from, c), on(to, c), start[c])
			}
		}
		f.sameBooks(t, f.ws.ID, books, when)
		for day, want := range map[time.Time]int64{from: 0, to: 400} {
			r, err := TaxByRate(ctx, f.pool, f.ws.ID, day, day)
			if err != nil {
				t.Fatal(err)
			}
			if r.Tax() != want || !r.Balanced() || r.OtherCents != 0 {
				t.Errorf("%s: tax on %s is %d, want %d (unexplained %d)", when, day.Format(time.DateOnly), r.Tax(), want, r.OtherCents)
			}
			for _, rate := range r.Rates {
				if rate.SoldTax != want || rate.ReturnedTax != 0 || rate.ReturnedNet != 0 {
					t.Errorf("%s: %s shows %d tax sold and %d returned, want %d and 0", when, day.Format(time.DateOnly), rate.SoldTax, rate.ReturnedTax, want)
				}
			}
		}
		// A range over every day counts the sale once, with nothing returned.
		all, err := TaxByRate(ctx, f.pool, f.ws.ID, f.day, later)
		if err != nil {
			t.Fatal(err)
		}
		if len(all.Rates) != 1 || all.Rates[0].SoldNet != 4000 || all.Rates[0].SoldTax != 400 || all.Rates[0].ReturnedNet != 0 {
			t.Errorf("%s: the whole range shows %+v", when, all.Rates)
		}
	}
	move(f.day, next, "moved once")
	move(next, later, "moved again")
	move(later, f.day, "moved back")
	journals := f.journalsFor(t, f.ws.ID, "invoice-")
	if err := invoices.SetDates(ctx, f.ws.ID, inv.ID, f.day, due, f.actor.ID); err != nil || f.journalsFor(t, f.ws.ID, "invoice-") != journals {
		t.Fatalf("saving the same dates: %v, %d journals, want %d", err, f.journalsFor(t, f.ws.ID, "invoice-"), journals)
	}
	// Only the due date: the books are not touched.
	if err := invoices.SetDates(ctx, f.ws.ID, inv.ID, f.day, due.AddDate(0, 0, 1), f.actor.ID); err != nil || f.journalsFor(t, f.ws.ID, "invoice-") != journals {
		t.Fatalf("changing the due date: %v", err)
	}

	refused := func(want error, ws, id int, issue time.Time, when string) {
		t.Helper()
		if err := invoices.SetDates(ctx, ws, id, issue, due, f.actor.ID); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", when, err, want)
		}
		if n := f.journalsFor(t, f.ws.ID, "invoice-"); n != journals {
			t.Errorf("%s posted %d journals", when, n-journals)
		}
	}
	refused(ErrInvoiceBeforeOrder, f.ws.ID, inv.ID, f.day.AddDate(0, 0, -1), "before the order")
	refused(ErrNotFound, f.other.ID, inv.ID, next, "another business")
	if _, err := f.pool.Exec(ctx, `INSERT INTO accounting_period_locks (workspace_id, closed_through) VALUES ($1, $2)`, f.ws.ID, f.day); err != nil {
		t.Fatal(err)
	}
	refused(accounting.ErrPeriodClosed, f.ws.ID, inv.ID, next, "out of a closed period")
	if _, err := f.pool.Exec(ctx, `DELETE FROM accounting_period_locks WHERE workspace_id = $1`, f.ws.ID); err != nil {
		t.Fatal(err)
	}

	if err := invoices.SetDates(ctx, f.ws.ID, inv.ID, next, due, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if err := invoices.SetStatus(ctx, f.ws.ID, inv.ID, domain.InvoiceStatusVoid, later); err != nil {
		t.Fatal(err)
	}
	f.sameBooks(t, f.ws.ID, map[string]int64{}, "voided after moving")
	journals = f.journalsFor(t, f.ws.ID, "invoice-")
	refused(ErrStatusChange, f.ws.ID, inv.ID, f.day, "void")

	paid := f.invoiceFor(t, "LAMP")
	if _, err := invoices.AddPayment(ctx, f.ws.ID, paid.ID, domain.InvoicePayment{PaidOn: f.day, Amount: 5, Method: domain.PayOther}, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	journals = f.journalsFor(t, f.ws.ID, "invoice-")
	refused(ErrHasPayments, f.ws.ID, paid.ID, next, "partly paid")
}
