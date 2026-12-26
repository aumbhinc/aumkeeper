package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// CleanSlateStore is the platform-admin side of Operation Clean Slate
// (#1048, #1116): a read-only inventory of every business, a dry run for
// one business, and removal of one business that the founder approved. It
// reads across businesses on purpose; only the platform-admin handler uses
// it. Removal goes through the same steps as the owner's own delete
// (deleteWorkspaceTx).
type CleanSlateStore struct{ repos *Repositories }

func NewCleanSlateStore(r *Repositories) *CleanSlateStore { return &CleanSlateStore{repos: r} }

// CleanSlateBusiness is one business with counts only. The id and name are
// its only identifying fields.
type CleanSlateBusiness struct {
	ID        int       `json:"-"`
	Name      string    `json:"-"`
	CreatedAt time.Time `json:"-"`
	Unclaimed bool      `json:"unclaimed"`

	Members              int    `json:"members"`
	StoreStaff           int    `json:"store_staff"`
	Locations            int    `json:"extra_locations"`
	Products             int    `json:"products"`
	Customers            int    `json:"customers"`
	Orders               int    `json:"orders"`
	OnlineOrders         int    `json:"online_orders"`
	Invoices             int    `json:"invoices"`
	InvoicePayments      int    `json:"invoice_payments"`
	InvoicePaymentsTotal string `json:"invoice_payments_total"`
	PlanOrders           int    `json:"plan_orders"`
	PlanOrdersActivated  int    `json:"plan_orders_activated"`
	// SubscriptionStatus is the plan's status as of now ("" with no plan
	// row): an in-person plan past its paid days reads past_due or canceled.
	SubscriptionStatus string `json:"subscription_status"`
	CardSubscription   bool   `json:"card_subscription"`
	Journals           int    `json:"journal_entries"`
	JournalsPosted     int    `json:"journal_entries_posted"`
	PayrollRuns        int    `json:"payroll_runs"`
	PayrollRunsPaid    int    `json:"payroll_runs_paid"`
	TimeEntries        int    `json:"time_entries"`
	// Storefront is the store address name, "" with no storefront.
	Storefront          string `json:"storefront"`
	StorefrontPublished bool   `json:"storefront_published"`
	PricingNoticeSent   bool   `json:"pricing_notice_sent"`
	// ServiceInquiries are customers' quote requests to this business.
	ServiceInquiries int `json:"service_inquiries"`
	// CustomDomains are the business's own domains not yet removed.
	CustomDomains int `json:"custom_domains"`

	// ReviewCode and Tables are filled by Business and Remove, not by
	// Inventory: what the founder approves, and rows that would go by table.
	ReviewCode string         `json:"review_code,omitempty"`
	Tables     map[string]int `json:"rows,omitempty"`
}

// MoneyRecords reports whether the business holds any record of money that
// changed hands or was committed: such a business is kept by default.
func (b CleanSlateBusiness) MoneyRecords() bool {
	return b.InvoicePayments > 0 || b.PlanOrders > 0 || b.CardSubscription ||
		b.SubscriptionStatus == "active" || b.SubscriptionStatus == "past_due" ||
		b.JournalsPosted > 0 || b.PayrollRunsPaid > 0
}

// CleanSlateTotals are platform-wide counts.
type CleanSlateTotals struct {
	Users, Businesses, ExtraLocations, Storefronts, StorefrontsPublished int
}

func cleanSlateSelect(where string) string {
	return `
		SELECT w.id, w.name, w.created_at, w.unclaimed,
		  (SELECT count(*) FROM workspace_members m WHERE m.workspace_id = w.id),
		  (SELECT count(*) FROM staff s WHERE s.workspace_id = w.id),
		  (SELECT count(*) FROM stock_locations l WHERE l.workspace_id = w.id),
		  (SELECT count(*) FROM products p WHERE p.workspace_id = w.id),
		  (SELECT count(*) FROM customers c WHERE c.workspace_id = w.id),
		  (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id),
		  (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id AND o.channel = 'online_pickup'),
		  (SELECT count(*) FROM invoices i WHERE i.workspace_id = w.id),
		  (SELECT count(*) FROM invoice_payments ip WHERE ip.workspace_id = w.id),
		  (SELECT COALESCE(sum(ip.amount), 0)::text FROM invoice_payments ip WHERE ip.workspace_id = w.id),
		  (SELECT count(*) FROM plan_orders po WHERE po.workspace_id = w.id),
		  (SELECT count(*) FROM plan_orders po WHERE po.workspace_id = w.id AND po.status = 'activated'),
		  COALESCE(` + effectiveStatus("sub", "NOW()") + `, ''),
		  (COALESCE(sub.stripe_subscription_id, '') <> ''),
		  (SELECT count(*) FROM accounting_journals j WHERE j.workspace_id = w.id),
		  (SELECT count(*) FROM accounting_journals j WHERE j.workspace_id = w.id AND j.posted),
		  (SELECT count(*) FROM payroll_runs pr WHERE pr.workspace_id = w.id),
		  (SELECT count(*) FROM payroll_runs pr WHERE pr.workspace_id = w.id AND pr.status = 'paid'),
		  (SELECT count(*) FROM time_entries te JOIN staff s ON s.id = te.staff_id WHERE s.workspace_id = w.id),
		  COALESCE(sf.slug, ''), COALESCE(sf.enabled, false),
		  EXISTS (SELECT 1 FROM pricing_notices pn WHERE pn.workspace_id = w.id),
		  (SELECT count(*) FROM service_inquiries si WHERE si.workspace_id = w.id),
		  (SELECT count(*) FROM storefront_domains sd WHERE sd.workspace_id = w.id AND sd.status <> 'removed')
		FROM workspaces w
		LEFT JOIN subscriptions sub ON sub.workspace_id = w.id
		LEFT JOIN storefronts sf ON sf.workspace_id = w.id
		` + where
}

func scanCleanSlate(row pgx.Row) (CleanSlateBusiness, error) {
	var b CleanSlateBusiness
	err := row.Scan(&b.ID, &b.Name, &b.CreatedAt, &b.Unclaimed,
		&b.Members, &b.StoreStaff, &b.Locations, &b.Products, &b.Customers, &b.Orders, &b.OnlineOrders,
		&b.Invoices, &b.InvoicePayments, &b.InvoicePaymentsTotal, &b.PlanOrders, &b.PlanOrdersActivated,
		&b.SubscriptionStatus, &b.CardSubscription, &b.Journals, &b.JournalsPosted,
		&b.PayrollRuns, &b.PayrollRunsPaid, &b.TimeEntries, &b.Storefront, &b.StorefrontPublished,
		&b.PricingNoticeSent, &b.ServiceInquiries, &b.CustomDomains)
	return b, err
}

// Inventory lists every business with its counts, by id, and the
// platform-wide totals. It only reads.
func (s *CleanSlateStore) Inventory(ctx context.Context) ([]CleanSlateBusiness, CleanSlateTotals, error) {
	var t CleanSlateTotals
	if err := s.repos.DB.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM users), (SELECT count(*) FROM workspaces),
		(SELECT count(*) FROM stock_locations), (SELECT count(*) FROM storefronts),
		(SELECT count(*) FROM storefronts WHERE enabled)`).
		Scan(&t.Users, &t.Businesses, &t.ExtraLocations, &t.Storefronts, &t.StorefrontsPublished); err != nil {
		return nil, t, fmt.Errorf("clean slate totals: %w", err)
	}
	rows, err := s.repos.DB.Query(ctx, cleanSlateSelect("ORDER BY w.id"))
	if err != nil {
		return nil, t, fmt.Errorf("clean slate inventory: %w", err)
	}
	defer rows.Close()
	var out []CleanSlateBusiness
	for rows.Next() {
		b, err := scanCleanSlate(rows)
		if err != nil {
			return nil, t, fmt.Errorf("clean slate inventory: %w", err)
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, t, fmt.Errorf("clean slate inventory: %w", err)
	}
	return out, t, nil
}

// Business reads one business's counts and review code from one snapshot,
// or ErrNotFound.
func (s *CleanSlateStore) Business(ctx context.Context, id int) (CleanSlateBusiness, error) {
	tx, err := s.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return CleanSlateBusiness{}, fmt.Errorf("clean slate business: %w", err)
	}
	defer tx.Rollback(ctx)
	b, err := scanCleanSlate(tx.QueryRow(ctx, cleanSlateSelect("WHERE w.id = $1"), id))
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrNotFound
	}
	if err != nil {
		return b, fmt.Errorf("clean slate business: %w", err)
	}
	if err := review(ctx, tx, &b); err != nil {
		return b, err
	}
	return b, nil
}

// ReviewCodeLength is the number of hex characters in a review code.
const ReviewCodeLength = 16

// RemovalPolicy is what the founder decided. Approved holds, for each id he
// confirmed for removal in his own words, the review code of what he saw;
// with none, nothing can be removed. Protected holds ids that are never
// removed, in addition to Picayune G Mart.
type RemovalPolicy struct {
	Approved  map[int]string
	Protected map[int]bool
}

// Enabled reports whether any removal is possible at all.
func (p RemovalPolicy) Enabled() bool { return len(p.Approved) > 0 }

// IsProtected: Picayune G Mart (Founder Executive Order 021) by name, or an
// id the founder listed.
func (p RemovalPolicy) IsProtected(b CleanSlateBusiness) bool {
	return p.Protected[b.ID] || strings.Contains(strings.ToLower(b.Name), "picayune")
}

// Blockers lists every reason this business can't be removed now; none
// means it can.
func (p RemovalPolicy) Blockers(b CleanSlateBusiness) []string {
	var out []string
	if p.IsProtected(b) {
		out = append(out, "Protected business (Picayune G Mart or on the protected list).")
	}
	if code, ok := p.Approved[b.ID]; !ok {
		out = append(out, "Not on the founder's approved removal list.")
	} else if code == "" || code != b.ReviewCode {
		out = append(out, "Changed since the founder reviewed it: the approval no longer applies. Review it again.")
	}
	if b.CustomDomains > 0 {
		out = append(out, "Has its own domain. Remove the domain first, so its certificate is not left behind.")
	}
	if b.InvoicePayments > 0 {
		out = append(out, "Has invoice payments.")
	}
	if b.PlanOrders > 0 {
		out = append(out, "Has plan orders.")
	}
	if b.CardSubscription {
		out = append(out, "Has a card subscription.")
	}
	if b.SubscriptionStatus == "active" || b.SubscriptionStatus == "past_due" {
		out = append(out, "Plan is "+strings.ReplaceAll(b.SubscriptionStatus, "_", " ")+".")
	}
	if b.JournalsPosted > 0 {
		out = append(out, "Has posted journal entries.")
	}
	if b.PayrollRunsPaid > 0 {
		out = append(out, "Has paid payroll.")
	}
	if b.PricingNoticeSent {
		out = append(out, "Was sent the pricing notice, so it is treated as a legitimate business.")
	}
	return out
}

var devName = regexp.MustCompile(`(?i)\b(test|testing|demo|dev|sample|example|qa|staging|sandbox|dummy|fake)\b`)

// Class suggests how a business might be classified. Only the founder
// decides; this orders the list for him and is never a reason to remove.
func (p RemovalPolicy) Class(b CleanSlateBusiness) string {
	switch {
	case p.IsProtected(b):
		return "Protected"
	case b.MoneyRecords() || b.PricingNoticeSent:
		return "Legitimate (keep: money records or notified)"
	case b.Unclaimed:
		return "Demonstration (unclaimed prospect)"
	case devName.MatchString(b.Name):
		return "Development (suggested by name)"
	default:
		return "Unverified (founder decides; kept until then)"
	}
}

// RemovalBlockedError carries the reasons a removal was refused.
type RemovalBlockedError struct{ Reasons []string }

func (e *RemovalBlockedError) Error() string {
	return "removal refused: " + strings.Join(e.Reasons, " ")
}

// Why a removal that has no other blocker was refused.
var (
	ErrRemovalDisabled     = errors.New("removal is off: no approved list")
	ErrRemovalNotConfirmed = errors.New("REMOVE was not typed")
	ErrRemovalNameMismatch = errors.New("the typed name does not match the business")
)

// RemovalConfirmWord is what the admin types to confirm.
const RemovalConfirmWord = "REMOVE"

const (
	reasonDisabled     = "Removal is off: the approved list is not set."
	reasonNotConfirmed = "REMOVE was not typed."
	reasonName         = "Typed name does not match."
)

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func auditRemoval(ctx context.Context, q execer, action string, b CleanSlateBusiness, reasons []string, adminUserID int, adminEmail string) error {
	counts, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("removal audit: %w", err)
	}
	if reasons == nil {
		reasons = []string{}
	}
	_, err = q.Exec(ctx, `INSERT INTO admin_removal_audit
		(action, workspace_id, business_name, admin_user_id, admin_email, reasons, counts)
		VALUES ($1, $2, $3, NULLIF($4, 0), $5, $6, $7)`,
		action, b.ID, b.Name, adminUserID, adminEmail, reasons, string(counts))
	if err != nil {
		return fmt.Errorf("removal audit: %w", err)
	}
	return nil
}

// RecordPreview writes that an admin looked at the dry run for b.
func (s *CleanSlateStore) RecordPreview(ctx context.Context, b CleanSlateBusiness, reasons []string, adminUserID int, adminEmail string) error {
	return auditRemoval(ctx, s.repos.DB, "preview", b, reasons, adminUserID, adminEmail)
}

// Remove removes one business when the policy allows it, confirmWord is
// REMOVE and confirmName is its exact name. The business row is locked and
// every check is made again inside the removing transaction, so a change
// that arrives after the preview, a claim or a quote request included, stops
// it. A refusal is recorded, and so is a removal, in the same transaction as
// the removal.
func (s *CleanSlateStore) Remove(ctx context.Context, id int, p RemovalPolicy, confirmName, confirmWord string, adminUserID int, adminEmail string) (CleanSlateBusiness, error) {
	// Read committed: each read after the lock sees what was committed
	// before it, and the lock holds back new rows that point at the business.
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return CleanSlateBusiness{}, fmt.Errorf("clean slate remove: %w", err)
	}
	defer tx.Rollback(ctx)

	var locked int
	err = tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE id = $1 FOR UPDATE`, id).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return CleanSlateBusiness{}, ErrNotFound
	}
	if err != nil {
		return CleanSlateBusiness{}, fmt.Errorf("clean slate remove: %w", err)
	}
	b, err := scanCleanSlate(tx.QueryRow(ctx, cleanSlateSelect("WHERE w.id = $1"), id))
	if err != nil {
		return b, fmt.Errorf("clean slate remove: %w", err)
	}
	if err := review(ctx, tx, &b); err != nil {
		return b, err
	}

	var reasons []string
	var refusal error
	if !p.Enabled() {
		reasons, refusal = append(reasons, reasonDisabled), ErrRemovalDisabled
	}
	if strings.TrimSpace(confirmWord) != RemovalConfirmWord {
		reasons, refusal = append(reasons, reasonNotConfirmed), ErrRemovalNotConfirmed
	}
	if strings.TrimSpace(confirmName) != b.Name {
		reasons, refusal = append(reasons, reasonName), ErrRemovalNameMismatch
	}
	blockers := p.Blockers(b)
	reasons = append(reasons, blockers...)
	if len(reasons) > 0 {
		_ = tx.Rollback(ctx)
		if err := auditRemoval(ctx, s.repos.DB, "refused", b, reasons, adminUserID, adminEmail); err != nil {
			return b, err
		}
		switch {
		case !p.Enabled():
			return b, ErrRemovalDisabled
		case len(blockers) == 0:
			return b, refusal
		default:
			return b, &RemovalBlockedError{Reasons: reasons}
		}
	}

	if err := deleteWorkspaceTx(ctx, tx, id, "platform-admin:"+adminEmail); err != nil {
		return b, err
	}
	if err := auditRemoval(ctx, tx, "removed", b, nil, adminUserID, adminEmail); err != nil {
		return b, err
	}
	if err := tx.Commit(ctx); err != nil {
		return b, fmt.Errorf("clean slate remove: %w", err)
	}
	return b, nil
}

// RemovedBy returns the name of business id when this admin removed it in the
// last ten minutes, from the audit: the only proof the page accepts.
func (s *CleanSlateStore) RemovedBy(ctx context.Context, id, adminUserID int) (string, bool, error) {
	var name string
	err := s.repos.DB.QueryRow(ctx, `SELECT business_name FROM admin_removal_audit
		WHERE workspace_id = $1 AND admin_user_id = $2 AND action = 'removed' AND at > NOW() - INTERVAL '10 minutes'
		ORDER BY id DESC LIMIT 1`, id, adminUserID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("removal record: %w", err)
	}
	return name, true, nil
}
