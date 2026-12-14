package main

// Sale drafts from the command assistant (#569, #567) against a real
// database: review, edit, cancel, and confirming exactly once.

import (
	"context"
	"errors"
	"os"
	"strings"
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
	approve := func(pv services.SalePreview, by domain.User) services.Approval {
		return services.Approval{Version: pv.Version, Quote: pv.Quote, By: by}
	}
	movements := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM stock_movements WHERE product_id = $1`, tea.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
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
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); err == nil {
			t.Fatal("confirmed without a payment method")
		}
		edited, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		if edited.Version != pv.Version+1 || edited.Total != 1350 || !edited.CanConfirm {
			t.Fatalf("edited = %+v", edited)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); !isStale(err) {
			t.Fatalf("confirming the old version: %v", err)
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash"}); !isStale(err) {
			t.Fatalf("editing the old version: %v", err)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, approve(edited, owner.User))
		if err != nil {
			t.Fatal(err)
		}
		if done.Status != repository.DraftPosted || done.OrderID == 0 || done.OrderHref == "" {
			t.Fatalf("posted = %+v", done)
		}
		again, err := svc.Confirm(ctx, ws, pv.ID, approve(edited, owner.User))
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
		before, moved := stock(), movements()
		pv := draft(1, "card")
		var wg sync.WaitGroup
		ids := make([]int, 8)
		errs := make([]error, 8)
		for i := range ids {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				r, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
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
		if m := movements(); m != moved+1 {
			t.Fatalf("%d stock movements, want 1", m-moved)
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
		done, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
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
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); err == nil {
			t.Fatal("confirmed a cancelled draft")
		}
		if n := ordersWith(token(pv.ID)); n != 0 || stock() != before {
			t.Fatalf("cancel changed records: %d orders, stock %d", n, stock())
		}
	})

	t.Run("price change after review is rejected", func(t *testing.T) {
		pv := draft(1, "cash")
		if _, err := pool.Exec(ctx, `UPDATE products SET price = 5.00 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		// The owner approved $4.50; the server must not charge $5.00 on
		// that approval.
		_, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		var de *services.DraftError
		if !errors.As(err, &de) || !de.Stale || !strings.Contains(de.Message, "Prices changed") || !strings.Contains(de.Message, "$5.00") {
			t.Fatalf("confirming at the old price: %v", err)
		}
		if n := ordersWith(token(pv.ID)); n != 0 {
			t.Fatalf("%d orders after a stale approval", n)
		}
		now, err := svc.Preview(ctx, ws, pv.ID)
		if err != nil || now.Total != 500 || now.Quote == pv.Quote || !now.CanConfirm {
			t.Fatalf("repriced preview: %+v %v", now, err)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, approve(now, owner.User))
		if err != nil {
			t.Fatal(err)
		}
		var total float64
		if err := pool.QueryRow(ctx, `SELECT total FROM orders WHERE id = $1`, done.OrderID).Scan(&total); err != nil || total != 5.00 {
			t.Fatalf("order total %v %v", total, err)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, services.Approval{Version: pv.Version, By: owner.User}); err != nil {
			t.Fatalf("retry of a posted draft: %v", err)
		}
	})

	t.Run("short stock blocks confirmation", func(t *testing.T) {
		pv := draft(1000, "cash")
		if pv.CanConfirm {
			t.Fatalf("preview allows overselling: %+v", pv)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); err == nil {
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
		if _, err := svc.Confirm(ctx, other.Workspace.ID, pv.ID, approve(pv, other.User)); err == nil {
			t.Fatal("other business confirmed the draft")
		}
		if _, err := svc.Cancel(ctx, other.Workspace.ID, pv.ID, pv.Version); err == nil {
			t.Fatal("other business cancelled the draft")
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: 999999, Quantity: 1}}}); err == nil {
			t.Fatal("edited in a product that isn't ours")
		}
	})
	t.Run("approval is bound to the person and their current role", func(t *testing.T) {
		clerk, err := repository.NewAccountRepository(repos).UpsertUser(ctx, "clerk@drafts.example")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, clerk.ID); err != nil {
			t.Fatal(err)
		}
		before := stock()
		pv := draft(1, "cash") // the owner's draft
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, clerk)); err == nil || !strings.Contains(err.Error(), "Only the person") {
			t.Fatalf("another member approved the owner's draft: %v", err)
		}
		mine, err := svc.Save(ctx, ws, clerk, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		// The clerk is removed after reviewing: the session they still hold
		// must not be enough.
		if _, err := pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, clerk.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Confirm(ctx, ws, mine.ID, approve(mine, clerk)); err == nil || !strings.Contains(err.Error(), "cannot record sales") {
			t.Fatalf("removed member confirmed: %v", err)
		}
		if ordersWith(token(pv.ID))+ordersWith(token(mine.ID)) != 0 || stock() != before {
			t.Fatal("a rejected approval changed records")
		}
	})

	t.Run("failure mid-commit leaves nothing, then a retry posts once", func(t *testing.T) {
		before, moved := stock(), movements()
		pv := draft(2, "cash")
		// Fail the sale after its order, items and stock movement are
		// written, when the invoice is added.
		if _, err := pool.Exec(ctx, `
			CREATE FUNCTION fail_invoice_567() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'injected failure'; END $$;
			CREATE TRIGGER fail_invoice_567 BEFORE INSERT ON invoices FOR EACH ROW EXECUTE FUNCTION fail_invoice_567();`); err != nil {
			t.Fatal(err)
		}
		_, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		if _, derr := pool.Exec(ctx, `DROP TRIGGER fail_invoice_567 ON invoices; DROP FUNCTION fail_invoice_567();`); derr != nil {
			t.Fatal(derr)
		}
		if err == nil || !strings.Contains(err.Error(), "injected failure") {
			t.Fatalf("confirm with a failing invoice: %v", err)
		}
		if n := ordersWith(token(pv.ID)); n != 0 || stock() != before || movements() != moved {
			t.Fatalf("partial sale persisted: %d orders, stock %d (was %d), %d movements", n, stock(), before, movements()-moved)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		if err != nil || done.Status != repository.DraftPosted {
			t.Fatalf("retry: %+v %v", done, err)
		}
		if n := ordersWith(token(pv.ID)); n != 1 || stock() != before-2 || movements() != moved+1 {
			t.Fatalf("after retry: %d orders, stock %d, %d movements", n, stock(), movements()-moved)
		}
	})

	t.Run("retry after a lost response returns the same order", func(t *testing.T) {
		pv := draft(1, "cash")
		// The first confirmation locked the draft and placed the sale, and
		// the response never arrived.
		if _, err := repository.NewAssistantDrafts(repos).Claim(ctx, ws, pv.ID, pv.Version); err != nil {
			t.Fatal(err)
		}
		placed, err := orders.CreateSale(ctx, domain.Order{WorkspaceID: ws, WalkIn: true, ClientToken: token(pv.ID),
			Items: []domain.OrderItem{{ProductID: tea.ID, Quantity: 1}}},
			services.SaleInput{Payments: []services.PaymentInput{{Amount: float64(pv.Total) / 100, Method: "cash"}}}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		// Meanwhile the rest of the stock sold and the price went up: the
		// retry must still report the sale that happened, not refuse it.
		if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 0, price = 9.00 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			done, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
			if err != nil || done.OrderID != placed.ID {
				t.Fatalf("retry %d: order %d want %d, %v", i, done.OrderID, placed.ID, err)
			}
		}
		if n := ordersWith(token(pv.ID)); n != 1 {
			t.Fatalf("%d orders", n)
		}
		var by, orderID, version int
		var quote string
		if err := pool.QueryRow(ctx, `SELECT (approval->>'approved_by')::int, (approval->>'order_id')::int,
			(approval->>'version')::int, approval->>'quote' FROM assistant_drafts WHERE id = $1`, pv.ID).Scan(&by, &orderID, &version, &quote); err != nil {
			t.Fatal(err)
		}
		if by != owner.User.ID || orderID != placed.ID || version != pv.Version || quote != pv.Quote {
			t.Fatalf("audit record: by %d order %d version %d quote %q", by, orderID, version, quote)
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 10, price = 4.50 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
	})
}
