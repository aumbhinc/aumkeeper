package aum

// The approval preview is what will be committed (#912): the sale placed on
// confirmation has exactly the lines, unit prices, tax, total and stock
// change the person saw, and any change after they looked (an edit, a new
// price) invalidates what they approved. Skipped without
// TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestApprovalPreviewIsWhatIsCommitted(t *testing.T) {
	f := newFixture(t, "aum_approval_preview")
	ctx := context.Background()
	ex := f.executor(t)
	products := services.NewProductService(repository.NewProductRepository(repository.New(f.pool)))

	// A real tax rate and a price tier, so rounding and tiers are on the
	// line: tax on 7 x $4.50 + 3 x $6.49 at 8.25%.
	if _, err := f.pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 8.25 WHERE id = $1`, f.a.ws); err != nil {
		t.Fatal(err)
	}
	honey, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: f.a.ws, SKU: "HN", Name: "Honey", Unit: "each",
		Price: 7.99, Cost: 3.10, StockQuantity: 20, Status: domain.ProductStatusActive}, f.a.owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := products.SetTiers(ctx, f.a.ws, honey.ID, 0, []domain.PriceTier{{MinQty: 3, Price: 6.49}}, f.a.owner, true); err != nil {
		t.Fatal(err)
	}
	two := json.RawMessage(fmt.Sprintf(`{"lines":[{"product_id":%d,"quantity":7},{"product_id":%d,"quantity":3}],"payment":"card","customer":"Ana"}`,
		f.a.tea.ID, honey.ID))
	res, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, "preview-commit1", two)
	if err != nil || res.Status != StatusSucceeded {
		t.Fatalf("draft: %+v, %v", res, err)
	}
	pv := draftOf(t, res)
	if !pv.CanConfirm || len(pv.Lines) != 2 || pv.Tax == 0 {
		t.Fatalf("preview = %+v", pv)
	}
	var honeyLine services.PreviewLine
	for _, l := range pv.Lines {
		if l.ProductID == honey.ID {
			honeyLine = l
		}
	}
	if honeyLine.Unit != 649 || honeyLine.PriceNote == "" {
		t.Fatalf("tier not in the preview: %+v", honeyLine)
	}
	// The preview the read tool returns is the same one.
	st, err := ex.Execute(ctx, f.a.asMember(), ToolSaleDraftStatus, "preview-status1", json.RawMessage(fmt.Sprintf(`{"draft_id":%d}`, pv.ID)))
	if err != nil || draftOf(t, st).Quote != pv.Quote {
		t.Fatalf("status preview differs: %+v, %v", st, err)
	}

	posted, err := f.drafts.Confirm(ctx, f.a.ws, pv.ID, services.Approval{Version: pv.Version, Quote: pv.Quote, By: f.a.member})
	if err != nil || posted.OrderID == 0 {
		t.Fatalf("confirm: %+v, %v", posted, err)
	}
	order, err := f.drafts.Orders.GetOrder(ctx, f.a.ws, posted.OrderID)
	if err != nil {
		t.Fatal(err)
	}
	// The committed order, line by line and in total, is the preview.
	if domain.Cents(order.Subtotal) != pv.Subtotal || domain.Cents(order.Tax) != pv.Tax || domain.Cents(order.Total) != pv.Total {
		t.Errorf("order %v/%v/%v, preview %d/%d/%d", order.Subtotal, order.Tax, order.Total, pv.Subtotal, pv.Tax, pv.Total)
	}
	if len(order.Items) != len(pv.Lines) {
		t.Fatalf("order has %d lines, preview %d", len(order.Items), len(pv.Lines))
	}
	for _, l := range pv.Lines {
		found := false
		for _, it := range order.Items {
			if it.ProductID != l.ProductID {
				continue
			}
			found = true
			if it.Quantity != l.Quantity || domain.Cents(it.UnitPrice) != l.Unit || domain.Cents(it.LineTotal) != l.Net {
				t.Errorf("product %d: order %d x %v = %v, preview %d x %d = %d", l.ProductID, it.Quantity, it.UnitPrice, it.LineTotal, l.Quantity, l.Unit, l.Net)
			}
		}
		if !found {
			t.Errorf("product %d previewed but not sold", l.ProductID)
		}
		if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, l.ProductID); n != l.StockAfter {
			t.Errorf("product %d stock %d, preview said %d", l.ProductID, n, l.StockAfter)
		}
	}
	if len(order.Payments) != 1 || order.Payments[0].Method != "card" || domain.Cents(order.Payments[0].Amount) != pv.Total {
		t.Errorf("payments = %+v, want one card payment of %d", order.Payments, pv.Total)
	}
	// The stored approval names who approved and the exact quote.
	var approval struct {
		ApprovedBy int    `json:"approved_by"`
		Version    int    `json:"version"`
		Quote      string `json:"quote"`
		Total      int64  `json:"total"`
	}
	var raw []byte
	if err := f.pool.QueryRow(ctx, `SELECT approval FROM assistant_drafts WHERE id = $1`, pv.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &approval); err != nil {
		t.Fatal(err)
	}
	if approval.ApprovedBy != f.a.member.ID || approval.Version != pv.Version || approval.Quote != pv.Quote || approval.Total != pv.Total {
		t.Errorf("approval = %+v, want member %d version %d quote %s total %d", approval, f.a.member.ID, pv.Version, pv.Quote, pv.Total)
	}
}

func TestChangedInputInvalidatesThePreview(t *testing.T) {
	f := newFixture(t, "aum_preview_invalidated")
	ctx := context.Background()
	ex := f.executor(t)
	var de *services.DraftError
	draft := func(key string, qty int) services.SalePreview {
		t.Helper()
		res, err := ex.Execute(ctx, f.a.asMember(), ToolRecordSale, key, saleInput(f.a.tea.ID, qty))
		if err != nil || res.Status != StatusSucceeded {
			t.Fatalf("draft: %+v, %v", res, err)
		}
		return draftOf(t, res)
	}
	confirm := func(pv services.SalePreview, version int, quote string) (services.SalePreview, error) {
		return f.drafts.Confirm(ctx, f.a.ws, pv.ID, services.Approval{Version: version, Quote: quote, By: f.a.member})
	}
	orders := func() int { return f.count(t, `SELECT COUNT(*) FROM orders WHERE workspace_id = $1`, f.a.ws) }

	// An edit after the preview: neither the old version nor the old quote
	// on the new version commits.
	seen := draft("invalid-edit-01", 2)
	edited, err := f.drafts.Edit(ctx, f.a.ws, seen.ID, seen.Version, f.a.member,
		assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: f.a.tea.ID, Quantity: 5}}})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Quote == seen.Quote || edited.Version == seen.Version {
		t.Fatalf("edit kept the preview: %+v", edited)
	}
	if _, err := confirm(seen, seen.Version, seen.Quote); !errors.As(err, &de) || !de.Stale {
		t.Errorf("old version confirmed: %v", err)
	}
	if _, err := confirm(seen, edited.Version, seen.Quote); !errors.As(err, &de) || !de.Stale {
		t.Errorf("new version with the old quote confirmed: %v", err)
	}
	if n := orders(); n != 0 {
		t.Fatalf("%d orders from a stale approval", n)
	}

	// A price change after the preview: refused with the new total, the
	// draft stays pending, and nothing is sold or taken from stock.
	seen = draft("invalid-price01", 2)
	if _, err := f.pool.Exec(ctx, `UPDATE products SET price = 5.25 WHERE id = $1`, f.a.tea.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := confirm(seen, seen.Version, seen.Quote); !errors.As(err, &de) || !de.Stale {
		t.Fatalf("stale price confirmed: %v", err)
	}
	if n := orders(); n != 0 {
		t.Fatalf("%d orders at an unapproved price", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, f.a.tea.ID); n != 10 {
		t.Fatalf("stock = %d after a refused approval", n)
	}
	fresh, err := f.drafts.Preview(ctx, f.a.ws, seen.ID)
	if err != nil || fresh.Status != "pending" || fresh.Quote == seen.Quote || fresh.Total != 1050 {
		t.Fatalf("fresh preview = %+v, %v", fresh, err)
	}
	// Approving what is shown now commits exactly that.
	posted, err := confirm(fresh, fresh.Version, fresh.Quote)
	if err != nil || posted.OrderID == 0 {
		t.Fatalf("confirm fresh: %+v, %v", posted, err)
	}
	o, err := f.drafts.Orders.GetOrder(ctx, f.a.ws, posted.OrderID)
	if err != nil || domain.Cents(o.Total) != 1050 {
		t.Fatalf("order total %v, %v; want 1050 cents", o.Total, err)
	}
}

// Save checks a draft however it arrives, so no preview is built from
// input that skipped validation: another business's product, a negative or
// zero quantity, an unknown payment. Repeated lines are merged.
func TestSaveValidatesBeforeAnyPreview(t *testing.T) {
	f := newFixture(t, "aum_save_validates")
	ctx := context.Background()
	line := func(id, qty int) assistant.SaleLine {
		return assistant.SaleLine{ProductID: id, Name: "Green tea", Quantity: qty}
	}
	for name, d := range map[string]assistant.SaleDraft{
		"another business's product": {Payment: "cash", Lines: []assistant.SaleLine{line(f.b.tea.ID, 1)}},
		"negative quantity":          {Payment: "cash", Lines: []assistant.SaleLine{line(f.a.tea.ID, -3)}},
		"quantity over the limit":    {Payment: "cash", Lines: []assistant.SaleLine{line(f.a.tea.ID, services.MaxOrderQuantity+1)}},
		"unknown payment":            {Payment: "bitcoin", Lines: []assistant.SaleLine{line(f.a.tea.ID, 1)}},
	} {
		var de *services.DraftError
		if _, err := f.drafts.Save(ctx, f.a.ws, f.a.member, d); !errors.As(err, &de) {
			t.Errorf("%s: saved (%v)", name, err)
		}
	}
	if n := f.count(t, `SELECT COUNT(*) FROM assistant_drafts`); n != 0 {
		t.Fatalf("%d drafts stored from invalid input", n)
	}
	pv, err := f.drafts.Save(ctx, f.a.ws, f.a.member, assistant.SaleDraft{Payment: "cash",
		Lines: []assistant.SaleLine{line(f.a.tea.ID, 2), line(f.a.tea.ID, 3), line(f.a.tea.ID, 0)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pv.Lines) != 1 || pv.Lines[0].Quantity != 5 || pv.Lines[0].StockAfter != 5 || pv.Total != 2250 {
		t.Fatalf("preview = %+v", pv)
	}
}
