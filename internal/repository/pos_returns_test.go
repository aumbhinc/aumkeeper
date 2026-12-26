package repository

// Books 12 (#584) against a real database: two returns of a discounted,
// taxed sale; one unit back in stock, one damaged; a third refund refused.

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"aumkeeper/internal/domain"
)

// accountTotals is every POS account's debit-minus-credit total over all
// posted journals of the workspace, by code.
func (f posFixture) accountTotals(t *testing.T, ws int) map[string]int64 {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `
		SELECT a.code, SUM(l.debit_cents - l.credit_cents)::bigint
		FROM accounting_lines l
		JOIN accounting_accounts a ON a.id = l.account_id AND a.workspace_id = l.workspace_id
		JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
		WHERE l.workspace_id = $1 AND j.posted GROUP BY a.code`, ws)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var code string
		var n int64
		if err := rows.Scan(&code, &n); err != nil {
			t.Fatal(err)
		}
		out[code] = n
	}
	return out
}

func TestPOSReturnsRestockAndDamaged(t *testing.T) {
	f := newPOSFixture(t, "returns")
	ctx := context.Background()
	if err := setTestRate(ctx, f.orders, f.ws.ID, 5); err != nil {
		t.Fatal(err)
	}
	mug := f.product(t, f.ws, "MUG", 10, 6)
	// Two $10 mugs, $2 off the order, 5% tax: $18 net, $0.90 tax.
	o, err := f.orders.CreateSale(ctx, domain.Order{WorkspaceID: f.ws.ID, OrderDate: f.day, CreatedBy: f.actor, Status: domain.OrderStatusOpen,
		WalkIn: true, ClientToken: "pos-584", OrderDiscount: domain.Discount{Amount: 2},
		Items: []domain.OrderItem{{ProductID: mug.ID, Quantity: 2}}},
		[]domain.InvoicePayment{{Amount: 18.90, Method: domain.PayCash}}, f.actor.ID, f.day)
	if err != nil {
		t.Fatal(err)
	}
	if domain.Cents(o.Total) != 1890 || domain.Cents(o.Tax) != 90 {
		t.Fatalf("sale total %.2f tax %.2f", o.Total, o.Tax)
	}
	sale, err := f.orders.Get(ctx, f.ws.ID, o.ID)
	if err != nil {
		t.Fatal(err)
	}
	line := sale.Items[0].ID
	stock := func() int { return f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, mug.ID) }
	if stock() != 98 {
		t.Fatalf("stock after sale %d", stock())
	}

	refund := func(token string, restock bool) (domain.SaleReversal, error) {
		t.Helper()
		r := domain.SaleReversal{Token: token, Kind: domain.SaleRefund, Date: f.day, Reason: "Returned", Quote: true,
			Items: map[int]domain.ReturnItem{line: {Quantity: 1, Restock: restock}}}
		q, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r)
		if err != nil {
			return q, err
		}
		if q.NetCents+q.TaxCents != 945 || q.NetCents != 900 || q.TaxCents != 45 {
			t.Errorf("quote %s: net %d tax %d, want $9.45", token, q.NetCents, q.TaxCents)
		}
		r.Quote, r.Confirmation = false, q.Confirmation
		return f.orders.ReverseSale(ctx, f.ws.ID, o.ID, f.actor, r)
	}

	// Someone who isn't an owner or admin of this shop is refused.
	r := domain.SaleReversal{Token: "denied", Kind: domain.SaleRefund, Date: f.day, Reason: "x", Quote: true,
		Items: map[int]domain.ReturnItem{line: {Quantity: 1, Restock: true}}}
	if _, err := f.orders.ReverseSale(ctx, f.ws.ID, o.ID, domain.User{ID: f.other.CreatedBy}, r); !errors.Is(err, ErrReversalRole) {
		t.Errorf("other shop's owner refunded: %v", err)
	}

	first, err := refund("return-1", true) // back on the shelf
	if err != nil {
		t.Fatal(err)
	}
	second, err := refund("return-2", false) // damaged
	if err != nil {
		t.Fatal(err)
	}
	if _, err := refund("return-3", true); !errors.Is(err, ErrInvalidReversal) {
		t.Errorf("third refund: %v", err)
	}
	if stock() != 99 {
		t.Errorf("stock %d, want 99: only the sellable unit comes back", stock())
	}

	b := f.accountTotals(t, f.ws.ID)
	// Money, tax and revenue are back to zero; one unit's $6 cost is a
	// write-down, not cost of goods sold, and inventory is down by it.
	want := map[string]int64{"1100": 0, "4090": 0, "2130": 0, "5100": 0, "1160": -600, "5190": 600}
	for code, v := range want {
		if b[code] != v {
			t.Errorf("account %s: %d, want %d", code, b[code], v)
		}
	}
	var sum int64
	for _, v := range b {
		sum += v
	}
	if sum != 0 {
		t.Errorf("books out of balance by %d", sum)
	}

	// Each return links to the sale's journal.
	var saleJournal int64
	if err := f.pool.QueryRow(ctx, `SELECT id FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`,
		f.ws.ID, fmt.Sprintf("pos-sale:%d", o.ID)).Scan(&saleJournal); err != nil {
		t.Fatal(err)
	}
	for _, rev := range []domain.SaleReversal{first, second} {
		var reverses int64
		if err := f.pool.QueryRow(ctx, `SELECT COALESCE(reverses_journal_id, 0) FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2`,
			f.ws.ID, fmt.Sprintf("pos-reversal:%d", rev.ID)).Scan(&reverses); err != nil || reverses != saleJournal {
			t.Errorf("reversal %d reverses %d, want %d: %v", rev.ID, reverses, saleJournal, err)
		}
	}
}
