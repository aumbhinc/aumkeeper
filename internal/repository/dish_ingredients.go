package repository

// Tracked ingredients of made-to-order dishes (#1529). A dish either lists
// ingredients, and a sale takes them out of stock and posts their recorded
// cost, or it lists none, and its cost is the owner's estimate that the
// books never see (#1161). Never both, so food is never counted twice here.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	// ErrNotDish: only a made-to-order product can list ingredients.
	ErrNotDish = errors.New("the product is not made to order")
	// ErrIngredientUnusable: an ingredient is an active product of the same
	// business whose stock is tracked.
	ErrIngredientUnusable = errors.New("the product can't be an ingredient")
	// ErrIngredientNoCost: the ingredient has no cost to book.
	ErrIngredientNoCost = errors.New("the ingredient has no cost")
	// ErrTooManyIngredients: the dish already lists the most it can.
	ErrTooManyIngredients = errors.New("too many ingredients")
)

// uncountedWindow is how far back DishIngredients reports units sold that
// stock did not hold.
const uncountedWindow = 30 * 24 * time.Hour

// DishIngredientRepository keeps the ingredient lists of dishes.
type DishIngredientRepository struct{ repos *Repositories }

func NewDishIngredientRepository(r *Repositories) *DishIngredientRepository {
	return &DishIngredientRepository{repos: r}
}

const dishIngredientColumns = `p.id, p.sku, p.name, p.unit, p.stock_quantity, (p.cost * 100)::bigint, p.status = 'active' AND p.track_stock`

// List returns what the dish uses, by name.
func (r *DishIngredientRepository) List(ctx context.Context, workspaceID, dishID int) ([]domain.DishIngredient, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+dishIngredientColumns+`, d.units,
		       COALESCE((SELECT SUM(x.units - x.units_taken) FROM order_item_ingredients x
		                 JOIN order_items i ON i.id = x.item_id JOIN orders o ON o.id = i.order_id
		                 WHERE x.workspace_id = $1 AND x.product_id = d.ingredient_id AND i.product_id = d.dish_id
		                   AND o.status <> 'cancelled' AND o.created_at >= $3
		                   AND NOT EXISTS (SELECT 1 FROM sale_reversals v WHERE v.order_id = o.id AND v.kind = 'void')), 0)::int
		FROM dish_ingredients d JOIN products p ON p.workspace_id = d.workspace_id AND p.id = d.ingredient_id
		WHERE d.workspace_id = $1 AND d.dish_id = $2
		ORDER BY LOWER(p.name), p.id`, workspaceID, dishID, time.Now().Add(-uncountedWindow))
	if err != nil {
		return nil, fmt.Errorf("dish ingredients: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DishIngredient, error) {
		var d domain.DishIngredient
		err := row.Scan(&d.ProductID, &d.SKU, &d.Name, &d.Unit, &d.Stock, &d.CostCents, &d.Usable, &d.Units, &d.Uncounted)
		return d, err
	})
}

// Find returns up to 20 products whose name or SKU holds text and that the
// dish could use but doesn't list yet.
func (r *DishIngredientRepository) Find(ctx context.Context, workspaceID, dishID int, text string) ([]domain.DishIngredient, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+dishIngredientColumns+`
		FROM products p
		WHERE p.workspace_id = $1 AND p.id <> $2 AND p.status = 'active' AND p.track_stock
		  AND strpos(LOWER(p.name || ' ' || p.sku), LOWER($3)) > 0
		  AND NOT EXISTS (SELECT 1 FROM dish_ingredients d WHERE d.dish_id = $2 AND d.ingredient_id = p.id)
		ORDER BY LOWER(p.name), p.id LIMIT 20`, workspaceID, dishID, text)
	if err != nil {
		return nil, fmt.Errorf("find ingredients: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DishIngredient, error) {
		var d domain.DishIngredient
		err := row.Scan(&d.ProductID, &d.SKU, &d.Name, &d.Unit, &d.Stock, &d.CostCents, &d.Usable)
		return d, err
	})
}

// Set makes one dish use units of the ingredient, or stops using it when
// units is 0. Sales already made keep what they recorded.
func (r *DishIngredientRepository) Set(ctx context.Context, workspaceID, dishID, ingredientID, units int, by domain.User) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	// A sale locks the workspace row before it reads the list, so a list
	// never changes in the middle of a sale. Products are locked after it, as
	// a sale does.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID); err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	var tracked bool
	err = tx.QueryRow(ctx, `SELECT track_stock FROM products WHERE workspace_id = $1 AND id = $2`, workspaceID, dishID).Scan(&tracked)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read dish: %w", err)
	}
	var name string
	var usable bool
	var cost int64
	var was int
	err = tx.QueryRow(ctx, `
		SELECT p.name, p.status = 'active' AND p.track_stock, (p.cost * 100)::bigint,
		       COALESCE((SELECT units FROM dish_ingredients WHERE dish_id = $3 AND ingredient_id = p.id), 0)
		FROM products p WHERE p.workspace_id = $1 AND p.id = $2`, workspaceID, ingredientID, dishID).Scan(&name, &usable, &cost, &was)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrIngredientUnusable
	}
	if err != nil {
		return fmt.Errorf("read ingredient: %w", err)
	}
	if was == units { // a second tap
		return nil
	}
	summary := "No longer uses " + name
	if units == 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM dish_ingredients WHERE workspace_id = $1 AND dish_id = $2 AND ingredient_id = $3`,
			workspaceID, dishID, ingredientID); err != nil {
			return fmt.Errorf("remove ingredient: %w", err)
		}
	} else {
		switch {
		case tracked:
			return ErrNotDish
		case !usable || ingredientID == dishID:
			return ErrIngredientUnusable
		case cost <= 0:
			return ErrIngredientNoCost
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM dish_ingredients WHERE dish_id = $1`, dishID).Scan(&n); err != nil {
			return fmt.Errorf("count ingredients: %w", err)
		}
		if was == 0 && n >= domain.MaxDishIngredients {
			return ErrTooManyIngredients
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO dish_ingredients (workspace_id, dish_id, ingredient_id, units) VALUES ($1, $2, $3, $4)
			ON CONFLICT (dish_id, ingredient_id) DO UPDATE SET units = EXCLUDED.units, updated_at = NOW()`,
			workspaceID, dishID, ingredientID, units); err != nil {
			return fmt.Errorf("save ingredient: %w", err)
		}
		summary = fmt.Sprintf("Uses %d × %s", units, name)
	}
	if err := logEvents(ctx, tx, workspaceID, dishID, by, summary); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// recipeLine is one ingredient of a dish being sold.
type recipeLine struct {
	product, units int
	name           string
	stock          int
	cost           *int64 // cents for one unit, nil when none is recorded
}

// lockRecipes returns the ingredients of the made-to-order products among
// ids, by dish. It locks every product of the order, ingredients too, in id
// order in one go, so two sales can't deadlock. The caller holds the
// workspace row lock.
func lockRecipes(ctx context.Context, tx pgx.Tx, workspaceID int, ids []int) (map[int][]recipeLine, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ingredient_id FROM dish_ingredients WHERE workspace_id = $1 AND dish_id = ANY($2)`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("ingredients: %w", err)
	}
	used, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, fmt.Errorf("ingredients: %w", err)
	}
	if len(used) == 0 {
		return nil, nil
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM products WHERE workspace_id = $1 AND id = ANY($2) ORDER BY id FOR UPDATE`,
		workspaceID, append(used, ids...)); err != nil {
		return nil, fmt.Errorf("lock ingredients: %w", err)
	}
	// Read after the locks. An archived ingredient still leaves stock: it is
	// in the dish. One whose stock is no longer tracked has none to take.
	rows, err = tx.Query(ctx, `
		SELECT d.dish_id, p.id, d.units, p.name, CASE WHEN p.track_stock THEN p.stock_quantity ELSE 0 END, NULLIF((p.cost * 100)::bigint, 0)
		FROM dish_ingredients d
		JOIN products p ON p.workspace_id = d.workspace_id AND p.id = d.ingredient_id
		JOIN products dish ON dish.workspace_id = d.workspace_id AND dish.id = d.dish_id AND NOT dish.track_stock
		WHERE d.workspace_id = $1 AND d.dish_id = ANY($2)
		ORDER BY d.dish_id, p.id`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("ingredients: %w", err)
	}
	defer rows.Close()
	out := map[int][]recipeLine{}
	for rows.Next() {
		var dish int
		var l recipeLine
		if err := rows.Scan(&dish, &l.product, &l.units, &l.name, &l.stock, &l.cost); err != nil {
			return nil, fmt.Errorf("scan ingredient: %w", err)
		}
		out[dish] = append(out[dish], l)
	}
	return out, rows.Err()
}

// useIngredients records what dishes sold on one order line used and what
// that cost. need is what the order already takes from each product's stock;
// what this line takes is added to it, never beyond what is there. A count
// is often behind the shelf, so a short one doesn't stop the sale: the
// units it lacks take no stock and no booked cost, and are kept as such.
func useIngredients(ctx context.Context, tx pgx.Tx, workspaceID, itemID, dishes int, recipe []recipeLine, need map[int]int) error {
	var booked, rest int64
	known := true
	for _, l := range recipe {
		units := l.units * dishes
		taken := min(units, max(0, l.stock-need[l.product]))
		if taken > 0 {
			need[l.product] += taken
		}
		if l.cost == nil {
			known = false
		} else {
			booked += *l.cost * int64(taken)
			rest += *l.cost * int64(units-taken)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO order_item_ingredients (item_id, workspace_id, product_id, name, units, units_taken, unit_cost_cents)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, itemID, workspaceID, l.product, l.name, units, taken, l.cost); err != nil {
			return fmt.Errorf("record ingredient: %w", err)
		}
	}
	estimate := &rest
	if !known {
		estimate = nil
	}
	if _, err := tx.Exec(ctx, `UPDATE order_items SET ingredient_cost_cents = $2, ingredient_estimate_cents = $3 WHERE id = $1`,
		itemID, booked, estimate); err != nil {
		return fmt.Errorf("record ingredient cost: %w", err)
	}
	return nil
}

// ingredientsTaken is the ingredient stock the lines in items took, by
// product. Voiding or cancelling them puts back exactly this.
func ingredientsTaken(ctx context.Context, tx pgx.Tx, items []int) (map[int]int, error) {
	out := map[int]int{}
	if len(items) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT product_id, SUM(units_taken)::int FROM order_item_ingredients
		WHERE item_id = ANY($1) AND units_taken > 0 GROUP BY product_id`, slices.Clone(items))
	if err != nil {
		return nil, fmt.Errorf("ingredients taken: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var product, n int
		if err := rows.Scan(&product, &n); err != nil {
			return nil, fmt.Errorf("scan ingredients taken: %w", err)
		}
		out[product] = n
	}
	return out, rows.Err()
}

// bookedCost sums what an order's lines cost the books, over order_items:
// tracked goods at the cost saved with the sale, and ingredients taken. A dish
// that lists no ingredients adds nothing.
const bookedCost = `(COALESCE(SUM((unit_cost_snapshot * 100)::bigint * quantity * pack_units) FILTER (WHERE stock_tracked), 0)
	+ COALESCE(SUM(ingredient_cost_cents), 0))::bigint`
