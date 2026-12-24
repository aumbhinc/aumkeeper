package repository

import (
	"context"
	"fmt"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

func createPickupOrderTask(ctx context.Context, tx pgx.Tx, order domain.Order) error {
	notes := fmt.Sprintf("Pay at pickup · %s due. Open the order for the product list and quantities. Assign this task to the staff member handling pickup.", currency.For(order.Currency).PlainAmount(order.Total))
	var taskID int
	if err := tx.QueryRow(ctx, `
		INSERT INTO tasks (workspace_id, pickup_order_id, title, notes, priority)
		VALUES ($1, $2, $3, $4, 'high') RETURNING id
	`, order.WorkspaceID, order.ID, "Fulfill pickup "+order.Code(), notes).Scan(&taskID); err != nil {
		return fmt.Errorf("create pickup task: %w", err)
	}
	steps := make([]string, 0, len(order.Items)+4)
	for _, item := range order.Items {
		label := []rune(fmt.Sprintf("Pick %d × %s", item.Quantity, item.Name))
		if len(label) > 200 {
			label = append(label[:199], '…')
		}
		steps = append(steps, string(label))
	}
	steps = append(steps,
		"Verify each product and quantity against the order. Flag any missing items before confirming pickup.",
		"Pack the items, label the package with the order number, and notify the customer when it is ready.",
		"Match the customer's order number at pickup. Open or create the invoice, then record the payment when collected.",
		"Hand over the order, then mark the order fulfilled.",
	)
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_issues (task_id, title)
		SELECT $1, step FROM unnest($2::text[]) WITH ORDINALITY AS steps(step, position)
		ORDER BY position
	`, taskID, steps); err != nil {
		return fmt.Errorf("add pickup task steps: %w", err)
	}
	return nil
}
