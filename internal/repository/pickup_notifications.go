package repository

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Pickup email events (#529).
const (
	PickupEventReceived      = "received"       // customer's order confirmation
	PickupEventStoreReceived = "store_received" // new-order alert to the store
	PickupEventReady         = "ready"
	PickupEventCancelled     = "cancelled"
	PickupEventCollected     = "collected"
	// PickupEventCollectReminder tells the customer that a ready order is
	// about to be released (#1556).
	PickupEventCollectReminder = "collect_reminder"
	// PickupEventQuoteReceived is the owner's alert about a new quote
	// request (#1311). It rides the same queue, so it is retried and never
	// sent twice; its row names the request (InquiryID), not an order.
	PickupEventQuoteReceived = "quote_received"
)

// Pickup email states.
const (
	PickupMailPending    = "pending"
	PickupMailSending    = "sending"
	PickupMailAccepted   = "accepted"
	PickupMailFailed     = "failed"
	PickupMailSuppressed = "suppressed"
)

// PickupMailLease is how long one worker may hold an email while sending.
// A send that outlives it has an unknown outcome and is never retried
// automatically, so the customer can't get two copies.
const PickupMailLease = 2 * time.Minute

// PickupMailMaxAttempts bounds retries of temporary failures.
const PickupMailMaxAttempts = 6

// pickupMailBackoff is the wait after each failed attempt.
var pickupMailBackoff = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 4 * time.Hour}

// PickupMailRetryDelay is the wait before attempt number attempts+1.
func PickupMailRetryDelay(attempts int) time.Duration {
	if attempts < 1 {
		return 0
	}
	if attempts > len(pickupMailBackoff) {
		return pickupMailBackoff[len(pickupMailBackoff)-1]
	}
	return pickupMailBackoff[attempts-1]
}

// PickupMail is a claimed email with what is needed to write it.
type PickupMail struct {
	ID, WorkspaceID, OrderID, Number, Attempts int
	InquiryID                                  int64 // quote request alerts only; OrderID is 0
	Event, Recipient                           string
	OrderStatus, Stage                         string
	StoreName, StoreReplyTo, Slug              string
	Currency                                   string // the business's, for the amounts
	CustomerName, CustomerPhone, Notes         string
	CheckoutEmail                              string
	// Expired is true when the store did not confirm the order in time (#527).
	Expired bool
	// Uncollected is true when a ready order was released because nobody
	// came for it. AcceptBy and CollectBy are the order's deadlines in the
	// store's time, "" for none (#1556).
	Uncollected          bool
	AcceptBy, CollectBy  string
	PolicyNote           string
	Pickup               *domain.PickupDetails // snapshot taken at checkout
	TaxCents, TotalCents int64
	TaxName              string // "Sales tax"; "" when there is no tax to mention
	TaxIncluded          bool   // TaxCents is inside the total and the lines
	Lines                []PickupStatusLine
}

type pickupMailExec interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// EnqueuePickupMail records emails for an online pickup order inside the
// caller's transaction, so they exist only if the change commits. Repeats
// are ignored. Customer emails go to the address typed at checkout. The
// new-order alert goes only to the workspace owner's verified sign-in email,
// never the store's public contact address (#1281); with no verified owner
// it is not recorded, and only a count is logged.
func EnqueuePickupMail(ctx context.Context, tx pickupMailExec, orderID int, events ...string) (int64, error) {
	if len(events) == 0 {
		return 0, nil
	}
	var queued, noOwner int64
	err := tx.QueryRow(ctx, `
		WITH wanted AS (
			SELECT o.workspace_id, o.id, e.event,
			       CASE WHEN e.event = 'store_received' THEN `+verifiedOwnerEmailSQL("o.workspace_id")+`
			       ELSE COALESCE(p.checkout_email, '') END AS recipient
			FROM orders o
			CROSS JOIN unnest($2::text[]) AS e(event)
			LEFT JOIN pickup_workflows p ON p.order_id = o.id
			WHERE o.id = $1 AND o.channel = $3
		), queued AS (
			INSERT INTO pickup_notifications (workspace_id, order_id, event, recipient)
			SELECT workspace_id, id, event, recipient FROM wanted
			WHERE recipient <> ''
			ON CONFLICT DO NOTHING
			RETURNING 1
		)
		SELECT (SELECT count(*) FROM queued),
		       (SELECT count(*) FROM wanted WHERE event = 'store_received' AND recipient = '')
	`, orderID, events, domain.OrderChannelOnlinePickup).Scan(&queued, &noOwner)
	if err != nil {
		return 0, fmt.Errorf("record pickup email: %w", err)
	}
	if noOwner > 0 {
		// Ids and counts only: no address or customer detail in logs.
		total := pickupAlertsWithoutOwner.Add(noOwner)
		log.Printf("pickup order %d: new-order alert not sent, no verified owner email (%d since start)", orderID, total)
	}
	return queued, nil
}

// suppressStalePickupMail drops queued customer emails a cancellation makes
// wrong ("ready", or a confirmation not yet sent).
func suppressStalePickupMail(ctx context.Context, tx pickupMailExec, orderID int) error {
	_, err := tx.Exec(ctx, `
		UPDATE pickup_notifications SET status = 'suppressed', reason = 'cancelled', updated_at = NOW()
		WHERE order_id = $1 AND status = 'pending' AND event IN ('received', 'ready', 'collect_reminder')
	`, orderID)
	return err
}

// ClaimPickupMail takes one pending email for sending now, for the request
// that caused it. It returns ErrNotFound if it isn't pending (another worker
// has it, or it's done).
func ClaimPickupMail(ctx context.Context, db pickupStatusDB, workspaceID, orderID int, event string, now time.Time) (PickupMail, error) {
	var id int
	err := db.QueryRow(ctx, `
		UPDATE pickup_notifications SET status = 'sending', attempts = attempts + 1,
		       lease_until = $4, updated_at = NOW()
		WHERE id = (SELECT id FROM pickup_notifications
		            WHERE workspace_id = $1 AND order_id = $2 AND event = $3 AND status = 'pending'
		            ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id
	`, workspaceID, orderID, event, now.Add(PickupMailLease)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return PickupMail{}, ErrNotFound
	}
	if err != nil {
		return PickupMail{}, err
	}
	return loadPickupMail(ctx, db, id)
}

// ClaimQuoteAlert takes a quote request's pending owner alert for sending
// now, for the request that recorded it. It returns ErrNotFound if it isn't
// pending (the background sender has it, or it's done or was never queued).
func ClaimQuoteAlert(ctx context.Context, db pickupStatusDB, workspaceID int, inquiryID int64, now time.Time) (PickupMail, error) {
	var id int
	err := db.QueryRow(ctx, `
		UPDATE pickup_notifications SET status = 'sending', attempts = attempts + 1,
		       lease_until = $4, updated_at = NOW()
		WHERE id = (SELECT id FROM pickup_notifications
		            WHERE workspace_id = $1 AND inquiry_id = $2 AND event = $3 AND status = 'pending'
		            ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING id
	`, workspaceID, inquiryID, PickupEventQuoteReceived, now.Add(PickupMailLease)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return PickupMail{}, ErrNotFound
	}
	if err != nil {
		return PickupMail{}, err
	}
	return loadPickupMail(ctx, db, id)
}

// ClaimDuePickupMail takes up to limit emails whose next attempt is due.
// Safe to run on every machine at once.
func ClaimDuePickupMail(ctx context.Context, db pickupStatusDB, now time.Time, limit int) ([]PickupMail, error) {
	rows, err := db.Query(ctx, `
		WITH due AS (
			SELECT id FROM pickup_notifications
			WHERE status = 'pending' AND next_attempt_at <= $1
			ORDER BY next_attempt_at, id LIMIT $2 FOR UPDATE SKIP LOCKED
		)
		UPDATE pickup_notifications n SET status = 'sending', attempts = n.attempts + 1,
		       lease_until = $3, updated_at = NOW()
		FROM due WHERE n.id = due.id
		RETURNING n.id
	`, now, limit, now.Add(PickupMailLease))
	if err != nil {
		return nil, fmt.Errorf("claim pickup emails: %w", err)
	}
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]PickupMail, 0, len(ids))
	for _, id := range ids {
		m, err := loadPickupMail(ctx, db, id)
		if err != nil {
			return out, err
		}
		out = append(out, m)
	}
	return out, nil
}

// loadPickupMail reads one email. An owner alert's recipient (new order or
// quote request) is looked up again at send time, so an alert queued for
// the store's public contact before #1281, or resent later, still reaches
// only a verified owner (empty when there is none, and the alert is then
// dropped). A quote request alert has no order: its order fields are empty.
func loadPickupMail(ctx context.Context, db pickupStatusDB, id int) (PickupMail, error) {
	var m PickupMail
	var zone, country, taxName string
	var taxRate float64
	err := db.QueryRow(ctx, `
		SELECT n.id, n.workspace_id, COALESCE(n.order_id, 0), COALESCE(n.inquiry_id, 0), n.attempts, n.event,
		       CASE WHEN n.event IN ('store_received', 'quote_received') THEN `+verifiedOwnerEmailSQL("n.workspace_id")+`
		            ELSE n.recipient END,
		       COALESCE(o.number, 0), COALESCE(o.status, ''), COALESCE(p.stage, 'new'),
		       COALESCE(NULLIF(p.pickup_details->>'store_name', ''), NULLIF(s.display_name, ''), w.name),
		       COALESCE(p.pickup_details->>'contact_email', s.contact_email, ''), COALESCE(s.slug, ''),
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company, ''),
		       COALESCE(c.phone_number, ''), COALESCE(o.notes, ''), COALESCE(p.checkout_email, ''),
		       COALESCE(ROUND(o.tax * 100)::bigint, 0), COALESCE(ROUND(o.total * 100)::bigint, 0), p.pickup_details,
		       COALESCE(p.expired_by_system_at IS NOT NULL, false),
		       COALESCE(p.expired_by_system_at IS NOT NULL AND p.ready_at IS NOT NULL, false), COALESCE(w.time_zone, ''), w.currency,
		       w.country, COALESCE(o.tax_name, w.tax_name), COALESCE(o.tax_rate, 0)::float8, COALESCE(o.tax_inclusive, false)
		FROM pickup_notifications n
		JOIN workspaces w ON w.id = n.workspace_id
		LEFT JOIN orders o ON o.id = n.order_id AND o.workspace_id = n.workspace_id
		LEFT JOIN customers c ON c.id = o.customer_id
		LEFT JOIN pickup_workflows p ON p.order_id = o.id
		LEFT JOIN storefronts s ON s.workspace_id = n.workspace_id
		WHERE n.id = $1 AND (n.order_id IS NULL OR o.id IS NOT NULL)
	`, id).Scan(&m.ID, &m.WorkspaceID, &m.OrderID, &m.InquiryID, &m.Attempts, &m.Event, &m.Recipient,
		&m.Number, &m.OrderStatus, &m.Stage, &m.StoreName, &m.StoreReplyTo, &m.Slug,
		&m.CustomerName, &m.CustomerPhone, &m.Notes, &m.CheckoutEmail, &m.TaxCents, &m.TotalCents, &m.Pickup, &m.Expired, &m.Uncollected, &zone, &m.Currency,
		&country, &taxName, &taxRate, &m.TaxIncluded)
	if err != nil {
		return m, fmt.Errorf("load pickup email %d: %w", id, err)
	}
	if tax := currency.TaxFor(country, taxName, ""); !tax.Quiet(taxRate) || m.TaxCents > 0 {
		m.TaxName = tax.Label()
	}
	if m.OrderID == 0 {
		return m, nil
	}
	rules, err := PickupDeadlinesFor(ctx, db, m.WorkspaceID, m.OrderID)
	if err != nil {
		return m, err
	}
	loc := StoreLocation(Storefront{TimeZone: zone})
	m.AcceptBy, m.CollectBy, m.PolicyNote = PickupDeadlineLabel(rules.AcceptBy, loc), PickupDeadlineLabel(rules.CollectBy, loc), rules.Note
	rows, err := db.Query(ctx, `SELECT name, quantity, ROUND(line_total * 100)::bigint FROM order_items WHERE order_id = $1 ORDER BY id`, m.OrderID)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	for rows.Next() {
		var line PickupStatusLine
		if err := rows.Scan(&line.Name, &line.Quantity, &line.TotalCents); err != nil {
			return m, err
		}
		m.Lines = append(m.Lines, line)
	}
	return m, rows.Err()
}

// PickupMailOutcome is what happened to one send.
type PickupMailOutcome struct {
	Status string // accepted, pending (retry), failed or suppressed
	Reason string // short code, e.g. "deferred", "rejected", "unconfirmed"
}

// FinishPickupMail records an outcome for an email this worker holds. A
// retry is scheduled with backoff; past the attempt limit it fails.
func FinishPickupMail(ctx context.Context, db CommerceDB, m PickupMail, out PickupMailOutcome, now time.Time) error {
	status, next := out.Status, now
	if status == PickupMailPending {
		if m.Attempts >= PickupMailMaxAttempts {
			status, out.Reason = PickupMailFailed, "gave up: "+out.Reason
		} else {
			next = now.Add(PickupMailRetryDelay(m.Attempts))
		}
	}
	_, err := db.Exec(ctx, `
		UPDATE pickup_notifications
		SET status = $2, reason = $3, next_attempt_at = $4, lease_until = NULL, updated_at = NOW(),
		    accepted_at = CASE WHEN $2 = 'accepted' THEN $5::timestamptz ELSE accepted_at END
		WHERE id = $1 AND status = 'sending'
	`, m.ID, status, out.Reason, next, now)
	return err
}

// PickupMailMaxAge is how long an email may wait in the queue. An older
// one (mail was down for days) is not sent late; staff see it instead.
const PickupMailMaxAge = 48 * time.Hour

// ExpirePickupMailLeases marks emails whose sender vanished mid-send (a
// crash or restart) as failed with an unknown outcome, and emails that
// waited too long as expired. Both are shown to staff instead of being sent.
func ExpirePickupMailLeases(ctx context.Context, db CommerceDB, now time.Time) (int64, error) {
	tag, err := db.Exec(ctx, `
		UPDATE pickup_notifications SET status = 'failed', reason = 'unconfirmed', lease_until = NULL, updated_at = NOW()
		WHERE status = 'sending' AND lease_until < $1
	`, now)
	if err != nil {
		return 0, err
	}
	old, err := db.Exec(ctx, `
		UPDATE pickup_notifications SET status = 'failed', reason = 'expired', updated_at = NOW()
		WHERE status = 'pending' AND created_at < $1
	`, now.Add(-PickupMailMaxAge))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected() + old.RowsAffected(), nil
}

// ResendPickupMail puts an order's failed emails back in the queue, noting
// who asked. It returns how many were requeued.
func (r *PickupWorkflowRepository) ResendPickupMail(ctx context.Context, workspaceID, orderID, userID int) (int64, error) {
	var by any
	if userID > 0 {
		by = userID
	}
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE pickup_notifications n
		SET status = 'pending', attempts = 0, reason = '', next_attempt_at = NOW(), updated_at = NOW(),
		    resent_by = $3, resent_at = NOW()
		FROM orders o
		WHERE o.id = n.order_id AND o.workspace_id = n.workspace_id
		  AND n.workspace_id = $1 AND n.order_id = $2 AND n.status = 'failed'
		  AND NOT (o.status = 'cancelled' AND n.event IN ('received', 'ready'))
	`, workspaceID, orderID, by)
	if err != nil {
		return 0, fmt.Errorf("resend pickup email: %w", err)
	}
	return tag.RowsAffected(), nil
}

// MailDB is the connection pickup emails are delivered through.
func (r *PickupWorkflowRepository) MailDB() CommerceDB { return r.repos.DB }
