package main

// Sale drafts from the command assistant (#569, #567) against a real
// database: review, edit, cancel, and confirming exactly once.

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestAssistantSaleDrafts(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "assistant_drafts")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "owner@drafts.example")
	other := newAccount(t, ctx, pool, "owner@other.example")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	products := services.NewProductService(repository.NewProductRepository(repos))
	tea, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: "GT", Name: "Green tea", Unit: "each",
		Price: 4.50, Cost: 1.20, StockQuantity: 10, Status: domain.ProductStatusActive}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	svc := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos), Orders: orders, Products: products}

	stock := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, tea.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ordersWith := func(token string) int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1 AND client_token = $2`, ws, token).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	token := func(id int) string {
		var s string
		if err := pool.QueryRow(ctx, `SELECT client_token FROM assistant_drafts WHERE id = $1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	draft := func(qty int, pay string) services.SalePreview {
		t.Helper()
		pv, err := svc.Save(ctx, ws, owner.User, assistant.SaleDraft{Payment: pay, Lines: []assistant.SaleLine{{ProductID: tea.ID, Name: tea.Name, Quantity: qty}}})
		if err != nil {
			t.Fatal(err)
		}
		return pv
	}
	isStale := func(err error) bool {
		var de *services.DraftError
		return errors.As(err, &de) && de.Stale
	}

	t.Run("preview, edit, confirm once", func(t *testing.T) {
		pv := draft(2, "")
		if pv.Total != 900 || pv.Lines[0].StockBefore != 10 || pv.Lines[0].StockAfter != 8 || pv.CanConfirm {
			t.Fatalf("preview = %+v", pv)
		}
		if len(pv.Missing) != 1 || pv.Missing[0] != "Choose how they paid." {
			t.Fatalf("missing = %v", pv.Missing)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User); err == nil {
			t.Fatal("confirmed without a payment method")
		}
		edited, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		if edited.Version != pv.Version+1 || edited.Total != 1350 || !edited.CanConfirm {
			t.Fatalf("edited = %+v", edited)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User); !isStale(err) {
			t.Fatalf("confirming the old version: %v", err)
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash"}); !isStale(err) {
			t.Fatalf("editing the old version: %v", err)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, edited.Version, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		if done.Status != repository.DraftPosted || done.OrderID == 0 || done.OrderHref == "" {
			t.Fatalf("posted = %+v", done)
		}
		again, err := svc.Confirm(ctx, ws, pv.ID, edited.Version, owner.User)
		if err != nil || again.OrderID != done.OrderID {
			t.Fatalf("second confirm: %+v %v", again, err)
		}
		if n := ordersWith(token(pv.ID)); n != 1 {
			t.Fatalf("%d orders", n)
		}
		if s := stock(); s != 7 {
			t.Fatalf("stock = %d, want 7", s)
		}
		if _, err := svc.Cancel(ctx, ws, pv.ID, edited.Version); err == nil {
			t.Fatal("cancelled a posted draft")
		}
	})

	t.Run("concurrent confirmations place one sale", func(t *testing.T) {
		before := stock()
		pv := draft(1, "card")
		var wg sync.WaitGroup
		ids := make([]int, 8)
		errs := make([]error, 8)
		for i := range ids {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				r, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User)
				ids[i], errs[i] = r.OrderID, err
			}(i)
		}
		wg.Wait()
		var first int
		for i, err := range errs {
			if err != nil {
				t.Fatalf("confirm %d: %v", i, err)
			}
			if first == 0 {
				first = ids[i]
			}
			if ids[i] != first {
				t.Fatalf("different orders: %v", ids)
			}
		}
		if n := ordersWith(token(pv.ID)); n != 1 {
			t.Fatalf("%d orders", n)
		}
		if s := stock(); s != before-1 {
			t.Fatalf("stock %d, want %d", s, before-1)
		}
	})

	t.Run("interrupted confirmation resumes", func(t *testing.T) {
		pv := draft(1, "cash")
		// A confirmation that locked the draft and then lost its connection.
		if _, err := repository.NewAssistantDrafts(repos).Claim(ctx, ws, pv.ID, pv.Version); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash"}); !isStale(err) {
			t.Fatalf("edited a draft being posted: %v", err)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User)
		if err != nil || done.Status != repository.DraftPosted {
			t.Fatalf("resume: %+v %v", done, err)
		}
		if n := ordersWith(token(pv.ID)); n != 1 {
			t.Fatalf("%d orders", n)
		}
	})

	t.Run("cancel leaves records unchanged", func(t *testing.T) {
		before := stock()
		pv := draft(1, "cash")
		c, err := svc.Cancel(ctx, ws, pv.ID, pv.Version)
		if err != nil || c.Status != repository.DraftCancelled || c.CanConfirm {
			t.Fatalf("cancel: %+v %v", c, err)
		}
		if _, err := svc.Cancel(ctx, ws, pv.ID, pv.Version); err != nil {
			t.Fatalf("cancel twice: %v", err)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User); err == nil {
			t.Fatal("confirmed a cancelled draft")
		}
		if n := ordersWith(token(pv.ID)); n != 0 || stock() != before {
			t.Fatalf("cancel changed records: %d orders, stock %d", n, stock())
		}
	})

	t.Run("price change after review", func(t *testing.T) {
		pv := draft(1, "cash")
		if _, err := pool.Exec(ctx, `UPDATE products SET price = 5.00 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		// The preview the owner saw said $4.50; confirm reprices and the
		// sale only goes through at the price the server shows now.
		now, err := svc.Preview(ctx, ws, pv.ID)
		if err != nil || now.Total != 500 {
			t.Fatalf("repriced preview: %+v %v", now, err)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		var total float64
		if err := pool.QueryRow(ctx, `SELECT total FROM orders WHERE id = $1`, done.OrderID).Scan(&total); err != nil || total != 5.00 {
			t.Fatalf("order total %v %v", total, err)
		}
	})

	t.Run("short stock blocks confirmation", func(t *testing.T) {
		pv := draft(1000, "cash")
		if pv.CanConfirm {
			t.Fatalf("preview allows overselling: %+v", pv)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, pv.Version, owner.User); err == nil {
			t.Fatal("confirmed more than the stock")
		}
		if n := ordersWith(token(pv.ID)); n != 0 {
			t.Fatalf("%d orders", n)
		}
	})

	t.Run("another business cannot see or post it", func(t *testing.T) {
		pv := draft(1, "cash")
		if _, err := svc.Preview(ctx, other.Workspace.ID, pv.ID); err == nil {
			t.Fatal("other business read the draft")
		}
		if _, err := svc.Confirm(ctx, other.Workspace.ID, pv.ID, pv.Version, other.User); err == nil {
			t.Fatal("other business confirmed the draft")
		}
		if _, err := svc.Cancel(ctx, other.Workspace.ID, pv.ID, pv.Version); err == nil {
			t.Fatal("other business cancelled the draft")
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: 999999, Quantity: 1}}}); err == nil {
			t.Fatal("edited in a product that isn't ours")
		}
	})
}
