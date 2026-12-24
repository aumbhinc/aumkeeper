package repository

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// OrderTimelineRepository finds orders and reads their history from the
// sale, payment, stock and reversal records. Every call is scoped to one
// workspace.
type OrderTimelineRepository interface {
	// Search returns up to limit orders, newest first, that match s.
	Search(ctx context.Context, workspaceID int, s domain.OrderSearch, limit int) ([]domain.Order, error)
	// Events returns the order's history, oldest first, with untimed
	// events last. ErrNotFound for another workspace's or a missing order.
	Events(ctx context.Context, workspaceID, orderID int) ([]domain.OrderEvent, error)
}

type orderTimelineRepository struct{ repos *Repositories }

func NewOrderTimelineRepository(r *Repositories) OrderTimelineRepository {
	return &orderTimelineRepository{repos: r}
}

// likeEscape keeps a typed customer name from acting as a LIKE pattern.
var likeEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (r *orderTimelineRepository) Search(ctx context.Context, workspaceID int, s domain.OrderSearch, limit int) ([]domain.Order, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.id, o.number, COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
		       o.order_date, o.status, o.channel, o.service, o.total::float8
		FROM orders o
		JOIN customers c ON c.id = o.customer_id AND c.workspace_id = o.workspace_id
		WHERE o.workspace_id = $1
		  AND ($2 = '' OR o.status = $2)
		  AND ($3 = '' OR o.channel = $3)
		  AND ($8 = '' OR o.service = $8
		       OR ($8 = 'takeaway' AND o.channel = 'online_pickup' AND o.service = ''))
		  AND (
		        ($4 = 0 AND $5 = '' AND $6 = '')
		     OR ($4 > 0 AND o.number = $4)
		     OR ($5 <> '' AND o.order_date = NULLIF($5, '')::date)
		     OR ($6 <> '' AND (c.first_name || ' ' || c.last_name || ' ' || c.company) ILIKE '%' || $6 || '%')
		  )
		ORDER BY o.order_date DESC, o.number DESC
		LIMIT $7`,
		workspaceID, s.Status, s.Channel, s.Number, s.Date, likeEscape.Replace(s.Text), limit, s.Service)
	if err != nil {
		return nil, fmt.Errorf("search orders: %w", err)
	}
	defer rows.Close()
	var out []domain.Order
	for rows.Next() {
		var o domain.Order
		o.WorkspaceID = workspaceID
		if err := rows.Scan(&o.ID, &o.Number, &o.CustomerName, &o.OrderDate, &o.Status, &o.Channel, &o.Service, &o.Total); err != nil {
			return nil, fmt.Errorf("scan order: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (r *orderTimelineRepository) Events(ctx context.Context, workspaceID, orderID int) ([]domain.OrderEvent, error) {
	var (
		number    int
		status    string
		channel   string
		total     float64
		placedAt  time.Time
		changedAt time.Time
	)
	err := r.repos.DB.QueryRow(ctx, `
		SELECT number, status, channel, total::float8, created_at, updated_at
		FROM orders WHERE id = $1 AND workspace_id = $2`, orderID, workspaceID,
	).Scan(&number, &status, &channel, &total, &placedAt, &changedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find order: %w", err)
	}
	events := []domain.OrderEvent{{
		At: placedAt, Timed: true, Kind: domain.OrderEventSale,
		Title:  "Sale placed",
		Detail: fmt.Sprintf("ORD-%04d · %s · %.2f", number, channel, total),
	}}

	// Payments are recorded against the order's invoice.
	pay, err := r.repos.DB.Query(ctx, `
		SELECT p.created_at, p.amount::float8, p.method, p.recorded_by_email
		FROM invoice_payments p JOIN invoices i ON i.id = p.invoice_id
		WHERE i.order_id = $1 AND p.workspace_id = $2
		ORDER BY p.created_at, p.id`, orderID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("payment history: %w", err)
	}
	for pay.Next() {
		var at time.Time
		var amount float64
		var method, actor string
		if err := pay.Scan(&at, &amount, &method, &actor); err != nil {
			pay.Close()
			return nil, fmt.Errorf("scan payment: %w", err)
		}
		events = append(events, domain.OrderEvent{
			At: at, Timed: true, Kind: domain.OrderEventPayment, Title: "Payment received",
			Detail: fmt.Sprintf("%.2f by %s", amount, domain.PaymentMethodLabelIn(config.BusinessCountry(ctx), method)), Actor: actor,
		})
	}
	pay.Close()
	if err := pay.Err(); err != nil {
		return nil, fmt.Errorf("payment history: %w", err)
	}

	stock, err := r.repos.DB.Query(ctx, `
		SELECT m.created_at, m.change, m.reason, m.user_email, p.name
		FROM stock_movements m JOIN products p ON p.id = m.product_id
		WHERE m.order_id = $1 AND m.workspace_id = $2
		ORDER BY m.created_at, m.id`, orderID, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("stock history: %w", err)
	}
	for stock.Next() {
		var at time.Time
		var change int
		var reason, actor, product string
		if err := stock.Scan(&at, &change, &reason, &actor, &product); err != nil {
			stock.Close()
			return nil, fmt.Errorf("scan stock movement: %w", err)
		}
		events = append(events, domain.OrderEvent{
			At: at, Timed: true, Kind: domain.OrderEventStock, Title: "Stock " + reason,
			Detail: fmt.Sprintf("%s %+d", product, change), Actor: actor,
		})
	}
	stock.Close()
	if err := stock.Err(); err != nil {
		return nil, fmt.Errorf("stock history: %w", err)
	}

	rev, err := r.repos.DB.Query(ctx, `
		SELECT created_at, kind, net_cents, reason, actor_email
		FROM sale_reversals WHERE order_id = $1
		ORDER BY created_at, id`, orderID)
	if err != nil {
		return nil, fmt.Errorf("reversal history: %w", err)
	}
	for rev.Next() {
		var at time.Time
		var kind, reason, actor string
		var net int64
		if err := rev.Scan(&at, &kind, &net, &reason, &actor); err != nil {
			rev.Close()
			return nil, fmt.Errorf("scan reversal: %w", err)
		}
		title := "Refunded"
		if kind == "void" {
			title = "Voided"
		}
		events = append(events, domain.OrderEvent{
			At: at, Timed: true, Kind: domain.OrderEventReversal, Title: title,
			Detail: fmt.Sprintf("%.2f · %s", float64(net)/100, reason), Actor: actor,
		})
	}
	rev.Close()
	if err := rev.Err(); err != nil {
		return nil, fmt.Errorf("reversal history: %w", err)
	}

	var pickupCollectedAt *time.Time
	if channel == domain.OrderChannelOnlinePickup {
		var acceptedAt, declinedAt, preparingAt, readyAt *time.Time
		err := r.repos.DB.QueryRow(ctx, `
			SELECT p.accepted_at, p.declined_at, p.preparing_at, p.ready_at, p.collected_at
			FROM pickup_workflows p JOIN orders o ON o.id = p.order_id
			WHERE p.order_id = $1 AND o.workspace_id = $2
		`, orderID, workspaceID).Scan(&acceptedAt, &declinedAt, &preparingAt, &readyAt, &pickupCollectedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("pickup history: %w", err)
		}
		for _, step := range []struct {
			at    *time.Time
			title string
		}{
			{acceptedAt, "Pickup accepted"},
			{declinedAt, "Pickup declined"},
			{preparingAt, "Pickup preparation started"},
			{readyAt, "Pickup ready"},
			{pickupCollectedAt, "Pickup collected"},
		} {
			if step.at != nil {
				events = append(events, domain.OrderEvent{At: *step.at, Timed: true, Kind: domain.OrderEventStatus, Title: step.title})
			}
		}
	}

	hasPayment := false
	for _, e := range events {
		if e.Kind == domain.OrderEventPayment {
			hasPayment = true
		}
	}
	// For legacy status changes, the timestamp is only known when the order
	// was never touched after it was placed. A counter sale is placed as
	// fulfilled in one step, and its time is the sale’s time.
	untouched := changedAt.Sub(placedAt) < time.Second
	switch status {
	case domain.OrderStatusFulfilled:
		if pickupCollectedAt != nil {
			break // The timed handoff event already records fulfillment.
		}
		if untouched {
			events = append(events, domain.OrderEvent{At: placedAt, Timed: true, Kind: domain.OrderEventStatus, Title: "Fulfilled", Detail: "Recorded with the sale."})
		} else {
			events = append(events, domain.OrderEvent{Kind: domain.OrderEventStatus, Title: "Fulfilled", Detail: "When this was marked fulfilled was not recorded."})
		}
	case domain.OrderStatusCancelled:
		if untouched {
			events = append(events, domain.OrderEvent{At: placedAt, Timed: true, Kind: domain.OrderEventStatus, Title: "Cancelled", Detail: "Recorded with the sale."})
		} else {
			events = append(events, domain.OrderEvent{Kind: domain.OrderEventStatus, Title: "Cancelled", Detail: "When this was cancelled was not recorded."})
		}
	case domain.OrderStatusOpen:
		if !hasPayment {
			events = append(events, domain.OrderEvent{Kind: domain.OrderEventMissing, Title: "No payment recorded yet", Detail: "Nothing has been paid against this order."})
		}
	}

	sort.SliceStable(events, func(i, j int) bool {
		if events[i].Timed != events[j].Timed {
			return events[i].Timed
		}
		return events[i].At.Before(events[j].At)
	})
	return events, nil
}
