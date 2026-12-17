package main

// Sale drafts from the command assistant (#569, #567) against a real
// database: review, edit, cancel, and confirming exactly once.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	type approvedLine struct {
		ProductID int   `json:"product_id"`
		Quantity  int   `json:"quantity"`
		Unit      int64 `json:"unit"`
		Net       int64 `json:"net"`
	}
	type approvalRec struct {
		ApprovedBy  int            `json:"approved_by"`
		WorkspaceID int            `json:"workspace_id"`
		DraftID     int            `json:"draft_id"`
		DraftHash   string         `json:"draft_hash"`
		Version     int            `json:"version"`
		Quote       string         `json:"quote"`
		Payments    []string       `json:"payments"`
		Lines       []approvedLine `json:"lines"`
		Subtotal    int64          `json:"subtotal"`
		Tax         int64          `json:"tax"`
		Total       int64          `json:"total"`
		OrderID     int            `json:"order_id"`
	}
	payloadHash := func(id int) string {
		t.Helper()
		var raw []byte
		if err := pool.QueryRow(ctx, `SELECT payload FROM assistant_drafts WHERE id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return repository.DraftHash(raw)
	}
	approvalOf := func(id int) approvalRec {
		t.Helper()
		var raw []byte
		if err := pool.QueryRow(ctx, `SELECT approval FROM assistant_drafts WHERE id = $1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var rec approvalRec
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatalf("approval %s: %v", raw, err)
		}
		return rec
	}
	status := func(id int) string {
		var st string
		if err := pool.QueryRow(ctx, `SELECT status FROM assistant_drafts WHERE id = $1`, id).Scan(&st); err != nil {
			t.Fatal(err)
		}
		return st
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
		edited, err := svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 3}}})
		if err != nil {
			t.Fatal(err)
		}
		if edited.Version != pv.Version+1 || edited.Total != 1350 || !edited.CanConfirm {
			t.Fatalf("edited = %+v", edited)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); !isStale(err) {
			t.Fatalf("confirming the old version: %v", err)
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash"}); !isStale(err) {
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
		if _, err := svc.Cancel(ctx, ws, pv.ID, edited.Version, owner.User); err == nil {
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
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash"}); !isStale(err) {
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
		c, err := svc.Cancel(ctx, ws, pv.ID, pv.Version, owner.User)
		if err != nil || c.Status != repository.DraftCancelled || c.CanConfirm {
			t.Fatalf("cancel: %+v %v", c, err)
		}
		if _, err := svc.Cancel(ctx, ws, pv.ID, pv.Version, owner.User); err != nil {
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
		rec := approvalOf(pv.ID)
		if rec.ApprovedBy != owner.User.ID || rec.OrderID != done.OrderID || rec.Version != now.Version || rec.Quote != now.Quote ||
			rec.Total != 500 || rec.Subtotal != 500 || rec.Tax != 0 || len(rec.Payments) != 1 || rec.Payments[0] != "cash" ||
			len(rec.Lines) != 1 || rec.Lines[0].ProductID != tea.ID || rec.Lines[0].Quantity != 1 || rec.Lines[0].Unit != 500 || rec.Lines[0].Net != 500 {
			t.Fatalf("audit record = %+v", rec)
		}
		// The record names the workspace, the draft and the exact content
		// that was approved (#913).
		if rec.WorkspaceID != ws || rec.DraftID != pv.ID || rec.DraftHash == "" || rec.DraftHash != payloadHash(pv.ID) {
			t.Fatalf("audit record binding = %+v, want workspace %d draft %d hash %s", rec, ws, pv.ID, payloadHash(pv.ID))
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
		if _, err := svc.Cancel(ctx, other.Workspace.ID, pv.ID, pv.Version, other.User); err == nil {
			t.Fatal("other business cancelled the draft")
		}
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: 999999, Quantity: 1}}}); err == nil {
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
		// Removed between the early check and the sale: the sale's own
		// transaction rereads the role and stops it.
		stale := &services.SaleDrafts{Drafts: staleRoleDrafts{repository.NewAssistantDrafts(repos)}, Orders: orders, Products: products}
		if _, err := stale.Confirm(ctx, ws, mine.ID, approve(mine, clerk)); err == nil || !strings.Contains(err.Error(), "cannot record sales") {
			t.Fatalf("removed member passed the in-transaction check: %v", err)
		}
		if ordersWith(token(mine.ID)) != 0 || stock() != before || status(mine.ID) != repository.DraftPending {
			t.Fatalf("role refused in the sale changed records: stock %d, draft %s", stock(), status(mine.ID))
		}
		// A draft whose author was deleted cannot be approved by anyone.
		orphan := draft(1, "cash")
		if _, err := pool.Exec(ctx, `UPDATE assistant_drafts SET created_by = NULL WHERE id = $1`, orphan.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Confirm(ctx, ws, orphan.ID, approve(orphan, owner.User)); err == nil || !strings.Contains(err.Error(), "Only the person") {
			t.Fatalf("authorless draft confirmed: %v", err)
		}
		if ordersWith(token(orphan.ID)) != 0 {
			t.Fatal("authorless draft placed an order")
		}
	})

	t.Run("approval binds the exact draft, actor, workspace and prices (#913)", func(t *testing.T) {
		before := stock()
		refused := func(t *testing.T, what string, pv services.SalePreview, err error) {
			t.Helper()
			if err == nil {
				t.Fatalf("%s: confirmed", what)
			}
			if n := ordersWith(token(pv.ID)); n != 0 || stock() != before {
				t.Fatalf("%s: %d orders, stock %d (was %d)", what, n, stock(), before)
			}
			if st := status(pv.ID); st != repository.DraftPending {
				t.Fatalf("%s: draft left %s", what, st)
			}
		}

		// Edited draft: the approval was for the version before the edit.
		pv := draft(1, "cash")
		edited, err := svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 2}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		refused(t, "edited draft", pv, err)
		if !isStale(err) {
			t.Fatalf("edited draft: %v", err)
		}
		// Old version number with the new quote is refused too.
		_, err = svc.Confirm(ctx, ws, pv.ID, services.Approval{Version: pv.Version, Quote: edited.Quote, By: owner.User})
		refused(t, "old version, new quote", pv, err)

		// Content changed without a new version (for example a direct
		// write): the quote no longer matches the stored draft.
		quiet := draft(1, "cash")
		if _, err := pool.Exec(ctx, `UPDATE assistant_drafts SET payload = jsonb_set(payload, '{customer}', '"Someone else"') WHERE id = $1`, quiet.ID); err != nil {
			t.Fatal(err)
		}
		_, err = svc.Confirm(ctx, ws, quiet.ID, approve(quiet, owner.User))
		refused(t, "content changed at the same version", quiet, err)
		if !isStale(err) {
			t.Fatalf("content changed at the same version: %v", err)
		}

		// An approval given for one draft cannot commit another with the
		// same lines, version and prices.
		first, second := draft(1, "cash"), draft(1, "cash")
		if first.Quote == second.Quote {
			t.Fatal("two drafts share a quote")
		}
		_, err = svc.Confirm(ctx, ws, second.ID, services.Approval{Version: first.Version, Quote: first.Quote, By: owner.User})
		refused(t, "another draft's approval", second, err)

		// Other actor: a member who did not make the draft.
		member, err := repository.NewAccountRepository(repos).UpsertUser(ctx, "member913@drafts.example")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'admin')`, ws, member.ID); err != nil {
			t.Fatal(err)
		}
		_, err = svc.Confirm(ctx, ws, first.ID, approve(first, member))
		refused(t, "other actor", first, err)
		if _, err := pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, member.ID); err != nil {
			t.Fatal(err)
		}

		// Other workspace: the draft's own approval, presented in another
		// business by its owner, finds nothing.
		_, err = svc.Confirm(ctx, other.Workspace.ID, first.ID, approve(first, other.User))
		refused(t, "other workspace", first, err)
		_, err = svc.Confirm(ctx, other.Workspace.ID, first.ID, approve(first, owner.User))
		refused(t, "other workspace, same person", first, err)

		// Stale price: the approved quote no longer matches the catalog.
		if _, err := pool.Exec(ctx, `UPDATE products SET price = price + 1 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		_, err = svc.Confirm(ctx, ws, first.ID, approve(first, owner.User))
		refused(t, "stale price", first, err)
		if !isStale(err) {
			t.Fatalf("stale price: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET price = price - 1 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}

		// The content is checked again inside the sale's transaction: a
		// change after the draft was locked for posting stops the sale.
		late := draft(1, "cash")
		altering := &services.SaleDrafts{Drafts: alteringDrafts{repository.NewAssistantDrafts(repos), func(id int) {
			if _, err := pool.Exec(ctx, `UPDATE assistant_drafts SET payload = jsonb_set(payload, '{customer}', '"Late change"') WHERE id = $1`, id); err != nil {
				t.Error(err)
			}
		}}, Orders: orders, Products: products}
		_, err = altering.Confirm(ctx, ws, late.ID, approve(late, owner.User))
		refused(t, "content changed after locking", late, err)
		if !isStale(err) {
			t.Fatalf("content changed after locking: %v", err)
		}

		// The right person, workspace, draft and prices still go through,
		// once.
		done, err := svc.Confirm(ctx, ws, first.ID, approve(first, owner.User))
		if err != nil || done.Status != repository.DraftPosted || ordersWith(token(first.ID)) != 1 || stock() != before-1 {
			t.Fatalf("bound approval: %+v %v", done, err)
		}
		rec := approvalOf(first.ID)
		if rec.ApprovedBy != owner.User.ID || rec.WorkspaceID != ws || rec.DraftID != first.ID || rec.Version != first.Version ||
			rec.DraftHash != payloadHash(first.ID) || rec.Quote != first.Quote {
			t.Fatalf("audit record = %+v", rec)
		}
		// Put back the unit this sale used: the subtests after this one
		// were written for the stock left before it.
		if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = stock_quantity + 1 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
	})

	invoiceRows := func() (inv, pay int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM invoices WHERE workspace_id = $1),
			(SELECT COUNT(*) FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id WHERE i.workspace_id = $1)`, ws).Scan(&inv, &pay); err != nil {
			t.Fatal(err)
		}
		return inv, pay
	}
	// failFulfil makes every sale fail at its last write, after the order,
	// items, stock movement, invoice and payment are written.
	failFulfil := func(t *testing.T) func() {
		if _, err := pool.Exec(ctx, `
			CREATE FUNCTION fail_fulfil_567() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'injected failure'; END $$;
			CREATE TRIGGER fail_fulfil_567 BEFORE UPDATE ON orders FOR EACH ROW
				WHEN (NEW.status = 'fulfilled' AND OLD.status IS DISTINCT FROM 'fulfilled') EXECUTE FUNCTION fail_fulfil_567();`); err != nil {
			t.Fatal(err)
		}
		return func() {
			if _, err := pool.Exec(ctx, `DROP TRIGGER fail_fulfil_567 ON orders; DROP FUNCTION fail_fulfil_567();`); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("failure mid-commit leaves nothing, then a retry posts once", func(t *testing.T) {
		before, moved := stock(), movements()
		inv, pay := invoiceRows()
		pv := draft(2, "cash")
		undo := failFulfil(t)
		_, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		undo()
		if err == nil || !strings.Contains(err.Error(), "injected failure") {
			t.Fatalf("confirm with a failing sale: %v", err)
		}
		i2, p2 := invoiceRows()
		if n := ordersWith(token(pv.ID)); n != 0 || stock() != before || movements() != moved || i2 != inv || p2 != pay {
			t.Fatalf("partial sale persisted: %d orders, stock %d (was %d), %d movements, %d invoices, %d payments",
				n, stock(), before, movements()-moved, i2-inv, p2-pay)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		if err != nil || done.Status != repository.DraftPosted {
			t.Fatalf("retry: %+v %v", done, err)
		}
		i2, p2 = invoiceRows()
		if n := ordersWith(token(pv.ID)); n != 1 || stock() != before-2 || movements() != moved+1 || i2 != inv+1 || p2 != pay+1 {
			t.Fatalf("after retry: %d orders, stock %d, %d movements", n, stock(), movements()-moved)
		}
	})

	t.Run("interrupted confirmation then a price change can still be finished", func(t *testing.T) {
		pv := draft(1, "cash")
		undo := failFulfil(t)
		_, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User))
		undo()
		if err == nil || status(pv.ID) != repository.DraftPosting {
			t.Fatalf("interrupted confirm: %v, draft %s", err, status(pv.ID))
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET price = 6.00 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); !isStale(err) {
			t.Fatalf("retry at the old price: %v", err)
		}
		now, err := svc.Preview(ctx, ws, pv.ID)
		if err != nil || now.Status != repository.DraftPending || !now.CanConfirm || now.Total != 600 {
			t.Fatalf("draft after a stale retry: %+v %v", now, err)
		}
		done, err := svc.Confirm(ctx, ws, pv.ID, approve(now, owner.User))
		if err != nil || done.OrderID == 0 || ordersWith(token(pv.ID)) != 1 {
			t.Fatalf("confirm at the new price: %+v %v", done, err)
		}
		if rec := approvalOf(pv.ID); rec.Total != 600 || rec.Quote != now.Quote {
			t.Fatalf("audit record = %+v", rec)
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET price = 5.00 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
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
			// The client's quote was never checked on this path, so a bogus
			// one must not end up in the audit record.
			done, err := svc.Confirm(ctx, ws, pv.ID, services.Approval{Version: pv.Version, Quote: "GARBAGE", By: owner.User})
			if err != nil || done.OrderID != placed.ID {
				t.Fatalf("retry %d: order %d want %d, %v", i, done.OrderID, placed.ID, err)
			}
		}
		if n := ordersWith(token(pv.ID)); n != 1 {
			t.Fatalf("%d orders", n)
		}
		// The record shows the sale that happened ($5.00), not today's
		// $9.00 catalog price, and no unverified quote.
		rec := approvalOf(pv.ID)
		if rec.ApprovedBy != owner.User.ID || rec.OrderID != placed.ID || rec.Version != pv.Version || rec.Quote != "" ||
			rec.Total != 500 || rec.Subtotal != 500 || len(rec.Lines) != 1 || rec.Lines[0].Unit != 500 || rec.Lines[0].Quantity != 1 ||
			rec.Lines[0].Net != 500 || len(rec.Payments) != 1 || rec.Payments[0] != "cash" {
			t.Fatalf("audit record = %+v", rec)
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 10, price = 4.50 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
	})
	// Helpers that must not wait for the pool, which the blocked
	// confirmations may have used up, use their own connections.
	ownConn := func(t *testing.T) *pgx.Conn {
		t.Helper()
		c, err := pgx.ConnectConfig(ctx, pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close(context.Background()) })
		return c
	}
	watcher := ownConn(t)
	// holdWorkspace keeps the workspace row locked, so a sale that has
	// locked its draft waits inside its transaction until release.
	holdWorkspace := func(t *testing.T) func() {
		t.Helper()
		tx, err := ownConn(t).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, ws); err != nil {
			t.Fatal(err)
		}
		done := false
		release := func() {
			if !done {
				done = true
				if err := tx.Commit(ctx); err != nil {
					t.Error(err)
				}
			}
		}
		t.Cleanup(release)
		return release
	}
	waitBlocked := func(t *testing.T, n int) {
		t.Helper()
		for i := 0; i < 400; i++ {
			var waiting int
			if err := watcher.QueryRow(ctx, `SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting >= n {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("fewer than %d sessions waiting", n)
	}

	t.Run("release, cancel and edit cannot undo a sale in flight", func(t *testing.T) {
		before := stock()
		pv := draft(1, "cash")
		release := holdWorkspace(t)
		var wg sync.WaitGroup
		var resA, resB services.SalePreview
		var errA, errB, errC error
		wg.Add(1)
		go func() { defer wg.Done(); resA, errA = svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)) }()
		waitBlocked(t, 1) // A holds the draft row and waits for the workspace
		// B: a stale retry, which wants to release the draft to pending.
		wg.Add(1)
		go func() {
			defer wg.Done()
			resB, errB = svc.Confirm(ctx, ws, pv.ID, services.Approval{Version: pv.Version, Quote: "GARBAGE", By: owner.User})
		}()
		// C: cancel.
		wg.Add(1)
		go func() { defer wg.Done(); _, errC = svc.Cancel(ctx, ws, pv.ID, pv.Version, owner.User) }()
		waitBlocked(t, 3)
		// E: edit to a new version while A is in flight.
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 3}}}); !isStale(err) {
			t.Fatalf("edited a draft being posted: %v", err)
		}
		release()
		wg.Wait()
		if errA != nil || resA.OrderID == 0 || resA.Status != repository.DraftPosted {
			t.Fatalf("A: %+v %v", resA, errA)
		}
		if errB != nil || resB.OrderID != resA.OrderID {
			t.Fatalf("B: order %d want %d, %v", resB.OrderID, resA.OrderID, errB)
		}
		if errC == nil {
			t.Fatal("cancelled a draft whose sale was recorded")
		}
		if st := status(pv.ID); st != repository.DraftPosted || ordersWith(token(pv.ID)) != 1 || stock() != before-1 {
			t.Fatalf("draft %s, %d orders, stock %d (was %d)", st, ordersWith(token(pv.ID)), stock(), before)
		}
		if rec := approvalOf(pv.ID); rec.Quote != pv.Quote || rec.Version != pv.Version || len(rec.Lines) != 1 || rec.Lines[0].Quantity != 1 || rec.OrderID != resA.OrderID {
			t.Fatalf("audit record = %+v", rec)
		}
	})

	t.Run("a price change while the sale waits stops it", func(t *testing.T) {
		pv := draft(1, "cash")
		release := holdWorkspace(t)
		var res services.SalePreview
		var err error
		done := make(chan struct{})
		go func() { defer close(done); res, err = svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)) }()
		waitBlocked(t, 1)
		if _, err := pool.Exec(ctx, `UPDATE products SET price = price + 1 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		release()
		<-done
		// Stopped inside the transaction (payment total or quote check).
		if !isStale(err) || !strings.Contains(err.Error(), "Nothing was") {
			t.Fatalf("confirm across a price change: %+v %v", res, err)
		}
		if ordersWith(token(pv.ID)) != 0 || status(pv.ID) != repository.DraftPending {
			t.Fatalf("%d orders, draft %s", ordersWith(token(pv.ID)), status(pv.ID))
		}
		now, err := svc.Preview(ctx, ws, pv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(now, owner.User)); err != nil || ordersWith(token(pv.ID)) != 1 {
			t.Fatalf("confirm at the new price: %v", err)
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET price = price - 1 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("sales and role changes at once do not deadlock", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 100 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
		mate, err := repository.NewAccountRepository(repos).UpsertUser(ctx, "mate@drafts.example")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, mate.ID); err != nil {
			t.Fatal(err)
		}
		team := repository.NewTeamRepository(repos)
		var drafts []services.SalePreview
		for i := 0; i < 6; i++ {
			drafts = append(drafts, draft(1, "cash"))
		}
		var wg sync.WaitGroup
		errs := make(chan error, 64)
		for _, pv := range drafts {
			wg.Add(1)
			go func(pv services.SalePreview) {
				defer wg.Done()
				if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, owner.User)); err != nil {
					errs <- err
				}
			}(pv)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				role := domain.RoleAdmin
				if i%2 == 1 {
					role = domain.RoleMember
				}
				if err := team.SetMemberRole(ctx, ws, owner.User.ID, mate.ID, role); err != nil {
					errs <- err
				}
			}
		}()
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Errorf("concurrent sale or role change: %v", err)
		}
		for _, pv := range drafts {
			if ordersWith(token(pv.ID)) != 1 {
				t.Fatalf("draft %d not posted once", pv.ID)
			}
		}
		if _, err := pool.Exec(ctx, `UPDATE products SET stock_quantity = 10 WHERE id = $1`, tea.ID); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("only the author, the owner or an admin may edit or cancel", func(t *testing.T) {
		accounts := repository.NewAccountRepository(repos)
		join := func(email, role string) domain.User {
			t.Helper()
			u, err := accounts.UpsertUser(ctx, email)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role); err != nil {
				t.Fatal(err)
			}
			return u
		}
		author := join("author@drafts.example", domain.RoleMember)
		peer := join("peer@drafts.example", domain.RoleMember)
		admin := join("admin@drafts.example", domain.RoleAdmin)
		lines := []assistant.SaleLine{{ProductID: tea.ID, Quantity: 2}}
		mine := func() services.SalePreview {
			t.Helper()
			pv, err := svc.Save(ctx, ws, author, assistant.SaleDraft{Payment: "cash", Lines: lines})
			if err != nil {
				t.Fatal(err)
			}
			return pv
		}
		gone := func(err error) bool {
			var de *services.DraftError
			return errors.As(err, &de) && !de.Stale && strings.Contains(de.Message, "not available")
		}
		_, missing := svc.Cancel(ctx, ws, 999999, 1, author)
		if !gone(missing) {
			t.Fatalf("missing draft answer = %v", missing)
		}

		// Another member: same answer as a draft that does not exist,
		// and nothing changes.
		pv := mine()
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, peer, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 5}}}); !gone(err) {
			t.Fatalf("another member edited: %v", err)
		}
		if _, err := svc.Cancel(ctx, ws, pv.ID, pv.Version, peer); !gone(err) {
			t.Fatalf("another member cancelled: %v", err)
		}
		cur, err := svc.Preview(ctx, ws, pv.ID)
		if err != nil || cur.Version != pv.Version || cur.Status != repository.DraftPending || cur.Lines[0].Quantity != 2 {
			t.Fatalf("draft changed by a non-author: %+v %v", cur, err)
		}
		// Someone from another business never sees it either.
		if _, err := svc.Edit(ctx, ws, pv.ID, pv.Version, other.User, assistant.SaleDraft{Payment: "cash", Lines: lines}); !gone(err) {
			t.Fatalf("outsider edited: %v", err)
		}
		if _, err := svc.Cancel(ctx, ws, pv.ID, pv.Version, other.User); !gone(err) {
			t.Fatalf("outsider cancelled: %v", err)
		}
		// The author may edit, then cancel.
		edited, err := svc.Edit(ctx, ws, pv.ID, pv.Version, author, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 3}}})
		if err != nil || edited.Version != pv.Version+1 || edited.Lines[0].Quantity != 3 {
			t.Fatalf("author edit: %+v %v", edited, err)
		}
		if c, err := svc.Cancel(ctx, ws, pv.ID, edited.Version, author); err != nil || c.Status != repository.DraftCancelled {
			t.Fatalf("author cancel: %+v %v", c, err)
		}
		// The owner may edit and cancel someone else's draft.
		pv = mine()
		edited, err = svc.Edit(ctx, ws, pv.ID, pv.Version, owner.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 4}}})
		if err != nil || edited.Lines[0].Quantity != 4 {
			t.Fatalf("owner edit: %+v %v", edited, err)
		}
		if c, err := svc.Cancel(ctx, ws, pv.ID, edited.Version, owner.User); err != nil || c.Status != repository.DraftCancelled {
			t.Fatalf("owner cancel: %+v %v", c, err)
		}
		// An admin may too.
		pv = mine()
		edited, err = svc.Edit(ctx, ws, pv.ID, pv.Version, admin, assistant.SaleDraft{Payment: "cash", Lines: lines})
		if err != nil || edited.Version != pv.Version+1 {
			t.Fatalf("admin edit: %+v %v", edited, err)
		}
		if c, err := svc.Cancel(ctx, ws, pv.ID, edited.Version, admin); err != nil || c.Status != repository.DraftCancelled {
			t.Fatalf("admin cancel: %+v %v", c, err)
		}
		// A removed author loses access to their own draft.
		pv = mine()
		if _, err := pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, author.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Cancel(ctx, ws, pv.ID, pv.Version, author); !gone(err) {
			t.Fatalf("removed author cancelled: %v", err)
		}
		if st := status(pv.ID); st != repository.DraftPending {
			t.Fatalf("status = %s", st)
		}
	})

	t.Run("a locked draft whose author lost access can be cancelled", func(t *testing.T) {
		gone, err := repository.NewAccountRepository(repos).UpsertUser(ctx, "gone@drafts.example")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, gone.ID); err != nil {
			t.Fatal(err)
		}
		before := stock()
		pv, err := svc.Save(ctx, ws, gone, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: tea.ID, Quantity: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		// Their confirmation was interrupted after locking the draft, and
		// then they were removed.
		if _, err := repository.NewAssistantDrafts(repos).Claim(ctx, ws, pv.ID, pv.Version); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`, ws, gone.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Confirm(ctx, ws, pv.ID, approve(pv, gone)); err == nil {
			t.Fatal("removed author confirmed")
		}
		c, err := svc.Cancel(ctx, ws, pv.ID, pv.Version, owner.User)
		if err != nil || c.Status != repository.DraftCancelled {
			t.Fatalf("owner cancel of a locked draft: %+v %v", c, err)
		}
		if ordersWith(token(pv.ID)) != 0 || stock() != before {
			t.Fatal("cancelling changed records")
		}
	})
}

// alteringDrafts changes the draft's stored content right after it is
// locked for posting, without a new version, so the test reaches the
// content check inside the sale's transaction.
type alteringDrafts struct {
	*repository.AssistantDrafts
	after func(id int)
}

func (d alteringDrafts) Claim(ctx context.Context, ws, id, version int) (repository.AssistantDraft, error) {
	row, err := d.AssistantDrafts.Claim(ctx, ws, id, version)
	if err == nil {
		d.after(id)
	}
	return row, err
}

// staleRoleDrafts answers the early role check from a stale view, so the
// test reaches the check inside the sale's transaction.
type staleRoleDrafts struct{ *repository.AssistantDrafts }

func (staleRoleDrafts) MemberRole(context.Context, int, int) (string, error) {
	return domain.RoleMember, nil
}
