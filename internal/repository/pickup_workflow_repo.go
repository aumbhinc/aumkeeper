package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

type PickupWorkflow struct {
	OrderID, Number, InvoiceID, TaskID     int
	Customer, Stage, Notice, CheckoutEmail string
	Details                                *domain.PickupDetails
	Due                                    float64
	CanNotify                              bool
	FailedMail                             int // customer emails that need a person
	PreparingAt, ReadyAt                   *time.Time
	CollectedAt                            *time.Time
}

type PickupNotice struct {
	To, ReplyTo, Store, Address, Instructions string
	Number                                    int
}

type PickupWorkflowRepository struct {
	repos *Repositories
}

func NewPickupWorkflowRepository(repos *Repositories) *PickupWorkflowRepository {
	return &PickupWorkflowRepository{repos: repos}
}

// Queue keeps new and in-progress work visible and includes a bounded handoff history.
func (r *PickupWorkflowRepository) Queue(ctx context.Context, workspaceID int) ([]PickupWorkflow, error) {
	rows, err := r.repos.DB.Query(ctx, `
		WITH pickups AS (
			SELECT o.id, o.number, COALESCE(i.id, 0) AS invoice_id, COALESCE(t.id, 0) AS task_id,
			       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company) AS customer,
			       CASE o.status
			         WHEN 'cancelled' THEN 'cancelled'
			         WHEN 'fulfilled' THEN 'collected'
			         ELSE COALESCE(p.stage, 'new')
			       END AS stage,
			       GREATEST(0, COALESCE(i.amount, o.total) - COALESCE(i.amount_paid, 0))::float8 AS due,
			       COALESCE(p.checkout_email <> '' AND p.notice_attempted_at IS NULL, false) AS can_notify,
			       COALESCE(
			           (SELECT CASE n.status WHEN 'accepted' THEN 'sent' WHEN 'failed' THEN 'failed'
			                                 WHEN 'suppressed' THEN '' ELSE 'queued' END
			            FROM pickup_notifications n WHERE n.order_id = o.id AND n.event = 'ready'
			            ORDER BY n.id DESC LIMIT 1),
			           p.notice_result,
			           CASE WHEN p.notice_attempted_at IS NOT NULL THEN 'attempted' ELSE '' END) AS notice,
			       (SELECT COUNT(*) FROM pickup_notifications n
			        WHERE n.order_id = o.id AND n.status = 'failed' AND n.event <> 'store_received')::int AS failed_mail,
			       p.preparing_at, p.ready_at, p.collected_at, COALESCE(p.checkout_email, '') AS checkout_email, p.pickup_details,
			       o.status = 'open' AS active,
			       row_number() OVER (PARTITION BY (o.status = 'open')
			         ORDER BY CASE WHEN o.status <> 'open' THEN o.updated_at END DESC, o.id ASC) AS position
			FROM orders o
			JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
			LEFT JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id AND i.status <> 'void'
			LEFT JOIN pickup_workflows p ON p.order_id = o.id
			LEFT JOIN tasks t ON t.pickup_order_id = o.id AND t.workspace_id = o.workspace_id
			WHERE o.workspace_id = $1 AND o.channel = $2
		)
		SELECT id, number, invoice_id, task_id, customer, stage, due, can_notify, notice, failed_mail, preparing_at, ready_at, collected_at, checkout_email, pickup_details
		FROM pickups WHERE position <= CASE WHEN active THEN 200 ELSE 20 END
		ORDER BY active DESC, position
	`, workspaceID, domain.OrderChannelOnlinePickup)
	if err != nil {
		return nil, fmt.Errorf("read pickup queue: %w", err)
	}
	defer rows.Close()
	var queue []PickupWorkflow
	for rows.Next() {
		var row PickupWorkflow
		if err := rows.Scan(&row.OrderID, &row.Number, &row.InvoiceID, &row.TaskID, &row.Customer, &row.Stage,
			&row.Due, &row.CanNotify, &row.Notice, &row.FailedMail, &row.PreparingAt, &row.ReadyAt, &row.CollectedAt, &row.CheckoutEmail, &row.Details); err != nil {
			return nil, err
		}
		queue = append(queue, row)
	}
	return queue, rows.Err()
}

// Apply serializes pickup actions with the existing order status changes.
func (r *PickupWorkflowRepository) Apply(ctx context.Context, workspaceID, orderID int, action string) (PickupNotice, error) {
	var notice PickupNotice
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return notice, err
	}
	defer tx.Rollback(ctx)
	var status string
	err = tx.QueryRow(ctx, `
		SELECT status, number FROM orders
		WHERE id = $1 AND workspace_id = $2 AND channel = $3 FOR UPDATE
	`, orderID, workspaceID, domain.OrderChannelOnlinePickup).Scan(&status, &notice.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return notice, ErrNotFound
	}
	if err != nil {
		return notice, err
	}
	if status != domain.OrderStatusOpen {
		return notice, ErrStatusChange
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pickup_workflows (order_id) VALUES ($1) ON CONFLICT DO NOTHING`, orderID); err != nil {
		return notice, err
	}

	var query string
	switch action {
	case "prepare":
		query = `UPDATE pickup_workflows SET stage = 'preparing', preparing_at = COALESCE(preparing_at, NOW())
			WHERE order_id = $1 AND stage IN ('new', 'ready')`
	case "ready":
		query = `UPDATE pickup_workflows SET stage = 'ready', ready_at = NOW()
			WHERE order_id = $1 AND stage = 'preparing'`
	case "collect":
		query = `UPDATE pickup_workflows SET stage = 'collected', collected_at = NOW()
			WHERE order_id = $1 AND stage = 'ready'`
	case "notify":
		// Reserve one attempt before handing off to the mailer. An uncertain
		// mail response must never cause a second send on a retry.
		err := tx.QueryRow(ctx, `
			UPDATE pickup_workflows p SET notice_attempted_at = NOW()
			FROM orders o LEFT JOIN storefronts s ON s.workspace_id = o.workspace_id
			WHERE p.order_id = $1 AND o.id = p.order_id AND o.workspace_id = $2 AND p.stage = 'ready'
			  AND p.checkout_email <> '' AND p.notice_attempted_at IS NULL
			RETURNING p.checkout_email,
				COALESCE(p.pickup_details->>'contact_email', s.contact_email, ''),
				COALESCE(p.pickup_details->>'store_name', NULLIF(s.display_name, ''), 'the store'),
				COALESCE(p.pickup_details->>'address', ''), COALESCE(p.pickup_details->>'instructions', '')
		`, orderID, workspaceID).Scan(&notice.To, &notice.ReplyTo, &notice.Store, &notice.Address, &notice.Instructions)
		if errors.Is(err, pgx.ErrNoRows) {
			return notice, ErrStatusChange
		}
		if err != nil {
			return notice, err
		}
		// The email itself is queued with this reservation (#529).
		if n, err := EnqueuePickupMail(ctx, tx, orderID, PickupEventReady); err != nil {
			return notice, err
		} else if n == 0 {
			return notice, ErrStatusChange
		}
		return notice, tx.Commit(ctx)
	default:
		return notice, ErrStatusChange
	}

	result, err := tx.Exec(ctx, query, orderID)
	if err != nil {
		return notice, err
	}
	if result.RowsAffected() == 0 {
		return notice, ErrStatusChange
	}
	if action == "collect" {
		// Handoff records fulfillment. Invoice and tender state remain separate.
		if _, err := tx.Exec(ctx, `UPDATE orders SET status = $3, updated_at = NOW() WHERE id = $1 AND workspace_id = $2`,
			orderID, workspaceID, domain.OrderStatusFulfilled); err != nil {
			return notice, err
		}
		if _, err := EnqueuePickupMail(ctx, tx, orderID, PickupEventCollected); err != nil {
			return notice, err
		}
	}
	return notice, tx.Commit(ctx)
}

func (r *PickupWorkflowRepository) FinishNotice(ctx context.Context, workspaceID, orderID int, result string) error {
	_, err := r.repos.DB.Exec(ctx, `
		UPDATE pickup_workflows p SET notice_result = $3 FROM orders o
		WHERE o.id = p.order_id AND o.workspace_id = $1 AND o.id = $2
		  AND p.notice_attempted_at IS NOT NULL AND p.notice_result IS NULL
	`, workspaceID, orderID, result)
	return err
}
