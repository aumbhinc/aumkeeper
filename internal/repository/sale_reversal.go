package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	ErrInvalidReversal = errors.New("invalid sale reversal")
	ErrReversalRole    = errors.New("only an owner or administrator can reverse a sale")
)

type reversibleItem struct {
	id, product, quantity, pack, reversed int
	net                                   int64
	unitCost                              *int64
}

// allocatedCents assigns the cumulative fraction of a nonnegative amount,
// rounded down. Differences of successive allocations recover every cent.
func allocatedCents(amount, numerator, denominator int64) int64 {
	if denominator == 0 {
		return 0
	}
	var result big.Int
	result.Mul(big.NewInt(amount), big.NewInt(numerator))
	return result.Quo(&result, big.NewInt(denominator)).Int64()
}

func (r *orderRepository) ReverseSale(ctx context.Context, workspaceID, orderID int, actor domain.User, request domain.SaleReversal) (domain.SaleReversal, error) {
	if (request.Kind != domain.SaleRefund && request.Kind != domain.SaleVoid) ||
		request.Date.IsZero() || len(request.Token) == 0 || len(request.Token) > 64 ||
		strings.TrimSpace(request.Reason) == "" || utf8.RuneCountInString(request.Reason) > 500 {
		return domain.SaleReversal{}, ErrInvalidReversal
	}
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.SaleReversal{}, err
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, workspaceID); err != nil {
		return domain.SaleReversal{}, err
	}

	var email string
	err = tx.QueryRow(ctx, `
		SELECT u.email FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role IN ('owner', 'admin')
		FOR SHARE OF m`, workspaceID, actor.ID).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.SaleReversal{}, ErrReversalRole
	}
	if err != nil {
		return domain.SaleReversal{}, err
	}
	actor.Email = email

	var status string
	var orderDate string
	var net, tax, subtotal int64
	err = tx.QueryRow(ctx, `
		SELECT status, order_date::text, ((total-tax)*100)::bigint,
		       (tax*100)::bigint, (subtotal*100)::bigint
		FROM orders WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, workspaceID, orderID).
		Scan(&status, &orderDate, &net, &tax, &subtotal)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.SaleReversal{}, ErrNotFound
	}
	if err != nil {
		return domain.SaleReversal{}, err
	}

	var saved domain.SaleReversal
	err = tx.QueryRow(ctx, `
		SELECT id, token, kind, reversal_date, reason, net_cents, tax_cents, confirmation
		FROM sale_reversals WHERE order_id = $1 AND token = $2`, orderID, request.Token).
		Scan(&saved.ID, &saved.Token, &saved.Kind, &saved.Date, &saved.Reason, &saved.NetCents, &saved.TaxCents, &saved.Confirmation)
	if err == nil {
		if request.Confirmation != saved.Confirmation {
			return domain.SaleReversal{}, ErrInvalidReversal
		}
		return saved, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.SaleReversal{}, err
	}
	if err := checkDrawerDay(ctx, tx, workspaceID, request.Date); err != nil {
		return domain.SaleReversal{}, err
	}
	date := request.Date.Format("2006-01-02")
	if status != domain.OrderStatusFulfilled || date < orderDate ||
		(request.Kind == domain.SaleVoid && date != orderDate) {
		return domain.SaleReversal{}, ErrInvalidReversal
	}

	var invoiceID int
	err = tx.QueryRow(ctx, `
		SELECT id FROM invoices WHERE workspace_id = $1 AND order_id = $2
		AND status = 'paid' AND amount = amount_paid AND (amount*100)::bigint = $3 FOR UPDATE`,
		workspaceID, orderID, net+tax).Scan(&invoiceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.SaleReversal{}, ErrInvalidReversal
	}
	if err != nil {
		return domain.SaleReversal{}, err
	}

	rows, err := tx.Query(ctx, `
		SELECT i.id, i.product_id, i.quantity, i.pack_units, (i.line_total*100)::bigint,
		       (i.unit_cost_snapshot*100)::bigint,
		       COALESCE((SELECT sum(ri.quantity) FROM sale_reversal_items ri WHERE ri.item_id = i.id), 0)::int
		FROM order_items i WHERE i.order_id = $1 ORDER BY i.id`, orderID)
	if err != nil {
		return domain.SaleReversal{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reversibleItem, error) {
		var item reversibleItem
		err := row.Scan(&item.id, &item.product, &item.quantity, &item.pack, &item.net, &item.unitCost, &item.reversed)
		return item, err
	})
	if err != nil {
		return domain.SaleReversal{}, err
	}
	if len(items) == 0 {
		return domain.SaleReversal{}, ErrInvalidReversal
	}
	if request.Kind == domain.SaleVoid {
		request.Items = make(map[int]domain.ReturnItem, len(items))
		for _, item := range items {
			if item.reversed != 0 {
				return domain.SaleReversal{}, ErrInvalidReversal
			}
			request.Items[item.id] = domain.ReturnItem{Quantity: item.quantity, Restock: true}
		}
	}
	request.NetCents, request.TaxCents = 0, 0
	var totalLineNet, knownCost int64
	selected := 0
	for _, item := range items {
		previous := totalLineNet
		totalLineNet += item.net
		if item.unitCost != nil {
			knownCost += *item.unitCost * int64(item.quantity) * int64(item.pack)
		}
		selection, ok := request.Items[item.id]
		if !ok {
			continue
		}
		if selection.Quantity <= 0 || selection.Quantity > item.quantity-item.reversed {
			return domain.SaleReversal{}, ErrInvalidReversal
		}
		selected++
		netShare := allocatedCents(net, totalLineNet, subtotal) - allocatedCents(net, previous, subtotal)
		taxShare := allocatedCents(tax, totalLineNet, subtotal) - allocatedCents(tax, previous, subtotal)
		before, after, qty := int64(item.reversed), int64(item.reversed+selection.Quantity), int64(item.quantity)
		request.NetCents += allocatedCents(netShare, after, qty) - allocatedCents(netShare, before, qty)
		request.TaxCents += allocatedCents(taxShare, after, qty) - allocatedCents(taxShare, before, qty)
	}
	if selected == 0 || selected != len(request.Items) || totalLineNet != subtotal ||
		(subtotal == 0 && net+tax != 0) {
		return domain.SaleReversal{}, ErrInvalidReversal
	}

	var originalTenders []domain.ReversalTender
	request.Tenders, originalTenders, err = reversalTenders(ctx, tx, workspaceID, invoiceID, net+tax, request.NetCents+request.TaxCents)
	if err != nil {
		return domain.SaleReversal{}, err
	}
	expected := request.Confirmation
	quote := request.Quote
	request.Confirmation = ""
	request.Quote = false
	payload, err := json.Marshal(struct {
		WorkspaceID, OrderID, ActorID int
		Reversal                      domain.SaleReversal
	}{workspaceID, orderID, actor.ID, request})
	if err != nil {
		return domain.SaleReversal{}, err
	}
	digest := sha256.Sum256(payload)
	request.Confirmation = hex.EncodeToString(digest[:])
	if quote {
		return request, nil
	}
	if request.Confirmation != expected {
		return domain.SaleReversal{}, ErrInvalidReversal
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO sale_reversals (order_id, token, kind, reversal_date, reason, actor_id, actor_email, net_cents, tax_cents, confirmation)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING id`, orderID, request.Token, request.Kind, date,
		request.Reason, actor.ID, actor.Email, request.NetCents, request.TaxCents, request.Confirmation).Scan(&request.ID)
	if err != nil {
		return domain.SaleReversal{}, err
	}
	restocks := make(map[int]int)
	var restoredCost int64
	for _, item := range items {
		selection, ok := request.Items[item.id]
		if !ok {
			continue
		}
		var cost *int64
		if selection.Restock {
			units := item.pack * selection.Quantity
			restocks[item.product] += units
			if item.unitCost != nil {
				amount := *item.unitCost * int64(units)
				cost = &amount
				restoredCost += amount
			}
		} else {
			zero := int64(0)
			cost = &zero
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO sale_reversal_items (reversal_id, item_id, quantity, restocked, cost_cents)
			VALUES ($1,$2,$3,$4,$5)`, request.ID, item.id, selection.Quantity, selection.Restock, cost); err != nil {
			return domain.SaleReversal{}, err
		}
	}

	products := make([]int, 0, len(restocks))
	for id := range restocks {
		products = append(products, id)
	}
	sort.Ints(products)
	for _, product := range products {
		var id int
		if err := tx.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND id = $2 FOR UPDATE`,
			workspaceID, product).Scan(&id); err != nil {
			return domain.SaleReversal{}, err
		}
		if _, err := moveStock(ctx, tx, workspaceID, product, restocks[product], domain.StockReturned, request.Reason, orderID, actor); err != nil {
			return domain.SaleReversal{}, err
		}
	}
	for _, tender := range request.Tenders {
		if _, err := tx.Exec(ctx, `
			INSERT INTO sale_reversal_tenders (reversal_id,payment_id,method,amount_cents)
			VALUES ($1,$2,$3,$4)`, request.ID, tender.PaymentID, tender.Method, tender.Cents); err != nil {
			return domain.SaleReversal{}, err
		}
	}
	if err := postSaleReversal(ctx, tx, workspaceID, orderID, orderDate, net, tax, knownCost, originalTenders, request, restoredCost); err != nil {
		return domain.SaleReversal{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.SaleReversal{}, fmt.Errorf("commit sale reversal: %w", err)
	}
	return request, nil
}

func reversalTenders(ctx context.Context, tx pgx.Tx, workspaceID, invoiceID int, original, amount int64) ([]domain.ReversalTender, []domain.ReversalTender, error) {
	rows, err := tx.Query(ctx, `
		SELECT p.id, p.method, (p.amount*100)::bigint,
		       COALESCE((SELECT sum(t.amount_cents) FROM sale_reversal_tenders t WHERE t.payment_id = p.id), 0)::bigint
		FROM invoice_payments p WHERE p.workspace_id = $1 AND p.invoice_id = $2 ORDER BY p.id`, workspaceID, invoiceID)
	if err != nil {
		return nil, nil, err
	}
	type tender struct {
		paymentID int
		method    string
		paid      int64
		reversed  int64
	}
	tenders, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tender, error) {
		var t tender
		err := row.Scan(&t.paymentID, &t.method, &t.paid, &t.reversed)
		return t, err
	})
	if err != nil {
		return nil, nil, err
	}
	var paid int64
	var allocations, originals []domain.ReversalTender
	for _, t := range tenders {
		paid += t.paid
		originals = append(originals, domain.ReversalTender{PaymentID: t.paymentID, Method: t.method, Cents: t.paid})
		reverse := min(amount, t.paid-t.reversed)
		if reverse <= 0 {
			continue
		}
		allocations = append(allocations, domain.ReversalTender{
			PaymentID: t.paymentID, Method: t.method, Cents: reverse,
		})
		amount -= reverse
	}
	if paid != original || amount != 0 {
		return nil, nil, ErrInvalidReversal
	}
	return allocations, originals, nil
}

// postSaleReversal establishes a matching sale journal on the first reversal.
// The accounting foundation does not yet journal all sales, so the legacy
// ledger remains the source for collections across the entire workspace.
func postSaleReversal(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, saleDate string,
	net, tax, cost int64, original []domain.ReversalTender, reversal domain.SaleReversal, returnedCost int64,
) error {
	accounts := map[string]int64{}
	templates := []accounting.AccountTemplate{
		{Code: "4090", Name: "POS sales", Group: 4, NormalSide: "credit"},
		{Code: "1141", Name: "Recorded POS noncash tender clearing", Group: 1, NormalSide: "debit"},
	}
	for _, account := range accounting.StarterCatalog() {
		switch account.Code {
		case "1100", "1160", "2130", "5100":
			templates = append(templates, account)
		}
	}
	for _, account := range templates {
		if _, err := tx.Exec(ctx, `
			INSERT INTO accounting_accounts (workspace_id,code,name,account_group,normal_side)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT (workspace_id,code) DO NOTHING`,
			workspaceID, account.Code, account.Name, account.Group, account.NormalSide); err != nil {
			return err
		}
		var id int64
		if err := tx.QueryRow(ctx, `
			SELECT id FROM accounting_accounts
			WHERE workspace_id = $1 AND code = $2 AND account_group = $3 AND normal_side = $4 AND active`,
			workspaceID, account.Code, account.Group, account.NormalSide).Scan(&id); err != nil {
			return fmt.Errorf("resolve POS account %s: %w", account.Code, err)
		}
		accounts[account.Code] = id
	}
	saleAccounts := accounting.SaleAccounts{
		Revenue: accounts["4090"], TaxPayable: accounts["2130"], Inventory: accounts["1160"], COGS: accounts["5100"],
	}
	linesFor := func(net, tax, cost int64, tenders []domain.ReversalTender) ([]accounting.Line, error) {
		var recorded []accounting.Tender
		for _, t := range tenders {
			id := accounts["1141"]
			if t.Method == domain.PayCash {
				id = accounts["1100"]
			}
			recorded = append(recorded, accounting.Tender{AccountID: id, Cents: t.Cents})
		}
		return accounting.SaleLines(saleAccounts, net, tax, cost, recorded)
	}
	source := fmt.Sprintf("pos-sale:%d", orderID)
	// The original sale's journal, if posted, is what the reversal
	// reverses (#575).
	var saleJournal int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE((SELECT id FROM accounting_journals WHERE workspace_id = $1 AND source_key = $2 AND posted), 0)`,
		workspaceID, source).Scan(&saleJournal); err != nil {
		return err
	}
	if saleJournal == 0 && net+tax+cost > 0 {
		lines, err := linesFor(net, tax, cost, original)
		if err != nil {
			return err
		}
		date, err := time.Parse(time.DateOnly, saleDate)
		if err != nil {
			return err
		}
		if saleJournal, err = accounting.Post(ctx, tx, accounting.Journal{
			WorkspaceID: int64(workspaceID), Date: date, SourceKey: source, Description: "Original POS sale", Lines: lines,
		}); err != nil {
			return err
		}
	}
	if reversal.NetCents+reversal.TaxCents+returnedCost == 0 {
		return nil
	}
	lines, err := linesFor(reversal.NetCents, reversal.TaxCents, returnedCost, reversal.Tenders)
	if err != nil {
		return err
	}
	for i := range lines {
		lines[i].DebitCents, lines[i].CreditCents = lines[i].CreditCents, lines[i].DebitCents
	}
	_, err = accounting.Post(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: reversal.Date, SourceKey: fmt.Sprintf("pos-reversal:%d", reversal.ID),
		Description: "POS sale " + reversal.Kind, Lines: lines, Reverses: saleJournal,
	})
	return err
}
