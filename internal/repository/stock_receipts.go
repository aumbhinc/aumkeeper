package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReceiptInput is a delivery as entered on the stock form (#434).
type ReceiptInput struct {
	// PackID is the pack size it was counted in; 0 for single units.
	PackID int
	// PackUnits is the size of a pack that is not one of the product's: the
	// case a supplier delivers in, which the shop need not sell (#1743). 2 to
	// MaxPackUnits, never together with PackID; 0 when not used. Unlike an order line's,
	// it can't be 1: single units are a receipt without a pack.
	PackUnits int
	// Packs is how many of that pack (or units) arrived.
	Packs int
	// PackCostCents is the cost of one pack (or unit); nil when not entered.
	PackCostCents *int64
	VendorRef     string
	Note          string
	// Key is the form's one-time key: a second submission receives nothing.
	Key string
}

// Receipt is a recorded delivery.
type Receipt struct {
	ID          int64
	ProductID   int
	MovementID  int64
	PackName    string // "" for single units
	PackUnits   int
	Packs       int
	Units       int
	PackCost    *float64
	UnitCost    *float64
	CostBefore  float64
	CostAfter   float64
	StockBefore int
	StockAfter  int
	VendorRef   string
	Note        string
	UserEmail   string
	CreatedAt   time.Time
	// Duplicate is set when the key had already been used: nothing new
	// was received and this is the earlier receipt.
	Duplicate bool
}

// Receipt errors. The handler turns them into form messages.
var (
	ErrReceiptQuantity = errors.New("receipt quantity must be a whole number above zero")
	ErrReceiptPack     = errors.New("receipt pack size is not one of this product's or is out of range")
	ErrReceiptCost     = errors.New("receipt cost is out of range")
	ErrReceiptText     = errors.New("receipt reference or note is too long")
	ErrReceiptKey      = errors.New("receipt form key is missing or malformed")
	// ErrReceiptKeyUsed: the form key already recorded a delivery of
	// another product. Nothing is received, and the other product's
	// receipt is never reported as this one.
	ErrReceiptKeyUsed = errors.New("receipt form key was used for another product")
)

// MaxReceiptUnits caps one delivery, in single units.
const MaxReceiptUnits = 10_000_000

// MaxPackUnits caps a pack's size, as for the packs a product is sold in.
const MaxPackUnits = 100_000

const maxStock = 2147483647

func validReceiptKey(k string) bool {
	if len(k) < 16 || len(k) > 64 {
		return false
	}
	for _, c := range k {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ReceiveStock records a delivery: stock rises by the units received, the
// product cost becomes the average of the stock on hand and this delivery
// when a cost is entered, and the receipt, stock movement and cost change
// are written in one transaction. Reusing in.Key returns the first receipt
// with Duplicate set and changes nothing.
func ReceiveStock(ctx context.Context, pool *pgxpool.Pool, ws, productID int, in ReceiptInput, by domain.User) (Receipt, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Receipt{}, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	rc, err := ReceiveStockTx(ctx, tx, ws, productID, in, by)
	if errors.Is(err, errReceiptRace) {
		_ = tx.Rollback(ctx)
		return priorReceipt(ctx, pool, ws, productID, in.Key)
	}
	if err != nil {
		return Receipt{}, err
	}
	if rc.Duplicate {
		return rc, nil
	}
	if err := tx.Commit(ctx); err != nil {
		var pgErr interface{ SQLState() string }
		if errors.As(err, &pgErr) && pgErr.SQLState() == "23505" {
			return priorReceipt(ctx, pool, ws, productID, in.Key)
		}
		return Receipt{}, fmt.Errorf("commit: %w", err)
	}
	return rc, nil
}

// ReceiveStockTx is ReceiveStock inside the caller's transaction, so a
// purchase order can receive several lines at once. On a duplicate key it
// returns the earlier receipt and writes nothing.
func ReceiveStockTx(ctx context.Context, tx pgx.Tx, ws, productID int, in ReceiptInput, by domain.User) (Receipt, error) {
	in.VendorRef = strings.Join(strings.Fields(in.VendorRef), " ")
	in.Note = strings.TrimSpace(in.Note)
	switch {
	case !validReceiptKey(in.Key):
		return Receipt{}, ErrReceiptKey
	case in.Packs <= 0 || in.Packs > MaxReceiptUnits:
		return Receipt{}, ErrReceiptQuantity
	case in.PackUnits != 0 && (in.PackID != 0 || in.PackUnits < 2 || in.PackUnits > MaxPackUnits):
		return Receipt{}, ErrReceiptPack
	case in.PackCostCents != nil && (*in.PackCostCents < 0 || *in.PackCostCents > 99_999_999_999):
		return Receipt{}, ErrReceiptCost
	case utf8.RuneCountInString(in.VendorRef) > 80 || utf8.RuneCountInString(in.Note) > 500:
		return Receipt{}, ErrReceiptText
	}
	if err := shareWorkspace(ctx, tx, ws); err != nil {
		return Receipt{}, err
	}
	stock, err := lockStockValue(ctx, tx, ws, productID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Receipt{}, ErrNotFound
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("lock product: %w", err)
	}
	have, cost := int(stock.qty), float64(stock.cost)/1e4
	var code string
	if err := tx.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1`, ws).Scan(&code); err != nil {
		return Receipt{}, fmt.Errorf("read currency: %w", err)
	}
	// With the product locked, an earlier receipt with this key is visible.
	if prior, err := receiptBy(ctx, tx, ws, `r.request_key = $2`, in.Key); err == nil {
		if prior.ProductID != productID {
			return Receipt{}, ErrReceiptKeyUsed
		}
		prior.Duplicate = true
		return prior, nil
	} else if !errors.Is(err, ErrNotFound) {
		return Receipt{}, err
	}
	cur := currency.For(code)
	packName, packUnits := "", 1
	if in.PackUnits != 0 {
		packName, packUnits = fmt.Sprintf("Case of %d", in.PackUnits), in.PackUnits
	}
	if in.PackID != 0 {
		err := tx.QueryRow(ctx, `SELECT name, units FROM product_packs WHERE workspace_id = $1 AND product_id = $2 AND id = $3`,
			ws, productID, in.PackID).Scan(&packName, &packUnits)
		if errors.Is(err, pgx.ErrNoRows) {
			return Receipt{}, ErrReceiptPack
		}
		if err != nil {
			return Receipt{}, fmt.Errorf("read pack: %w", err)
		}
	}
	units := int64(in.Packs) * int64(packUnits)
	if units > MaxReceiptUnits || int64(have)+units > maxStock {
		return Receipt{}, ErrReceiptQuantity
	}
	if in.PackCostCents != nil {
		// Average the stock on hand with this delivery, whose value is
		// packs × pack cost: never rebuilt from a rounded per-unit cost.
		stock.receive(units, int64(in.Packs)**in.PackCostCents)
		if err := saveStockValue(ctx, tx, ws, productID, stock); err != nil {
			return Receipt{}, err
		}
		after := float64(stock.cost) / 1e4
		if costTenK(after) != costTenK(cost) {
			summary := fmt.Sprintf("Cost %s → %s from a delivery of %d (average with %d on hand)", costText(cur, cost), costText(cur, after), units, have)
			if err := logEvents(ctx, tx, ws, productID, by, summary); err != nil {
				return Receipt{}, err
			}
		}
	}
	bal, err := moveStock(ctx, tx, ws, productID, int(units), domain.StockReceived, receiptMovementNote(cur, in, packName, packUnits), 0, by)
	if err != nil {
		return Receipt{}, err
	}
	var id int64
	err = tx.QueryRow(ctx, `
		INSERT INTO stock_receipts (workspace_id, product_id, movement_id, pack_id, pack_name, pack_units, packs, units,
		    pack_cost, unit_cost, cost_before, cost_after, stock_before, vendor_ref, note, request_key, user_id, user_email)
		SELECT $1, $2, currval(pg_get_serial_sequence('stock_movements', 'id')), NULLIF($3::bigint, 0), $4, $5::int, $6::int, $7::int,
		    $8::numeric / 100, round($8::numeric / 100 / $5::int, 4), $9::numeric, p.cost, $10::int, $11, $12, $13, $14, $15
		FROM products p WHERE p.workspace_id = $1 AND p.id = $2
		ON CONFLICT (workspace_id, request_key) DO NOTHING
		RETURNING id`,
		ws, productID, in.PackID, packName, packUnits, in.Packs, units, in.PackCostCents, cost, have,
		in.VendorRef, in.Note, in.Key, nullIfZero(by.ID), by.Email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		// The key was used for another product in the meantime: the
		// caller rolls back and reports the earlier receipt.
		return Receipt{}, errReceiptRace
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("record receipt: %w", err)
	}
	rc, err := receiptBy(ctx, tx, ws, `r.id = $2`, id)
	if err != nil {
		return Receipt{}, err
	}
	rc.StockAfter = bal
	return rc, nil
}

var errReceiptRace = errors.New("receipt key used concurrently")

// costTenK is a unit cost in ten-thousandths of a dollar, the precision
// product cost is kept to (#578).
func costTenK(v float64) int64 { return int64(math.Round(v * 1e4)) }

// costText shows a unit cost in the business's currency: to the cent when
// it is a whole number of cents, otherwise with the 4 decimals it is kept
// to, without trailing zeros ("$3.00", "$1.096", "$3.3333"). A currency
// shown without cents shows the cost as it shows any amount.
func costText(cur currency.Currency, v float64) string {
	t := costTenK(v)
	if t%100 == 0 || cur.Decimals < 2 {
		return cur.PlainAmount(v)
	}
	extra := strings.TrimRight(fmt.Sprintf("%02d", t%100), "0")
	return cur.Plain(t/100) + extra
}

// receiptMovementNote is the stock history line: what arrived, the
// reference and cost, then the person's note.
func receiptMovementNote(cur currency.Currency, in ReceiptInput, packName string, packUnits int) string {
	var parts []string
	switch {
	case in.PackUnits != 0: // the name says the size
		parts = append(parts, fmt.Sprintf("%d × %s", in.Packs, packName))
	case packName != "":
		parts = append(parts, fmt.Sprintf("%d × %s (%d each)", in.Packs, packName, packUnits))
	}
	if in.VendorRef != "" {
		parts = append(parts, "Ref "+in.VendorRef)
	}
	if in.PackCostCents != nil {
		per := "unit"
		if packName != "" {
			per = packName
		}
		parts = append(parts, fmt.Sprintf("%s per %s", cur.Plain(*in.PackCostCents), per))
	}
	if in.Note != "" {
		parts = append(parts, in.Note)
	}
	note := strings.Join(parts, " · ")
	if utf8.RuneCountInString(note) > 500 {
		note = string([]rune(note)[:499]) + "…"
	}
	return note
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func receiptBy(ctx context.Context, q querier, ws int, where string, arg any) (Receipt, error) {
	var rc Receipt
	var movement *int64
	err := q.QueryRow(ctx, `
		SELECT r.id, r.product_id, r.movement_id, r.pack_name, r.pack_units, r.packs, r.units,
		       r.pack_cost::float8, r.unit_cost::float8, r.cost_before::float8, r.cost_after::float8,
		       r.stock_before, r.vendor_ref, r.note, r.user_email, r.created_at
		FROM stock_receipts r WHERE r.workspace_id = $1 AND `+where, ws, arg).Scan(
		&rc.ID, &rc.ProductID, &movement, &rc.PackName, &rc.PackUnits, &rc.Packs, &rc.Units,
		&rc.PackCost, &rc.UnitCost, &rc.CostBefore, &rc.CostAfter,
		&rc.StockBefore, &rc.VendorRef, &rc.Note, &rc.UserEmail, &rc.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Receipt{}, ErrNotFound
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("read receipt: %w", err)
	}
	if movement != nil {
		rc.MovementID = *movement
	}
	rc.StockAfter = rc.StockBefore + rc.Units
	return rc, nil
}

// priorReceipt is the receipt a concurrent submission of the same key
// recorded: a duplicate when it is this product's, ErrReceiptKeyUsed when
// it is another product's.
func priorReceipt(ctx context.Context, pool *pgxpool.Pool, ws, productID int, key string) (Receipt, error) {
	rc, err := ReceiptByKey(ctx, pool, ws, key)
	if err != nil {
		return Receipt{}, err
	}
	if rc.ProductID != productID {
		return Receipt{}, ErrReceiptKeyUsed
	}
	return rc, nil
}

// ReceiptByKey finds a receipt by its form key.
func ReceiptByKey(ctx context.Context, pool *pgxpool.Pool, ws int, key string) (Receipt, error) {
	rc, err := receiptBy(ctx, pool, ws, `r.request_key = $2`, key)
	if err == nil {
		rc.Duplicate = true
	}
	return rc, err
}

// ReceiptByID finds one of a product's receipts.
func ReceiptByID(ctx context.Context, pool *pgxpool.Pool, ws, productID int, id int64) (Receipt, error) {
	rc, err := receiptBy(ctx, pool, ws, `r.id = $2`, id)
	if err == nil && rc.ProductID != productID {
		return Receipt{}, ErrNotFound
	}
	return rc, err
}
