package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// One order is paid once, however many people tap at the same moment
// (#1262, founder condition on #1264): the same form sent many times, many
// tablets showing the same order, and the invoice page taking the money
// while the pickup counter does. Run with -race against PostgreSQL.
func TestPickupPaidHandoffAtTheSameMoment(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_paid_race")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "paid-race-owner@example.test")
	ws := owner.Workspace.ID
	repos := repository.New(pool)
	pickups := repository.NewPickupWorkflowRepository(repos)
	invoices := repository.NewInvoiceRepository(repos)
	day := time.Now().UTC()

	var customer int
	if err := pool.QueryRow(ctx, `INSERT INTO customers (workspace_id, first_name, email, status, price_level)
		VALUES ($1, 'Guest', 'guest@example.test', 'active', 'retail') RETURNING id`, ws).Scan(&customer); err != nil {
		t.Fatal(err)
	}
	number := 0
	readyOrder := func() int {
		t.Helper()
		number++
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date, status, subtotal, total, channel)
			VALUES ($1, $2, $3, CURRENT_DATE, 'open', 12.34, 12.34, 'online_pickup') RETURNING id`, ws, number, customer).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO pickup_workflows (order_id, stage, ready_at, version) VALUES ($1, 'ready', NOW(), 3)`, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	pay := func(order int, key string) (repository.PickupResult, error) {
		return pickups.Transition(ctx, ws, order, repository.PickupAction{Action: "collect", Version: 3, EventKey: key, Actor: owner.User,
			Payment: &repository.PickupPayment{ExpectedCents: 1234, Method: domain.PayCash, Day: day, DueDays: 30}})
	}
	// together starts n calls at once and returns their results.
	together := func(n int, call func(i int) error) []error {
		start, errs := make(chan struct{}), make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = call(i)
			}()
		}
		close(start)
		wg.Wait()
		return errs
	}
	// paidOnce checks the money and the books for one order.
	paidOnce := func(what string, order int) {
		t.Helper()
		var inv, payments, journals int
		var taken, balance int64
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM invoices WHERE order_id = $1)::int,
			       count(p.id)::int, COALESCE(round(sum(p.amount) * 100), 0)::bigint,
			       (SELECT round((amount - amount_paid) * 100)::bigint FROM invoices WHERE order_id = $1),
			       (SELECT count(*) FROM accounting_journals j WHERE j.workspace_id = $2 AND j.source_key LIKE 'invoice-payment:%'
			          AND j.posted)::int
			FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id WHERE i.order_id = $1`, order, ws).
			Scan(&inv, &payments, &taken, &balance, &journals); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if inv != 1 || payments != 1 || taken != 1234 || balance != 0 || journals != number {
			t.Errorf("%s: invoices=%d payments=%d taken=%d cents, still owed=%d, payment journals so far=%d; want 1, 1, 1234, 0, %d",
				what, inv, payments, taken, balance, journals, number)
		}
	}

	// The same form, sent 12 times at once: one payment, 11 repeats.
	order := readyOrder()
	var mu sync.Mutex
	fresh := 0
	for _, err := range together(12, func(int) error {
		res, err := pay(order, "same-form-key-0001")
		if err == nil && !res.Replayed {
			mu.Lock()
			fresh++
			mu.Unlock()
		}
		return err
	}) {
		if err != nil {
			t.Errorf("same form: %v, want success or a repeat", err)
		}
	}
	if fresh != 1 {
		t.Errorf("same form: %d submits recorded a payment, want 1", fresh)
	}
	paidOnce("same form", order)

	// Twelve tablets, each with its own form for the same order.
	order = readyOrder()
	won := 0
	for _, err := range together(12, func(i int) error {
		_, err := pay(order, fmt.Sprintf("tablet-form-key-%04d", i))
		return err
	}) {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, repository.ErrStatusChange):
			t.Errorf("tablets: %v, want ErrStatusChange", err)
		}
	}
	if won != 1 {
		t.Errorf("tablets: %d took the payment, want 1", won)
	}
	paidOnce("tablets", order)

	// The invoice page and the counter take the same money, many times over.
	for round := range 8 {
		order = readyOrder()
		inv, err := invoices.Create(ctx, ws, order, day, day.AddDate(0, 0, 30))
		if err != nil {
			t.Fatal(err)
		}
		errs := together(2, func(i int) error {
			if i == 0 {
				_, err := pay(order, fmt.Sprintf("counter-vs-invoice-%04d", round))
				return err
			}
			_, err := invoices.AddPayment(ctx, ws, inv.ID, domain.InvoicePayment{PaidOn: day, Amount: 12.34, Method: domain.PayCard,
				RequestKey: fmt.Sprintf("invoice-page-%04d", round)}, owner.User.ID)
			return err
		})
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Errorf("round %d: counter %v, invoice page %v; want exactly one to take the money", round, errs[0], errs[1])
		}
		if errs[0] != nil && !errors.Is(errs[0], repository.ErrPickupBalanceChanged) {
			t.Errorf("round %d: counter refused with %v, want ErrPickupBalanceChanged", round, errs[0])
		}
		paidOnce(fmt.Sprintf("counter and invoice page, round %d", round), order)
	}
}
