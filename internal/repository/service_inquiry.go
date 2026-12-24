package repository

// Service inquiries (#1192 WP06): a customer asks a service business for a
// quote from its online store. There is no cart, stock or pickup; the
// request is stored for the owner, once per form.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
)

// InquiryProduct is a published item that takes quote requests.
type InquiryProduct struct {
	ID         int
	Name       string
	Variant    string
	PriceCents int64 // 0 means "price on request"
}

// PublicInquiryProduct finds item id in the enabled store slug, only when
// it is active, online and marked for quote requests.
func PublicInquiryProduct(ctx context.Context, db CommerceDB, store Storefront, id int) (InquiryProduct, error) {
	var p InquiryProduct
	err := db.QueryRow(ctx, `
		SELECT p.id, p.name, p.variant, COALESCE((p.online_price*100)::bigint, 0)
		FROM products p JOIN storefronts s ON s.workspace_id = p.workspace_id
		WHERE s.slug = $1 AND s.workspace_id = $2 AND s.enabled AND p.id = $3
		  AND p.online_published AND p.online_inquiry AND p.status = 'active'
		  AND p.online_price IS NOT NULL`, store.Slug, store.WorkspaceID, id).
		Scan(&p.ID, &p.Name, &p.Variant, &p.PriceCents)
	return p, err
}

// NewInquiry is a request as the customer sent it, already validated.
type NewInquiry struct {
	WorkspaceID int
	ProductID   int // 0 for a general question to the business
	Name        string
	Email       string
	Phone       string
	Message     string
	Token       string // from the form; the same token is stored once
}

// InquiryCaps limit requests: per store and per contact, in the last hour.
type InquiryCaps struct {
	PerStorePerHour   int
	PerContactPerHour int
}

// ErrInquiryLimit means too many requests were sent in the last hour.
var ErrInquiryLimit = errors.New("too many quote requests")

// CreateServiceInquiry stores a request. repeat is true when this form was
// already sent (a double tap or a resend); nothing new is stored then.
// The owner's alert email is queued in the same statement (#1311), so it
// exists exactly when the request does and survives a restart; it goes only
// to the owner's verified sign-in email (#1221, verifiedOwnerEmailSQL), and
// with no verified owner nothing is queued and only a count is logged.
func CreateServiceInquiry(ctx context.Context, db CommerceDB, in NewInquiry, caps InquiryCaps) (id int64, repeat bool, err error) {
	if in.WorkspaceID <= 0 || in.Token == "" {
		return 0, false, errors.New("invalid inquiry")
	}
	var existing int64
	err = db.QueryRow(ctx, `SELECT id FROM service_inquiries WHERE workspace_id = $1 AND token = $2`, in.WorkspaceID, in.Token).Scan(&existing)
	if err == nil {
		return existing, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	var store, contact int
	if err := db.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE ($2 <> '' AND lower(email) = lower($2)) OR ($3 <> '' AND phone = $3))
		FROM service_inquiries WHERE workspace_id = $1 AND created_at > now() - interval '1 hour'`,
		in.WorkspaceID, in.Email, in.Phone).Scan(&store, &contact); err != nil {
		return 0, false, err
	}
	if (caps.PerStorePerHour > 0 && store >= caps.PerStorePerHour) || (caps.PerContactPerHour > 0 && contact >= caps.PerContactPerHour) {
		return 0, false, ErrInquiryLimit
	}
	var product any
	if in.ProductID > 0 {
		product = int64(in.ProductID)
	}
	// The item must belong to this workspace; its name is copied in case
	// it is deleted later. ON CONFLICT covers two sends racing. The alert's
	// first attempt is made at once by the caller; the background sender
	// takes it only if that attempt never happened (a restart) or is retried.
	var noOwner bool
	err = db.QueryRow(ctx, `
		WITH ins AS (
			INSERT INTO service_inquiries (workspace_id, product_id, product_name, name, email, phone, message, token)
			SELECT $1, p.id, COALESCE(left(p.name, 200), ''), $3, $4, $5, $6, $7
			FROM (SELECT 1) one
			LEFT JOIN products p ON p.workspace_id = $1 AND p.id = $2::bigint
			ON CONFLICT ON CONSTRAINT service_inquiries_once DO NOTHING
			RETURNING id, workspace_id
		), wanted AS (
			SELECT ins.id, ins.workspace_id, `+verifiedOwnerEmailSQL("ins.workspace_id")+` AS recipient FROM ins
		), alert AS (
			INSERT INTO pickup_notifications (workspace_id, inquiry_id, event, recipient, next_attempt_at)
			SELECT workspace_id, id, $8, recipient, NOW() + interval '1 minute' FROM wanted
			WHERE recipient <> ''
			ON CONFLICT DO NOTHING
		)
		SELECT id, recipient = '' FROM wanted`, in.WorkspaceID, product, in.Name, in.Email, in.Phone, in.Message, in.Token,
		PickupEventQuoteReceived).Scan(&id, &noOwner)
	if errors.Is(err, pgx.ErrNoRows) {
		err = db.QueryRow(ctx, `SELECT id FROM service_inquiries WHERE workspace_id = $1 AND token = $2`, in.WorkspaceID, in.Token).Scan(&id)
		return id, err == nil, err
	}
	if err == nil && noOwner {
		// Ids and counts only: no address or customer detail in logs.
		log.Printf("quote request %d: owner alert not sent, no verified owner email (%d since start)", id, quoteAlertsWithoutOwner.Add(1))
	}
	return id, false, err
}

// ServiceInquiry is a stored request, for the owner.
type ServiceInquiry struct {
	ID          int64
	ProductName string
	Name        string
	Email       string
	Phone       string
	Message     string
	Status      string
	CreatedAt   time.Time
}

// InquiryStatuses are the states an owner can set.
var InquiryStatuses = []string{"new", "answered", "closed"}

// ListServiceInquiries returns a workspace's requests, newest first. open
// lists new and answered ones; otherwise only closed ones. At most 200.
func ListServiceInquiries(ctx context.Context, db CommerceDB, workspaceID int, open bool) ([]ServiceInquiry, error) {
	rows, err := db.Query(ctx, `
		SELECT id, product_name, name, email, phone, message, status, created_at
		FROM service_inquiries
		WHERE workspace_id = $1 AND (status <> 'closed') = $2
		ORDER BY (status = 'new') DESC, created_at DESC LIMIT 200`, workspaceID, open)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ServiceInquiry, 0)
	for rows.Next() {
		var q ServiceInquiry
		if err := rows.Scan(&q.ID, &q.ProductName, &q.Name, &q.Email, &q.Phone, &q.Message, &q.Status, &q.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// CountNewServiceInquiries counts a workspace's unanswered requests.
func CountNewServiceInquiries(ctx context.Context, db CommerceDB, workspaceID int) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT count(*) FROM service_inquiries WHERE workspace_id = $1 AND status = 'new'`, workspaceID).Scan(&n)
	return n, err
}

// SetServiceInquiryStatus changes one request's status in its workspace.
// It requires prior owner authorization.
func SetServiceInquiryStatus(ctx context.Context, db CommerceDB, workspaceID int, id int64, status string) error {
	ok := false
	for _, s := range InquiryStatuses {
		ok = ok || s == status
	}
	if !ok || workspaceID <= 0 || id <= 0 {
		return fmt.Errorf("invalid inquiry status %q", status)
	}
	tag, err := db.Exec(ctx, `UPDATE service_inquiries SET status = $3, updated_at = now() WHERE workspace_id = $1 AND id = $2`, workspaceID, id, status)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}
