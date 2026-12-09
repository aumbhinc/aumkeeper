package repository

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCashDrawerReconcilesAndLocksBusinessDay(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}

	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	ws := newWorkspace(t, ctx, pool, "drawer-owner@example.test")
	other := newWorkspace(t, ctx, pool, "drawer-other@example.test")
	repos := New(pool)
	drawers := NewCashDrawerStore(repos)
	orders := NewOrderRepository(repos)
	actor := domain.User{ID: ws.CreatedBy}
	product, err := NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws.ID, SKU: "DRAWER", Name: "Fixture", Unit: "each", Price: 5, Cost: 3,
		StockQuantity: 30, Status: domain.ProductStatusActive,
	}, actor)
	if err != nil {
		t.Fatal(err)
	}
	sale := func(date time.Time) (domain.Order, error) {
		return orders.CreateSale(ctx, domain.Order{
			WorkspaceID: ws.ID, WalkIn: true, OrderDate: date, Status: domain.OrderStatusOpen, CreatedBy: actor,
			Items: []domain.OrderItem{{ProductID: product.ID, Quantity: 2}},
		}, []domain.InvoicePayment{{Amount: 7, Method: domain.PayCash}, {Amount: 3, Method: domain.PayCard}}, actor.ID, date)
	}
	record := func(date time.Time, action domain.DrawerAction) error {
		t.Helper()
		return drawers.Record(ctx, ws.ID, actor.ID, date, action)
	}
	read := func(workspaceID int, date time.Time) domain.CashDrawer {
		t.Helper()
		d, err := drawers.Read(ctx, workspaceID, date)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	opened := domain.DrawerAction{Kind: "open", Token: "open", Cents: 10_000}
	if err := drawers.Record(ctx, ws.ID, other.CreatedBy, day, opened); !errors.Is(err, ErrDrawerRole) {
		t.Fatalf("cross-tenant open: %v", err)
	}
	if err := record(day, opened); err != nil {
		t.Fatal(err)
	}
	stale := read(ws.ID, day)
	o, err := sale(day)
	if err != nil {
		t.Fatal(err)
	}
	if err := record(day, domain.DrawerAction{Kind: "close", Token: "stale", Review: stale.Review}); !errors.Is(err, ErrDrawerChanged) {
		t.Fatalf("stale close: %v", err)
	}
	o, err = orders.Get(ctx, ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	refund := domain.SaleReversal{Kind: domain.SaleRefund, Date: day, Token: "refund", Reason: "Return", Quote: true,
		Items: map[int]domain.ReturnItem{o.Items[0].ID: {Quantity: 1}}}
	quote, err := orders.ReverseSale(ctx, ws.ID, o.ID, actor, refund)
	if err != nil {
		t.Fatal(err)
	}
	refund.Quote, refund.Confirmation = false, quote.Confirmation
	if _, err = orders.ReverseSale(ctx, ws.ID, o.ID, actor, refund); err != nil {
		t.Fatal(err)
	}

	for _, move := range []domain.DrawerAction{
		{Kind: "paid_in", Token: "in", Cents: 2000, Note: "Change"},
		{Kind: "paid_out", Token: "out", Cents: 1000, Note: "Safe drop"},
	} {
		for range 2 {
			if err := record(day, move); err != nil {
				t.Fatal(err)
			}
		}
	}
	d := read(ws.ID, day)
	cash, card := d.Tenders[0], d.Tenders[1]
	if len(d.Movements) != 2 || len(d.Sources) != 3 ||
		cash.Receipts != 700 || cash.Refunds != 500 || cash.Expected != 11_200 || card.Expected != 300 {
		t.Fatalf("drawer totals %+v", d)
	}
	ledger, err := NewLedgerRepository(repos).List(ctx, ws.ID, day, day)
	if err != nil {
		t.Fatal(err)
	}
	var net int64
	for _, row := range ledger {
		if row.Kind == domain.LedgerIncome {
			net += domain.Cents(row.Amount)
		} else {
			net -= domain.Cents(row.Amount)
		}
	}
	if net != cash.Receipts-cash.Refunds+card.Expected {
		t.Fatalf("sales ledger net = %d", net)
	}
	closing := domain.DrawerAction{Kind: "close", Token: "close", Review: d.Review,
		Counted: map[string]int64{domain.PayCash: 11_150, domain.PayCard: 300}}
	if err := record(day, closing); !errors.Is(err, ErrDrawerNote) {
		t.Fatalf("missing note: %v", err)
	}
	closing.Note = "Fifty cents short"
	for range 2 {
		if err := record(day, closing); err != nil {
			t.Fatal(err)
		}
	}
	saved := read(ws.ID, day)
	if saved.ClosedAt.IsZero() || saved.Note != closing.Note || saved.Tenders[0].Counted-saved.Tenders[0].Expected != -50 {
		t.Fatalf("closed drawer %+v", saved)
	}
	if len(read(other.ID, day).Sources) != 0 {
		t.Fatal("another business saw these receipts")
	}
	if _, err := sale(day); !errors.Is(err, ErrDrawerClosed) {
		t.Fatalf("payment after close: %v", err)
	}
	if err := NewInvoiceRepository(repos).DeletePayment(ctx, ws.ID, o.InvoiceID, o.Payments[0].ID); err == nil {
		t.Fatal("removed a payment on a closed day")
	}
	if _, err := pool.Exec(ctx, "UPDATE cash_drawer_days SET close_record = '{}' WHERE workspace_id = $1", ws.ID); err == nil {
		t.Fatal("closed audit record could be modified")
	}

	next := day.AddDate(0, 0, 1)
	if err := record(next, opened); err != nil {
		t.Fatal(err)
	}
	ready := read(ws.ID, next)
	closeNext := domain.DrawerAction{Kind: "close", Token: "next-close", Review: ready.Review,
		Counted: map[string]int64{domain.PayCash: 10_000}}
	start := make(chan struct{})
	saleResult, closeResult := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, err := sale(next)
		saleResult <- err
	}()
	go func() {
		<-start
		closeResult <- record(next, closeNext)
	}()
	close(start)
	saleErr, closeErr := <-saleResult, <-closeResult
	if !((saleErr == nil && errors.Is(closeErr, ErrDrawerChanged)) ||
		(errors.Is(saleErr, ErrDrawerClosed) && closeErr == nil)) {
		t.Fatalf("sale and close should serialize; sale error %v, close error %v", saleErr, closeErr)
	}
	if err := DeleteWorkspace(ctx, repos, ws.ID, "drawer-owner@example.test"); err != nil {
		t.Fatalf("authorized workspace deletion: %v", err)
	}
	var days int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM cash_drawer_days WHERE workspace_id = $1", ws.ID).Scan(&days); err != nil || days != 0 {
		t.Fatalf("drawer records after workspace deletion = %d, error %v", days, err)
	}

}
