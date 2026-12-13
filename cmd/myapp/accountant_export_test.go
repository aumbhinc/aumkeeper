package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TestAccountantExport checks the accountant CSV downloads (#419): totals
// equal the executive report for the same range, including a partial
// payment and a refund (#72); two workspaces with the same dates never mix;
// customer names appear only on request; and only owners and admins can
// download.
func TestAccountantExport(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_accountant_export")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	id := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	// order inserts a fulfilled order with its invoice and returns both ids.
	order := func(ws, cust int64, num int, date string, subtotal, discount, rate, tax float64, status string) (int64, int64) {
		t.Helper()
		total := subtotal - discount + tax
		o := id(`INSERT INTO orders (workspace_id, customer_id, number, order_date, subtotal, discount, tax_rate, tax, total, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`, ws, cust, num, date, subtotal, discount, rate, tax, total, status)
		i := id(`INSERT INTO invoices (workspace_id, order_id, number, issue_date, due_date, amount)
			VALUES ($1, $2, $3, $4, $4, $5) RETURNING id`, ws, o, num, date, total)
		return o, i
	}
	pay := func(ws, inv int64, date string, amount float64, method string) int64 {
		t.Helper()
		return id(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, ws, inv, date, amount, method)
	}
	refund := func(o, payment int64, date string, netCents, taxCents int64, method string) {
		t.Helper()
		r := id(`INSERT INTO sale_reversals (order_id, token, confirmation, kind, reversal_date, reason, actor_email, net_cents, tax_cents)
			VALUES ($1, $2, repeat('a', 64), 'refund', $3, 'Returned', 'owner@example.com', $4, $5) RETURNING id`,
			o, fmt.Sprint("t", payment), date, netCents, taxCents)
		exec(`INSERT INTO sale_reversal_tenders (reversal_id, payment_id, method, amount_cents) VALUES ($1, $2, $3, $4)`,
			r, payment, method, netCents+taxCents)
	}

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	wsA, wsB := int64(owner.Workspace.ID), int64(other.Workspace.ID)

	// Workspace A, November 2026.
	ada := id(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Ada', 'Lovelace') RETURNING id`, wsA)
	evil := id(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, '=HYPERLINK("x")', '') RETURNING id`, wsA)
	_, inv1 := order(wsA, ada, 1, "2026-11-03", 100, 10, 8.25, 7.43, "fulfilled")
	pay(wsA, inv1, "2026-11-03", 50, domain.PayCash) // partial payment
	pay(wsA, inv1, "2026-11-10", 20, domain.PayCard) // still owes 27.43
	o2, inv2 := order(wsA, evil, 2, "2026-11-05", 40, 0, 0, 0, "fulfilled")
	p2 := pay(wsA, inv2, "2026-11-05", 40, domain.PayCard)
	refund(o2, p2, "2026-11-12", 1500, 0, domain.PayCard)
	order(wsA, ada, 3, "2026-11-06", 999, 0, 0, 0, "open")      // not a sale yet
	order(wsA, ada, 4, "2026-10-30", 500, 0, 0, 0, "fulfilled") // before the range
	// Workspace B: same dates and numbers, different amounts and customer.
	bea := id(`INSERT INTO customers (workspace_id, first_name, last_name) VALUES ($1, 'Bea', 'Other') RETURNING id`, wsB)
	_, invB := order(wsB, bea, 1, "2026-11-03", 7000, 0, 5, 350, "fulfilled")
	pay(wsB, invB, "2026-11-03", 7350, domain.PayZelle)

	h := handlers.NewAccountantExportHandler(pool)
	download := func(acct domain.Account, query string) (int, [][]string, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/executive/export.csv?"+query, nil))
		if rec.Code != http.StatusOK {
			return rec.Code, nil, rec.Body.String()
		}
		r := csv.NewReader(strings.NewReader(rec.Body.String()))
		r.FieldsPerRecord = -1
		rows, err := r.ReadAll()
		if err != nil {
			t.Fatalf("parse CSV: %v\n%s", err, rec.Body.String())
		}
		return rec.Code, rows, rec.Body.String()
	}
	// cell finds the row whose Type column is typ and returns column col.
	cell := func(rows [][]string, typ, col string) string {
		t.Helper()
		ci := -1
		for i, name := range rows[0] {
			if name == col {
				ci = i
			}
		}
		for _, r := range rows[1:] {
			if r[1] == typ && ci >= 0 {
				return r[ci]
			}
		}
		t.Fatalf("no %q row with column %q in %v", typ, col, rows)
		return ""
	}

	from, to := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	reports := services.NewReportService(repository.NewReportRepository(repository.New(pool)), time.UTC)
	want, err := reports.Executive(ctx, owner.Workspace.ID, from, to)
	if err != nil {
		t.Fatal(err)
	}
	usd := func(v float64) string { return fmt.Sprintf("%.2f", v) }
	const rangeQ = "from=2026-11-01&to=2026-11-30"

	t.Run("sales reconcile with the executive report", func(t *testing.T) {
		code, rows, body := download(owner, "kind=sales&"+rangeQ)
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, body)
		}
		// Header, two sales, one refund, the total and two tax-rate rows.
		if len(rows) != 7 {
			t.Fatalf("got %d rows, want 7:\n%s", len(rows), body)
		}
		if got := cell(rows, "Total", "Net sales"); got != usd(want.Sales) {
			t.Errorf("net sales %s, executive report %s", got, usd(want.Sales))
		}
		if got := cell(rows, "Total", "Tax"); got != usd(want.SalesTax) {
			t.Errorf("tax %s, executive report %s", got, usd(want.SalesTax))
		}
		if want.Sales != 115 || want.SalesTax != 7.43 {
			t.Errorf("fixture: executive sales %v tax %v, want 115 and 7.43", want.Sales, want.SalesTax)
		}
		if got := cell(rows, "Refund", "Net sales"); got != "-15.00" {
			t.Errorf("refund net %s, want -15.00", got)
		}
		if got := cell(rows, "Refund", "Paid by"); got != "Card" {
			t.Errorf("refund paid by %q, want Card", got)
		}
		if got := cell(rows, "Sale", "Paid by"); got != "Card; Cash" {
			t.Errorf("first sale paid by %q, want Card; Cash", got)
		}
		if got := cell(rows, "Sale", "Discount"); got != "10.00" {
			t.Errorf("first sale discount %s, want 10.00", got)
		}
		if !strings.Contains(body, "Tax at rate,,,,,90.00,8.250,7.43,97.43") {
			t.Errorf("missing the 8.250%% tax-rate total:\n%s", body)
		}
		if strings.Contains(body, "Customer") || strings.Contains(body, "Ada") || strings.Contains(body, "HYPERLINK") {
			t.Errorf("customer names without opting in:\n%s", body)
		}
	})

	t.Run("payments reconcile with net collections", func(t *testing.T) {
		code, rows, body := download(owner, "kind=payments&"+rangeQ)
		if code != http.StatusOK {
			t.Fatalf("status %d: %s", code, body)
		}
		// Header, three payments, one refund, the total.
		if len(rows) != 6 {
			t.Fatalf("got %d rows, want 6:\n%s", len(rows), body)
		}
		if got := cell(rows, "Total", "Amount"); got != usd(want.Collected) || got != "95.00" {
			t.Errorf("payments total %s, executive collected %s, want 95.00", got, usd(want.Collected))
		}
		if got := cell(rows, "Refund", "Amount"); got != "-15.00" {
			t.Errorf("refund %s, want -15.00", got)
		}
	})

	t.Run("names only on request, and escaped", func(t *testing.T) {
		_, _, body := download(owner, "kind=sales&names=1&"+rangeQ)
		if !strings.Contains(body, "Ada Lovelace") {
			t.Errorf("names=1 should include customer names:\n%s", body)
		}
		if strings.Contains(body, ",=HYPERLINK") || strings.Contains(body, `,"=HYPERLINK`) {
			t.Errorf("a formula-looking name must be escaped:\n%s", body)
		}
	})

	t.Run("workspaces never mix", func(t *testing.T) {
		for _, kind := range []string{"sales", "payments"} {
			_, _, a := download(owner, "kind="+kind+"&names=1&"+rangeQ)
			if strings.Contains(a, "Bea") || strings.Contains(a, "7000") || strings.Contains(a, "Zelle") {
				t.Errorf("%s: workspace A's export has workspace B's rows:\n%s", kind, a)
			}
			_, _, b := download(other, "kind="+kind+"&names=1&"+rangeQ)
			if strings.Contains(b, "Ada") || strings.Contains(b, "HYPERLINK") || strings.Contains(b, "Cash") {
				t.Errorf("%s: workspace B's export has workspace A's rows:\n%s", kind, b)
			}
		}
	})

	t.Run("owners and admins only", func(t *testing.T) {
		member, admin := owner, owner
		member.Role, admin.Role = domain.RoleMember, domain.RoleAdmin
		if code, _, _ := download(member, "kind=sales&"+rangeQ); code != http.StatusForbidden {
			t.Errorf("member got %d, want 403", code)
		}
		if code, _, _ := download(admin, "kind=sales&"+rangeQ); code != http.StatusOK {
			t.Errorf("admin got %d, want 200", code)
		}
	})

	t.Run("the Reports page offers the downloads to owners only", func(t *testing.T) {
		page := handlers.NewExecutiveHandler(render.NewRenderer(loadTemplates(t), false), reports)
		get := func(acct domain.Account, on bool) string {
			rec := httptest.NewRecorder()
			asAccount(acct, page.WithAccountantExport(on)).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/executive?"+rangeQ, nil))
			return rec.Body.String()
		}
		member := owner
		member.Role = domain.RoleMember
		if body := get(owner, true); !strings.Contains(body, `action="/executive/export.csv"`) || !strings.Contains(body, `value="2026-11-01"`) {
			t.Error("owner should see the download form for the chosen range")
		}
		if strings.Contains(get(member, true), "/executive/export.csv") {
			t.Error("members must not see the download form")
		}
		if strings.Contains(get(owner, false), "/executive/export.csv") {
			t.Error("the form must disappear when the export is turned off")
		}
	})

	t.Run("bad requests", func(t *testing.T) {
		for _, q := range []string{"kind=sales", "kind=sales&from=2026-11-30&to=2026-11-01", "kind=sales&from=2025-01-01&to=2026-11-30", "kind=other&" + rangeQ} {
			if code, _, _ := download(owner, q); code != http.StatusBadRequest {
				t.Errorf("%s: got %d, want 400", q, code)
			}
		}
	})
}
