package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Possible-duplicate reasons (#437). None of them is proof: an owner
// reviews every pair, and nothing is merged automatically.
const (
	DuplicatePhone   = "phone"   // same phone number (last 10 digits)
	DuplicateName    = "name"    // same first and last name
	DuplicateCompany = "company" // same company name
	DuplicateEmail   = "email"   // a checkout guest typed this customer's email
)

// DuplicatePair is two customers that may be the same.
type DuplicatePair struct {
	A, B    MergeCustomer
	Reasons []string
}

// MergeCustomer is what an owner needs to judge one record.
type MergeCustomer struct {
	ID                               int
	Name, Email, Phone, Address      string
	Status, PriceLevel               string
	WalkIn                           bool
	CreatedAt                        time.Time
	Orders, OpenOrders               int
	Invoices, Documents, DocRequests int
	OrderTotalCents, BalanceCents    int64
	HasPhoto                         bool
}

// MergePreview is a proposed merge of Drop into Keep.
type MergePreview struct {
	Keep, Drop MergeCustomer
	// Blockers make the merge unsafe; it can't be done until they're fixed.
	Blockers []string
	// Notes say what will happen to details only Drop has.
	Notes []string
	// Version changes whenever either record or what it owns changes, so
	// a stale preview can't be confirmed.
	Version string
}

// MergeResult is what a merge did.
type MergeResult struct {
	KeptID, MergedID       int
	OrdersMoved, DocsMoved int
	AlreadyMerged          bool
}

var (
	ErrMergeBlocked = errors.New("these customers can't be merged safely")
	ErrMergeChanged = errors.New("a customer changed since the merge was previewed")
)

type mergeQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

const mergeCustomerColumns = `
	c.id,
	COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), c.company),
	c.email, c.phone_number,
	TRIM(BOTH ', ' FROM concat_ws(', ', NULLIF(c.street_address, ''), NULLIF(c.city, ''), NULLIF(TRIM(c.state || ' ' || c.zip_code), ''))),
	c.status, c.price_level, c.is_walk_in, c.created_at,
	(SELECT COUNT(*) FROM orders o WHERE o.customer_id = c.id AND o.workspace_id = c.workspace_id)::int,
	(SELECT COUNT(*) FROM orders o WHERE o.customer_id = c.id AND o.workspace_id = c.workspace_id AND o.status = 'open')::int,
	(SELECT COUNT(*) FROM invoices i JOIN orders o ON o.id = i.order_id
	 WHERE o.customer_id = c.id AND o.workspace_id = c.workspace_id AND i.status <> 'void')::int,
	(SELECT COUNT(*) FROM customer_documents d WHERE d.customer_id = c.id AND d.workspace_id = c.workspace_id)::int,
	(SELECT COUNT(*) FROM customer_document_requests r WHERE r.customer_id = c.id AND r.workspace_id = c.workspace_id)::int,
	(SELECT COALESCE(ROUND(SUM(o.total) * 100), 0) FROM orders o WHERE o.customer_id = c.id AND o.workspace_id = c.workspace_id AND o.status <> 'cancelled')::bigint
	- (SELECT COALESCE(SUM(sr.net_cents + sr.tax_cents), 0) FROM sale_reversals sr JOIN orders o ON o.id = sr.order_id
	   WHERE o.customer_id = c.id AND o.workspace_id = c.workspace_id AND o.status <> 'cancelled')::bigint,
	(SELECT COALESCE(ROUND(SUM(GREATEST(i.amount - i.amount_paid, 0)) * 100), 0) FROM invoices i JOIN orders o ON o.id = i.order_id
	 WHERE o.customer_id = c.id AND o.workspace_id = c.workspace_id AND i.status <> 'void')::bigint,
	EXISTS (SELECT 1 FROM customer_photos p WHERE p.customer_id = c.id),
	c.updated_at`

func scanMergeCustomer(row pgx.Row) (MergeCustomer, time.Time, error) {
	var c MergeCustomer
	var updated time.Time
	err := row.Scan(&c.ID, &c.Name, &c.Email, &c.Phone, &c.Address, &c.Status, &c.PriceLevel, &c.WalkIn, &c.CreatedAt,
		&c.Orders, &c.OpenOrders, &c.Invoices, &c.Documents, &c.DocRequests, &c.OrderTotalCents, &c.BalanceCents,
		&c.HasPhoto, &updated)
	return c, updated, err
}

func loadMergeCustomer(ctx context.Context, db mergeQuerier, workspaceID, id int, lock bool) (MergeCustomer, string, error) {
	query := `SELECT ` + mergeCustomerColumns + ` FROM customers c WHERE c.workspace_id = $1 AND c.id = $2`
	if lock {
		query += ` FOR UPDATE OF c`
	}
	c, updated, err := scanMergeCustomer(db.QueryRow(ctx, query, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, "", ErrNotFound
	}
	if err != nil {
		return c, "", fmt.Errorf("load customer %d: %w", id, err)
	}
	version := fmt.Sprintf("%d.%d.%d.%d.%d", c.ID, updated.UnixMicro(), c.Orders, c.Documents+c.DocRequests, c.Invoices)
	return c, version, nil
}

// FindDuplicateCustomers lists pairs of customers in one workspace that may
// be the same person or business, most reasons first. Walk-in records are
// never included.
func FindDuplicateCustomers(ctx context.Context, db mergeQuerier, workspaceID, limit int) ([]DuplicatePair, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := db.Query(ctx, `
		WITH c AS (
			SELECT id, email, notes,
			       NULLIF(right(regexp_replace(phone_number, '\D', '', 'g'), 10), '') AS phone,
			       length(regexp_replace(phone_number, '\D', '', 'g')) AS phone_len,
			       NULLIF(lower(regexp_replace(TRIM(first_name || ' ' || last_name), '\s+', ' ', 'g')), '') AS full_name,
			       NULLIF(lower(TRIM(company)), '') AS company
			FROM customers WHERE workspace_id = $1 AND NOT is_walk_in
		), matches AS (
			SELECT a.id AS a, b.id AS b, 'phone' AS reason FROM c a JOIN c b ON a.phone = b.phone AND a.id < b.id
			WHERE a.phone_len >= 7 AND b.phone_len >= 7
			UNION ALL
			SELECT a.id, b.id, 'name' FROM c a JOIN c b ON a.full_name = b.full_name AND a.id < b.id
			UNION ALL
			SELECT a.id, b.id, 'company' FROM c a JOIN c b ON a.company = b.company AND a.id < b.id
			UNION ALL
			-- Online checkout keeps a guest separate when its unverified
			-- email belongs to an existing customer, and says so in notes.
			SELECT LEAST(g.id, k.id), GREATEST(g.id, k.id), 'email'
			FROM c g JOIN c k ON k.email <> '' AND g.id <> k.id
			WHERE g.email = '' AND g.notes LIKE '%matches one of your customers%'
			  AND position(lower('Email ' || k.email || ' matches') IN lower(g.notes)) > 0
		)
		SELECT a, b, array_agg(DISTINCT reason ORDER BY reason) FROM matches
		GROUP BY a, b ORDER BY COUNT(DISTINCT reason) DESC, a, b LIMIT $2
	`, workspaceID, limit)
	if err != nil {
		return nil, fmt.Errorf("find duplicate customers: %w", err)
	}
	type pair struct {
		a, b    int
		reasons []string
	}
	var pairs []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.a, &p.b, &p.reasons); err != nil {
			rows.Close()
			return nil, err
		}
		pairs = append(pairs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]DuplicatePair, 0, len(pairs))
	for _, p := range pairs {
		a, _, err := loadMergeCustomer(ctx, db, workspaceID, p.a, false)
		if err != nil {
			return nil, err
		}
		b, _, err := loadMergeCustomer(ctx, db, workspaceID, p.b, false)
		if err != nil {
			return nil, err
		}
		out = append(out, DuplicatePair{A: a, B: b, Reasons: p.reasons})
	}
	return out, nil
}

// PreviewCustomerMerge shows what merging drop into keep would do and what
// stands in the way. Both must belong to workspaceID.
func PreviewCustomerMerge(ctx context.Context, db mergeQuerier, workspaceID, keepID, dropID int) (MergePreview, error) {
	return previewMerge(ctx, db, workspaceID, keepID, dropID, false)
}

func previewMerge(ctx context.Context, db mergeQuerier, workspaceID, keepID, dropID int, lock bool) (MergePreview, error) {
	var p MergePreview
	if workspaceID <= 0 || keepID <= 0 || dropID <= 0 {
		return p, ErrNotFound
	}
	if keepID == dropID {
		return p, ErrMergeBlocked
	}
	// Lock in id order so two opposite merges can't deadlock.
	first, second := keepID, dropID
	if first > second {
		first, second = second, first
	}
	got := map[int]MergeCustomer{}
	versions := map[int]string{}
	for _, id := range []int{first, second} {
		c, v, err := loadMergeCustomer(ctx, db, workspaceID, id, lock)
		if err != nil {
			return p, err
		}
		got[id], versions[id] = c, v
	}
	p.Keep, p.Drop = got[keepID], got[dropID]
	p.Version = versions[keepID] + "/" + versions[dropID]

	if p.Keep.WalkIn || p.Drop.WalkIn {
		p.Blockers = append(p.Blockers, "The walk-in customer can't be merged. Its sales belong to no one in particular.")
	}
	if p.Keep.PriceLevel != p.Drop.PriceLevel {
		p.Blockers = append(p.Blockers, fmt.Sprintf("They have different price levels (%s and %s). Set both to the same level first, so no one's prices change by surprise.", p.Keep.PriceLevel, p.Drop.PriceLevel))
	}
	if p.Drop.HasPhoto && p.Keep.HasPhoto {
		p.Notes = append(p.Notes, "Both have a photo. The kept customer's photo stays; the other is deleted.")
	}
	if p.Drop.Email != "" && p.Keep.Email != "" && !strings.EqualFold(p.Drop.Email, p.Keep.Email) {
		p.Notes = append(p.Notes, "Both have an email. The kept customer's email stays; "+p.Drop.Email+" is saved in their notes.")
	}
	if p.Drop.Phone != "" && p.Keep.Phone != "" && p.Drop.Phone != p.Keep.Phone {
		p.Notes = append(p.Notes, "Both have a phone number. The kept customer's stays; "+p.Drop.Phone+" is saved in their notes.")
	}
	if p.Drop.Status != p.Keep.Status {
		p.Notes = append(p.Notes, "The kept customer stays "+p.Keep.Status+".")
	}
	return p, nil
}

// MergeCustomers moves everything drop owns (orders and their invoices,
// documents, document requests, photo) to keep, fills keep's blank details
// from drop, records the merge, and deletes drop, all in one transaction.
// version must match a fresh preview. Totals are checked before commit.
// Repeating a finished merge returns AlreadyMerged.
func MergeCustomers(ctx context.Context, pool *pgxpool.Pool, workspaceID, keepID, dropID, userID int, version string) (MergeResult, error) {
	res := MergeResult{KeptID: keepID, MergedID: dropID}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	// Sales lock the workspace first. Rows written below point at it, so take
	// it before the customers, or this and a sale can each wait for the other (#1544).
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return res, fmt.Errorf("lock workspace: %w", err)
	}
	p, err := previewMerge(ctx, tx, workspaceID, keepID, dropID, true)
	if errors.Is(err, ErrNotFound) {
		var kept int
		if e := tx.QueryRow(ctx, `SELECT kept_customer_id FROM customer_merges WHERE workspace_id = $1 AND merged_customer_id = $2`,
			workspaceID, dropID).Scan(&kept); e == nil && kept == keepID {
			res.AlreadyMerged = true
			return res, nil
		}
		return res, ErrNotFound
	}
	if err != nil {
		return res, err
	}
	if len(p.Blockers) > 0 {
		return res, ErrMergeBlocked
	}
	if version == "" || p.Version != version {
		return res, ErrMergeChanged
	}
	beforeTotal := p.Keep.OrderTotalCents + p.Drop.OrderTotalCents
	beforeBalance := p.Keep.BalanceCents + p.Drop.BalanceCents
	beforeOrders := p.Keep.Orders + p.Drop.Orders

	moved, err := tx.Exec(ctx, `UPDATE orders SET customer_id = $3, updated_at = NOW() WHERE workspace_id = $1 AND customer_id = $2`, workspaceID, dropID, keepID)
	if err != nil {
		return res, fmt.Errorf("move orders: %w", err)
	}
	res.OrdersMoved = int(moved.RowsAffected())
	// Imported drafts and past orders follow too (#1756). They are not sales,
	// so they are not in the totals checked below.
	if _, err := tx.Exec(ctx, `UPDATE imported_orders SET customer_id = $3, updated_at = NOW() WHERE workspace_id = $1 AND customer_id = $2`, workspaceID, dropID, keepID); err != nil {
		return res, fmt.Errorf("move imported orders: %w", err)
	}
	docs, err := tx.Exec(ctx, `UPDATE customer_documents SET customer_id = $3 WHERE workspace_id = $1 AND customer_id = $2`, workspaceID, dropID, keepID)
	if err != nil {
		return res, fmt.Errorf("move documents: %w", err)
	}
	reqs, err := tx.Exec(ctx, `UPDATE customer_document_requests SET customer_id = $3 WHERE workspace_id = $1 AND customer_id = $2`, workspaceID, dropID, keepID)
	if err != nil {
		return res, fmt.Errorf("move document requests: %w", err)
	}
	res.DocsMoved = int(docs.RowsAffected() + reqs.RowsAffected())
	// Support cases follow the person they are about (#460).
	if _, err := tx.Exec(ctx, `UPDATE support_cases SET customer_id = $3, updated_at = NOW() WHERE workspace_id = $1 AND customer_id = $2`, workspaceID, dropID, keepID); err != nil {
		return res, fmt.Errorf("move support cases: %w", err)
	}
	if !p.Keep.HasPhoto && p.Drop.HasPhoto {
		if _, err := tx.Exec(ctx, `UPDATE customer_photos SET customer_id = $2 WHERE customer_id = $1`, dropID, keepID); err != nil {
			return res, fmt.Errorf("move photo: %w", err)
		}
	}

	// What drop said that keep doesn't: kept in notes, never lost.
	var dropFirst, dropLast, dropCompany, dropStreet, dropCity, dropState, dropZip, dropNotes string
	if err := tx.QueryRow(ctx, `SELECT first_name, last_name, company, street_address, city, state, zip_code, notes FROM customers WHERE id = $1`, dropID).
		Scan(&dropFirst, &dropLast, &dropCompany, &dropStreet, &dropCity, &dropState, &dropZip, &dropNotes); err != nil {
		return res, err
	}
	note := fmt.Sprintf("Merged customer #%d (%s) on %s.", dropID, p.Drop.Name, time.Now().UTC().Format("Jan 2, 2006"))
	if p.Drop.Email != "" && p.Keep.Email != "" && !strings.EqualFold(p.Drop.Email, p.Keep.Email) {
		note += " Their email: " + p.Drop.Email + "."
	}
	if p.Drop.Phone != "" && p.Keep.Phone != "" && p.Drop.Phone != p.Keep.Phone {
		note += " Their phone: " + p.Drop.Phone + "."
	}
	if strings.TrimSpace(dropNotes) != "" {
		note += " Their notes: " + strings.TrimSpace(dropNotes)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO customer_merges (workspace_id, kept_customer_id, merged_customer_id, merged_name, merged_email, merged_phone,
		                             orders_moved, documents_moved, merged_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, workspaceID, keepID, dropID, p.Drop.Name, p.Drop.Email, p.Drop.Phone, res.OrdersMoved, res.DocsMoved, nullableUser(userID)); err != nil {
		return res, fmt.Errorf("record merge: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM customers WHERE id = $1 AND workspace_id = $2`, dropID, workspaceID); err != nil {
		return res, fmt.Errorf("remove merged customer: %w", err)
	}
	// Fill only blanks; the email moves after drop is gone (emails are unique).
	if _, err := tx.Exec(ctx, `
		UPDATE customers SET
		    first_name = CASE WHEN first_name = '' AND last_name = '' THEN $3 ELSE first_name END,
		    last_name = CASE WHEN first_name = '' AND last_name = '' THEN $4 ELSE last_name END,
		    company = CASE WHEN company = '' THEN $5 ELSE company END,
		    email = CASE WHEN email = '' THEN $6 ELSE email END,
		    phone_number = CASE WHEN phone_number = '' THEN $7 ELSE phone_number END,
		    street_address = CASE WHEN street_address = '' AND city = '' THEN $8 ELSE street_address END,
		    city = CASE WHEN street_address = '' AND city = '' THEN $9 ELSE city END,
		    state = CASE WHEN street_address = '' AND city = '' THEN $10 ELSE state END,
		    zip_code = CASE WHEN street_address = '' AND city = '' THEN $11 ELSE zip_code END,
		    notes = TRIM(BOTH E'\n' FROM notes || E'\n' || $12),
		    updated_at = NOW()
		WHERE id = $2 AND workspace_id = $1
	`, workspaceID, keepID, dropFirst, dropLast, dropCompany, p.Drop.Email, p.Drop.Phone, dropStreet, dropCity, dropState, dropZip, note); err != nil {
		return res, fmt.Errorf("update kept customer: %w", err)
	}

	after, _, err := loadMergeCustomer(ctx, tx, workspaceID, keepID, false)
	if err != nil {
		return res, err
	}
	if after.OrderTotalCents != beforeTotal || after.BalanceCents != beforeBalance || after.Orders != beforeOrders {
		return res, fmt.Errorf("merge would change totals (orders %d→%d, sales %d→%d, balance %d→%d); nothing was changed",
			beforeOrders, after.Orders, beforeTotal, after.OrderTotalCents, beforeBalance, after.BalanceCents)
	}
	return res, tx.Commit(ctx)
}

func nullableUser(id int) any {
	if id > 0 {
		return id
	}
	return nil
}
