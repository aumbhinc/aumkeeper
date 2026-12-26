package repository

import (
	"context"
	"fmt"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Dishes, part 1 (#1555): choices on a dish. See domain.ChoiceGroup.

// ErrChoiceGroupInvalid wraps what is wrong with a group an owner set up,
// in words for the owner.
type ErrChoiceGroupInvalid struct{ Reason string }

func (e *ErrChoiceGroupInvalid) Error() string { return e.Reason }

// ErrChoices means a line's picked choices were refused; Err says why
// (domain.ErrChoiceUnknown, *domain.ChoiceMissingError and the rest).
type ErrChoices struct {
	Product string
	Err     error
}

func (e *ErrChoices) Error() string { return e.Product + ": " + e.Err.Error() }
func (e *ErrChoices) Unwrap() error { return e.Err }

type choiceQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// choiceGroups reads the live groups and choices of products in the
// workspace, by product, each in the owner's order. lock adds FOR SHARE, so
// a sale prices them as they are when it commits.
func choiceGroups(ctx context.Context, db choiceQuerier, workspaceID int, productIDs []int, lock bool) (map[int][]domain.ChoiceGroup, error) {
	q := `
		SELECT g.id, g.product_id, g.name, g.required, COALESCE(g.max_picks, 0), c.id, c.name, c.price_cents
		FROM product_choice_groups g
		JOIN product_choices c ON c.group_id = g.id AND c.workspace_id = g.workspace_id AND c.archived_at IS NULL
		WHERE g.workspace_id = $1 AND g.product_id = ANY($2) AND g.archived_at IS NULL
		ORDER BY g.product_id, g.position, g.id, c.position, c.id`
	if lock {
		q += ` FOR SHARE OF g, c`
	}
	rows, err := db.Query(ctx, q, workspaceID, productIDs)
	if err != nil {
		return nil, fmt.Errorf("read choices: %w", err)
	}
	defer rows.Close()
	out := map[int][]domain.ChoiceGroup{}
	for rows.Next() {
		var g domain.ChoiceGroup
		var c domain.Choice
		if err := rows.Scan(&g.ID, &g.ProductID, &g.Name, &g.Required, &g.MaxPicks, &c.ID, &c.Name, &c.PriceCents); err != nil {
			return nil, err
		}
		list := out[g.ProductID]
		if n := len(list); n > 0 && list[n-1].ID == g.ID {
			list[n-1].Choices = append(list[n-1].Choices, c)
		} else {
			g.Choices = []domain.Choice{c}
			list = append(list, g)
		}
		out[g.ProductID] = list
	}
	return out, rows.Err()
}

// ProductChoiceGroups returns a product's live choice groups, in order. A
// product of another workspace has none.
func ProductChoiceGroups(ctx context.Context, db choiceQuerier, workspaceID, productID int) ([]domain.ChoiceGroup, error) {
	all, err := choiceGroups(ctx, db, workspaceID, []int{productID}, false)
	return all[productID], err
}

// SaveChoiceGroup adds a group to a product (g.ID 0) or changes one. A
// choice listed with its ID is changed, one without is added, and one no
// longer listed is archived: lines already sold keep what they were sold
// with. Owners and admins only, which the caller checks. The change is
// written to the product's history, naming by.
func SaveChoiceGroup(ctx context.Context, db txBeginner, workspaceID, productID int, g domain.ChoiceGroup, by domain.User) (int, error) {
	g.Name = strings.TrimSpace(g.Name)
	for i := range g.Choices {
		g.Choices[i].Name = strings.TrimSpace(g.Choices[i].Name)
	}
	if reason := domain.ValidChoiceGroup(g); reason != "" {
		return 0, &ErrChoiceGroupInvalid{Reason: reason}
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	// The workspace first, as a sale takes it, then the product.
	var productName, cur string
	if err := tx.QueryRow(ctx, `
		SELECT p.name, w.currency FROM workspaces w JOIN products p ON p.workspace_id = w.id
		WHERE w.id = $1 AND p.id = $2 FOR KEY SHARE OF w FOR UPDATE OF p`, workspaceID, productID).Scan(&productName, &cur); err != nil {
		return 0, err
	}
	var max any
	if g.MaxPicks > 0 {
		max = g.MaxPicks
	}
	summary := "Choices changed: " + g.Name
	if g.ID == 0 {
		var groups int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM product_choice_groups WHERE workspace_id = $1 AND product_id = $2 AND archived_at IS NULL`,
			workspaceID, productID).Scan(&groups); err != nil {
			return 0, err
		}
		if groups >= domain.ChoiceGroupsMax {
			return 0, &ErrChoiceGroupInvalid{Reason: fmt.Sprintf("A product can have up to %d questions.", domain.ChoiceGroupsMax)}
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO product_choice_groups (workspace_id, product_id, name, required, max_picks, position)
			VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, workspaceID, productID, g.Name, g.Required, max, groups).Scan(&g.ID); err != nil {
			return 0, err
		}
		summary = "Choices added: " + g.Name
	} else {
		tag, err := tx.Exec(ctx, `UPDATE product_choice_groups SET name = $4, required = $5, max_picks = $6
			WHERE workspace_id = $1 AND product_id = $2 AND id = $3 AND archived_at IS NULL`, workspaceID, productID, g.ID, g.Name, g.Required, max)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() == 0 {
			return 0, pgx.ErrNoRows
		}
	}
	keep := []int{}
	for i, c := range g.Choices {
		if c.ID != 0 {
			tag, err := tx.Exec(ctx, `UPDATE product_choices SET name = $4, price_cents = $5, position = $6
				WHERE workspace_id = $1 AND group_id = $2 AND id = $3 AND archived_at IS NULL`, workspaceID, g.ID, c.ID, c.Name, c.PriceCents, i)
			if err != nil {
				return 0, err
			}
			if tag.RowsAffected() == 0 {
				return 0, pgx.ErrNoRows
			}
		} else if err := tx.QueryRow(ctx, `INSERT INTO product_choices (workspace_id, group_id, name, price_cents, position)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, workspaceID, g.ID, c.Name, c.PriceCents, i).Scan(&c.ID); err != nil {
			return 0, err
		}
		keep = append(keep, c.ID)
	}
	if _, err := tx.Exec(ctx, `UPDATE product_choices SET archived_at = now()
		WHERE workspace_id = $1 AND group_id = $2 AND archived_at IS NULL AND NOT (id = ANY($3))`, workspaceID, g.ID, keep); err != nil {
		return 0, err
	}
	summary += " (" + choiceGroupSummary(g, currency.For(cur)) + ")"
	if _, err := tx.Exec(ctx, `INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email) VALUES ($1, $2, $3, NULLIF($4::bigint, 0), $5)`,
		workspaceID, productID, summary, by.ID, by.Email); err != nil {
		return 0, err
	}
	return g.ID, tx.Commit(ctx)
}

// RemoveChoiceGroup archives a product's group: new sales no longer ask it,
// and lines already sold keep what was chosen.
func RemoveChoiceGroup(ctx context.Context, db txBeginner, workspaceID, productID, groupID int, by domain.User) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var name string
	if err := tx.QueryRow(ctx, `UPDATE product_choice_groups SET archived_at = now()
		WHERE workspace_id = $1 AND product_id = $2 AND id = $3 AND archived_at IS NULL RETURNING name`,
		workspaceID, productID, groupID).Scan(&name); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO product_events (workspace_id, product_id, summary, user_id, user_email) VALUES ($1, $2, $3, NULLIF($4::bigint, 0), $5)`,
		workspaceID, productID, "Choices removed: "+name, by.ID, by.Email); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// choiceGroupSummary says what a group offers, for the product's history:
// "required: Fries, Salad" or "up to 2: Cheese +$0.75, Bacon +$1.50".
func choiceGroupSummary(g domain.ChoiceGroup, cur currency.Currency) string {
	parts := make([]string, len(g.Choices))
	for i, c := range g.Choices {
		parts[i] = c.Name
		if c.PriceCents > 0 {
			parts[i] += " +" + cur.Plain(c.PriceCents)
		}
	}
	kind := "optional"
	switch {
	case g.Required:
		kind = "required"
	case g.MaxPicks > 0:
		kind = fmt.Sprintf("up to %d", g.MaxPicks)
	}
	return kind + ": " + strings.Join(parts, ", ")
}

// pickLineChoices checks and prices each line's picked choices against the
// groups locked for the sale. requireAll is set for online orders, where
// the customer was asked. A pack line or a fixed-price line takes none.
func pickLineChoices(items []domain.OrderItem, groups map[int][]domain.ChoiceGroup, names map[int]string, requireAll, fixed bool) ([]int64, error) {
	extras := make([]int64, len(items))
	for i, it := range items {
		if len(it.Choices) > 0 && (it.PackID != 0 || fixed) {
			return nil, &ErrChoices{Product: names[it.ProductID], Err: domain.ErrChoiceUnknown}
		}
		if it.PackID != 0 || fixed {
			continue
		}
		picked, extra, err := domain.PickChoices(groups[it.ProductID], it.Choices, requireAll)
		if err != nil {
			return nil, &ErrChoices{Product: names[it.ProductID], Err: err}
		}
		items[i].Picked, extras[i] = picked, extra
	}
	return extras, nil
}

// keepLineChoices copies what was chosen onto a sold line, as it is now.
func keepLineChoices(ctx context.Context, tx pgx.Tx, workspaceID int, orderItemID int, picked []domain.PickedChoice) error {
	for _, c := range picked {
		if _, err := tx.Exec(ctx, `INSERT INTO order_item_choices (workspace_id, order_item_id, choice_id, group_name, choice_name, price_cents)
			VALUES ($1, $2, $3, $4, $5, $6)`, workspaceID, orderItemID, c.ChoiceID, c.Group, c.Name, c.PriceCents); err != nil {
			return fmt.Errorf("keep choice: %w", err)
		}
	}
	return nil
}

// LineChoices reads what was chosen on an order's lines, as sold, by order
// item ID. Another workspace's order reads as none.
func LineChoices(ctx context.Context, db choiceQuerier, workspaceID, orderID int) (map[int][]domain.PickedChoice, error) {
	rows, err := db.Query(ctx, `
		SELECT c.order_item_id, COALESCE(c.choice_id, 0), c.group_name, c.choice_name, c.price_cents
		FROM order_item_choices c JOIN order_items i ON i.id = c.order_item_id JOIN orders o ON o.id = i.order_id
		WHERE c.workspace_id = $1 AND o.workspace_id = $1 AND o.id = $2
		ORDER BY c.order_item_id, c.id`, workspaceID, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int][]domain.PickedChoice{}
	for rows.Next() {
		var item int
		var c domain.PickedChoice
		if err := rows.Scan(&item, &c.ChoiceID, &c.Group, &c.Name, &c.PriceCents); err != nil {
			return nil, err
		}
		out[item] = append(out[item], c)
	}
	return out, rows.Err()
}
