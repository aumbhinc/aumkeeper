package repository

import (
	"context"
	"fmt"
	"math/big"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"github.com/jackc/pgx/v5"
)

// stockValue is what a product's stock on hand is worth, in whole cents, so
// that everything bought is either still on the shelf or in the cost of
// goods sold (#578). An average cost per unit can't do that however many
// decimals it has: 200 at $3.00 and 100 at $4.00 average to $3.3333…, and
// 300 × $3.3333 is $999.99. So the average is kept as the exact fraction it
// came from (cents of stock over units), and value is only ever rounded for
// a whole quantity. A sale costs the value before it less the value after
// it, so the sale that empties the shelf takes exactly what is left.
type stockValue struct {
	qty  int64 // single units on hand
	cost int64 // products.cost in ten-thousandths of a dollar; 0 means unknown

	// The average is cents/units. carry is the cent by which rounded returns
	// differ from it; it leaves with the last unit.
	cents, units, carry int64
}

// stockValueColumns are what scanStockValue reads, from products.
const stockValueColumns = `stock_quantity, (cost * 10000)::bigint, cost_basis_cents, cost_basis_units, cost_carry_cents`

func (s *stockValue) fields() []any {
	return []any{&s.qty, &s.cost, &s.cents, &s.units, &s.carry}
}

// settle drops a basis that no longer matches the product's cost: the owner
// typed a new one, or the product is from before #578. The cost itself is
// then the average.
func (s *stockValue) settle() {
	if s.units <= 0 || divRound(s.cents, 100, s.units) != s.cost {
		s.cents, s.units, s.carry = s.cost, 100, 0
	}
}

// at is the value of q units, in cents.
func (s *stockValue) at(q int64) int64 {
	if q <= 0 || s.cost == 0 {
		return 0
	}
	return max(0, divRound(s.cents, q, s.units)+s.carry)
}

// take removes units and returns their cost in cents.
func (s *stockValue) take(units int64) int64 {
	before := s.at(s.qty)
	s.qty -= units
	return before - s.at(s.qty)
}

// receive adds a delivery of units that cost cents in all. With no cost
// yet, the stock already on hand takes the delivery's cost.
func (s *stockValue) receive(units, cents int64) {
	if s.cost == 0 || s.qty <= 0 {
		s.cents, s.units = cents, units
	} else {
		s.cents, s.units = s.at(s.qty)+cents, s.qty+units
	}
	s.carry = 0
	s.qty += units
	s.cost = divRound(s.cents, 100, s.units)
}

// restore puts back units that left at a cost of cents in all. Units that
// left at today's average keep it; units that left at another cost move it.
func (s *stockValue) restore(units, cents int64) {
	if s.cost == 0 {
		s.qty += units
		return
	}
	worth, qty := s.at(s.qty)+cents, s.qty+units
	carry := worth - divRound(s.cents, qty, s.units)
	cost := divRound(worth, 100, qty)
	if carry >= -1 && carry <= 1 || cost == 0 {
		s.carry = carry
	} else {
		s.cents, s.units, s.carry, s.cost = worth, qty, 0, cost
	}
	s.qty = qty
}

// divRound is a×b/c rounded half up, for a, b ≥ 0 and c > 0. The product can
// pass 64 bits.
func divRound(a, b, c int64) int64 {
	n := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	n.Add(n.Lsh(n, 1), big.NewInt(c))
	return n.Quo(n, new(big.Int).Lsh(big.NewInt(c), 1)).Int64()
}

// lockStockValue locks a product and reads its stock value.
func lockStockValue(ctx context.Context, tx pgx.Tx, workspaceID, productID int) (stockValue, error) {
	var s stockValue
	err := tx.QueryRow(ctx, `SELECT `+stockValueColumns+` FROM products WHERE workspace_id = $1 AND id = $2 FOR UPDATE`,
		workspaceID, productID).Scan(s.fields()...)
	if err != nil {
		return s, err
	}
	s.settle()
	return s, nil
}

// saveStockValue stores the average cost. The quantity is moveStock's.
func saveStockValue(ctx context.Context, tx pgx.Tx, workspaceID, productID int, s stockValue) error {
	if _, err := tx.Exec(ctx, `
		UPDATE products SET cost = $3::numeric / 10000, cost_basis_cents = $4, cost_basis_units = $5, cost_carry_cents = $6
		WHERE workspace_id = $1 AND id = $2`, workspaceID, productID, s.cost, s.cents, s.units, s.carry); err != nil {
		return fmt.Errorf("update cost: %w", err)
	}
	return nil
}

// restoreStock puts units of a product back on the shelf. cents is the cost
// they left at, as posted; nil when it wasn't known, and they then come back
// at today's average.
func restoreStock(ctx context.Context, tx pgx.Tx, workspaceID, productID, units int, cents *int64, reason, note string, orderID int, by domain.User) error {
	s, err := lockStockValue(ctx, tx, workspaceID, productID)
	if err != nil {
		return fmt.Errorf("lock product: %w", err)
	}
	if cents != nil {
		was, had := s.cost, s.qty
		s.restore(int64(units), *cents)
		if err := saveStockValue(ctx, tx, workspaceID, productID, s); err != nil {
			return err
		}
		if s.cost != was {
			var code string
			if err := tx.QueryRow(ctx, `SELECT currency FROM workspaces WHERE id = $1`, workspaceID).Scan(&code); err != nil {
				return fmt.Errorf("read currency: %w", err)
			}
			cur := currency.For(code)
			if err := logEvents(ctx, tx, workspaceID, productID, by, fmt.Sprintf("Cost %s → %s from %d put back (average with %d on hand)",
				costText(cur, float64(was)/1e4), costText(cur, float64(s.cost)/1e4), units, had)); err != nil {
				return err
			}
		}
	}
	_, err = moveStock(ctx, tx, workspaceID, productID, units, reason, note, orderID, by)
	return err
}
