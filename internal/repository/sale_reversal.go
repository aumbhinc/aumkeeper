package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	sold                                  domain.TaxedLine
	// tracked is whether the sale took stock for this line (#1158).
	tracked bool
	// ingredientCost and ingredientEstimate are the two parts of the cost of
	// a dish that lists ingredients, for the whole line (#1529).
	ingredientCost, ingredientEstimate *int64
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
	var inclusive bool
	err = tx.QueryRow(ctx, `
		SELECT status, order_date::text, ((total-tax)*100)::bigint,
		       (tax*100)::bigint, (subtotal*100)::bigint, tax_inclusive
		FROM orders WHERE workspace_id = $1 AND id = $2 FOR UPDATE`, workspaceID, orderID).
		Scan(&status, &orderDate, &net, &tax, &subtotal, &inclusive)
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
		SELECT oi.id, oi.product_id, oi.quantity, oi.pack_units, (oi.line_total*100)::bigint,
		       (oi.unit_cost_snapshot*100)::bigint, oi.stock_tracked,
		       oi.ingredient_cost_cents, oi.ingredient_estimate_cents,
		       COALESCE((SELECT sum(ri.quantity) FROM sale_reversal_items ri WHERE ri.item_id = oi.id), 0)::int, `+soldColumns+`
		FROM order_items oi WHERE oi.order_id = $1 ORDER BY oi.id`, orderID)
	if err != nil {
		return domain.SaleReversal{}, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (reversibleItem, error) {
		var item reversibleItem
		err := row.Scan(append([]any{&item.id, &item.product, &item.quantity, &item.pack, &item.net, &item.unitCost, &item.tracked, &item.ingredientCost, &item.ingredientEstimate, &item.reversed}, soldDest(&item.sold)...)...)
		item.sold.Total = item.net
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
	sold := make([]domain.TaxedLine, len(items))
	for i, item := range items {
		sold[i] = item.sold
	}
	// Each line gives back its own net and tax, as they were when it sold.
	shares, ok := domain.ShareSale(sold, net, tax, inclusive)
	if !ok {
		return domain.SaleReversal{}, ErrInvalidReversal
	}
	type returned struct{ net, tax int64 }
	gaveBack := make(map[int]returned, len(request.Items))
	var totalLineNet, knownCost int64
	selected := 0
	for i, item := range items {
		totalLineNet += item.net
		if item.unitCost != nil && item.tracked { // as postSale posts it
			knownCost += *item.unitCost * int64(item.quantity) * int64(item.pack)
		}
		if item.ingredientCost != nil {
			knownCost += *item.ingredientCost
		}
		selection, ok := request.Items[item.id]
		if !ok {
			continue
		}
		if selection.Quantity <= 0 || selection.Quantity > item.quantity-item.reversed {
			return domain.SaleReversal{}, ErrInvalidReversal
		}
		if !item.tracked && selection.Restock {
			// There is no stock for a dish to go back to, and the receipt
			// must not say so.
			selection.Restock = false
			request.Items[item.id] = selection
		}
		selected++
		lineNet, lineTax := shares[i].Units(int64(item.reversed), int64(item.reversed+selection.Quantity), int64(item.quantity))
		gaveBack[item.id] = returned{lineNet, lineTax}
		request.NetCents += lineNet
		request.TaxCents += lineTax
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
	// restoredCost goes back to inventory; damagedCost (units not fit to
	// sell again) moves from cost of goods sold to a write-down (#584).
	var restoredCost, damagedCost int64
	var uncooked []int // voided lines whose ingredients go back
	for _, item := range items {
		selection, ok := request.Items[item.id]
		if !ok {
			continue
		}
		// cost is what the reports give back; restoredCost and damagedCost
		// are what the books do. A made-to-order dish posted no cost, so the
		// books give none back. Its estimate comes back only when the sale is
		// voided: the food of a refunded dish was still used. The same holds
		// for a dish that lists ingredients: a refund leaves them used and
		// their cost in cost of goods, and a void puts both back.
		var cost *int64
		if item.ingredientCost != nil && request.Kind == domain.SaleVoid {
			uncooked = append(uncooked, item.id)
			restoredCost += *item.ingredientCost
			if item.ingredientEstimate != nil {
				amount := *item.ingredientCost + *item.ingredientEstimate
				cost = &amount
			}
		} else if selection.Restock || !item.tracked && request.Kind == domain.SaleVoid {
			units := item.pack * selection.Quantity
			if item.tracked {
				restocks[item.product] += units
			}
			if item.unitCost != nil {
				amount := *item.unitCost * int64(units)
				cost = &amount
				if item.tracked {
					restoredCost += amount
				}
			}
		} else {
			zero := int64(0)
			cost = &zero
			if item.unitCost != nil && item.tracked {
				damagedCost += *item.unitCost * int64(item.pack*selection.Quantity)
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO sale_reversal_items (reversal_id, item_id, quantity, restocked, cost_cents, net_cents, tax_cents)
			VALUES ($1,$2,$3,$4,$5,$6,$7)`, request.ID, item.id, selection.Quantity, selection.Restock, cost, gaveBack[item.id].net, gaveBack[item.id].tax); err != nil {
			return domain.SaleReversal{}, err
		}
	}

	back, err := ingredientsTaken(ctx, tx, uncooked)
	if err != nil {
		return domain.SaleReversal{}, err
	}
	for product, n := range back {
		restocks[product] += n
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
	if err := postSaleReversal(ctx, tx, workspaceID, orderID, orderDate, net, tax, knownCost, originalTenders, request, restoredCost, damagedCost); err != nil {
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

// postSaleReversal posts a reversal's journal, linked to its sale's. Sales
// now post their journal when they are made (#577); a sale from before
// that gets a matching journal on its first reversal. The legacy ledger
// remains the source for collections across the entire workspace.
func postSaleReversal(ctx context.Context, tx pgx.Tx, workspaceID, orderID int, saleDate string,
	net, tax, cost int64, original []domain.ReversalTender, reversal domain.SaleReversal, returnedCost, damagedCost int64,
) error {
	accounts, err := posAccounts(ctx, tx, workspaceID)
	if err != nil {
		return err
	}
	saleAccounts := posSaleAccounts(accounts)
	linesFor := func(net, tax, cost int64, tenders []domain.ReversalTender) ([]accounting.Line, error) {
		var recorded []accounting.Tender
		for _, t := range tenders {
			recorded = append(recorded, posTender(accounts, t.Method, t.Cents))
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
	// An invoiced order (online pickup, or an order invoiced on the invoice
	// page) has no counter sale journal: its sale is in the invoice's issue
	// journal and its money in the payment journals. The reversal reverses
	// those. Posting a backdated sale here would book the sale twice and
	// leave the original in the books after a full refund. A free order's
	// invoice has only a cost journal, so that is what is reversed (#1656).
	if saleJournal == 0 {
		var invoiceID int
		var issueJournal int64
		err := tx.QueryRow(ctx, `
			SELECT i.id, j.id FROM invoices i
			JOIN accounting_journals j ON j.workspace_id = i.workspace_id AND j.posted
				AND j.source_key IN ('invoice-issue:' || i.id::text, 'invoice-cost:' || i.id::text)
			WHERE i.workspace_id = $1 AND i.order_id = $2 AND i.status <> 'void'
			ORDER BY i.id DESC, (j.source_key = 'invoice-issue:' || i.id::text) DESC LIMIT 1`, workspaceID, orderID).Scan(&invoiceID, &issueJournal)
		switch {
		case err == nil:
			// Invoices issued before cost posted with them get their cost
			// now, dated with the sale, so the restock below has a cost of
			// goods to come back from.
			date, perr := time.Parse(time.DateOnly, saleDate)
			if perr != nil {
				return perr
			}
			if err := postInvoiceCost(ctx, tx, workspaceID, invoiceID, date, 0); err != nil {
				return err
			}
			saleJournal = issueJournal
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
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
	if reversal.NetCents+reversal.TaxCents+returnedCost+damagedCost == 0 {
		return nil
	}
	lines, err := linesFor(reversal.NetCents, reversal.TaxCents, returnedCost, reversal.Tenders)
	if err != nil {
		return err
	}
	for i := range lines {
		lines[i].DebitCents, lines[i].CreditCents = lines[i].CreditCents, lines[i].DebitCents
	}
	// A damaged unit doesn't come back to stock, and its cost is no longer
	// the cost of a sale: it is an inventory loss, shown as one.
	if damagedCost > 0 {
		lines = append(lines,
			accounting.Line{AccountID: accounts["5190"], DebitCents: damagedCost},
			accounting.Line{AccountID: accounts["5100"], CreditCents: damagedCost})
	}
	_, err = accounting.Post(ctx, tx, accounting.Journal{
		WorkspaceID: int64(workspaceID), Date: reversal.Date, SourceKey: fmt.Sprintf("pos-reversal:%d", reversal.ID),
		Description: "POS sale " + reversal.Kind, Lines: lines, Reverses: saleJournal,
	})
	return err
}
