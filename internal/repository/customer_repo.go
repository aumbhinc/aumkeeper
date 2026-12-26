package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrHasOrders is returned when deleting a customer who has orders: their
// sales history must stay, so the customer is marked inactive instead.
var ErrHasOrders = errors.New("customer has orders")

// CustomerRepository methods only see customers in the given workspace.
type CustomerRepository interface {
	Create(ctx context.Context, c domain.Customer) (domain.Customer, error)
	// List returns a workspace's customers ordered by name.
	List(ctx context.Context, workspaceID int) ([]domain.Customer, error)
	// Get returns one customer, or ErrNotFound.
	Get(ctx context.Context, workspaceID, id int) (domain.Customer, error)
	// Update saves c (matched on c.ID and c.WorkspaceID); ErrNotFound or
	// ErrDuplicate (email in use by another customer).
	Update(ctx context.Context, c domain.Customer) (domain.Customer, error)
	// Delete removes a customer with no orders; ErrNotFound or ErrHasOrders.
	Delete(ctx context.Context, workspaceID, id int) error
	// Activity sums up each customer's orders and invoices, keyed by
	// customer ID, with up to recent of their latest orders.
	Activity(ctx context.Context, workspaceID, recent int) (map[int]domain.CustomerActivity, error)
	// SetPhoto stores a customer's photo, replacing any earlier one.
	// ErrNotFound if the customer is not in the workspace.
	SetPhoto(ctx context.Context, workspaceID, customerID int, data []byte) (time.Time, error)
	// Photo returns a customer's photo, or ErrNotFound.
	Photo(ctx context.Context, workspaceID, customerID int) ([]byte, time.Time, error)
	// PhotoVersions maps customer IDs that have a photo to when it changed.
	PhotoVersions(ctx context.Context, workspaceID int) (map[int]time.Time, error)
}

type customerRepository struct {
	repos *Repositories
}

func NewCustomerRepository(r *Repositories) CustomerRepository {
	return &customerRepository{repos: r}
}

func (r *customerRepository) Create(ctx context.Context, c domain.Customer) (domain.Customer, error) {
	if c.PriceLevel == "" {
		c.PriceLevel = domain.PriceLevelRetail
	}
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO customers (
			workspace_id, first_name, last_name, company, email, phone_number,
			street_address, city, state, zip_code, notes, status, price_level
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,COALESCE(NULLIF($13, ''), 'retail'))
		RETURNING id, created_at, updated_at
	`,
		c.WorkspaceID, c.FirstName, c.LastName, c.Company, c.Email, c.PhoneNumber,
		c.Street, c.City, c.State, c.ZipCode, c.Notes, c.Status, c.PriceLevel,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Customer{}, ErrDuplicate
		}
		return domain.Customer{}, fmt.Errorf("create customer: %w", err)
	}
	return c, nil
}

const customerColumns = `id, workspace_id, first_name, last_name, company, email,
	phone_number, street_address, city, state, zip_code, notes,
	status, created_at, updated_at, is_walk_in, price_level`

func scanCustomer(row interface{ Scan(...any) error }) (domain.Customer, error) {
	var c domain.Customer
	err := row.Scan(
		&c.ID, &c.WorkspaceID, &c.FirstName, &c.LastName, &c.Company, &c.Email,
		&c.PhoneNumber, &c.Street, &c.City, &c.State, &c.ZipCode, &c.Notes,
		&c.Status, &c.CreatedAt, &c.UpdatedAt, &c.WalkIn, &c.PriceLevel,
	)
	return c, err
}

func (r *customerRepository) Get(ctx context.Context, workspaceID, id int) (domain.Customer, error) {
	c, err := scanCustomer(r.repos.DB.QueryRow(ctx,
		`SELECT `+customerColumns+` FROM customers WHERE id = $1 AND workspace_id = $2`, id, workspaceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Customer{}, ErrNotFound
	}
	if err != nil {
		return domain.Customer{}, fmt.Errorf("get customer: %w", err)
	}
	return c, nil
}

// Update saves c. When c.OpenedVersion is set and is no longer the
// latest, ErrEditConflict means someone else saved the customer since,
// and nothing changed (#1545).
func (r *customerRepository) Update(ctx context.Context, c domain.Customer) (domain.Customer, error) {
	var opened *time.Time
	if !c.OpenedVersion.IsZero() {
		opened = &c.OpenedVersion
	}
	out, err := scanCustomer(r.repos.DB.QueryRow(ctx, `
		UPDATE customers SET
			first_name = $3, last_name = $4, company = $5, email = $6,
			phone_number = $7, street_address = $8, city = $9, state = $10,
			zip_code = $11, notes = $12, status = $13, price_level = COALESCE(NULLIF($14, ''), price_level), updated_at = NOW()
		WHERE id = $1 AND workspace_id = $2 AND ($15::timestamptz IS NULL OR updated_at = $15)
		RETURNING `+customerColumns,
		c.ID, c.WorkspaceID, c.FirstName, c.LastName, c.Company, c.Email,
		c.PhoneNumber, c.Street, c.City, c.State, c.ZipCode, c.Notes, c.Status, c.PriceLevel, opened,
	))
	if errors.Is(err, pgx.ErrNoRows) {
		if opened != nil {
			if _, err := r.Get(ctx, c.WorkspaceID, c.ID); err != nil {
				return domain.Customer{}, err
			}
			return domain.Customer{}, ErrEditConflict
		}
		return domain.Customer{}, ErrNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Customer{}, ErrDuplicate
		}
		return domain.Customer{}, fmt.Errorf("update customer: %w", err)
	}
	return out, nil
}

func (r *customerRepository) Delete(ctx context.Context, workspaceID, id int) error {
	// One statement, so an order placed meanwhile cannot slip in between
	// the check and the delete (the foreign key would refuse it anyway).
	tag, err := r.repos.DB.Exec(ctx, `
		DELETE FROM customers c
		WHERE c.id = $1 AND c.workspace_id = $2
		  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id)
		  AND NOT EXISTS (SELECT 1 FROM imported_orders i WHERE i.customer_id = c.id AND i.state <> 'discarded')
	`, id, workspaceID)
	if err != nil {
		return fmt.Errorf("delete customer: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var exists bool
	if err := r.repos.DB.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM customers WHERE id = $1 AND workspace_id = $2)`,
		id, workspaceID).Scan(&exists); err != nil {
		return fmt.Errorf("delete customer: %w", err)
	}
	if exists {
		return ErrHasOrders
	}
	return ErrNotFound
}

func (r *customerRepository) Activity(ctx context.Context, workspaceID, recent int) (map[int]domain.CustomerActivity, error) {
	out := map[int]domain.CustomerActivity{}

	rows, err := r.repos.DB.Query(ctx, `
		SELECT o.customer_id,
		       count(*),
		       count(*) FILTER (WHERE o.status = 'open'),
		       COALESCE(sum(o.total - COALESCE(rv.returned, 0)) FILTER (WHERE o.status <> 'cancelled'), 0)::float8,
		       COALESCE(sum(i.amount - i.amount_paid) FILTER (WHERE i.status = 'unpaid'), 0)::float8,
		       count(i.id) FILTER (WHERE i.status = 'unpaid'),
		       max(o.order_date),
		       COALESCE((array_agg(i.id ORDER BY o.order_date, o.number) FILTER (WHERE i.status = 'unpaid'))[1], 0),
		       COALESCE((array_agg(i.number ORDER BY o.order_date, o.number) FILTER (WHERE i.status = 'unpaid'))[1], 0),
		       COALESCE((array_agg((i.amount - i.amount_paid) ORDER BY o.order_date, o.number) FILTER (WHERE i.status = 'unpaid'))[1], 0)::float8
		FROM orders o
		LEFT JOIN invoices i ON i.order_id = o.id
		LEFT JOIN (
			SELECT r.order_id, sum(r.net_cents + r.tax_cents) / 100.0 AS returned
			FROM sale_reversals r JOIN orders ro ON ro.id = r.order_id
			WHERE ro.workspace_id = $1 GROUP BY r.order_id
		) rv ON rv.order_id = o.id
		WHERE o.workspace_id = $1
		GROUP BY o.customer_id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("customer activity: %w", err)
	}
	for rows.Next() {
		var id int
		var a domain.CustomerActivity
		var last time.Time
		if err := rows.Scan(&id, &a.Orders, &a.OpenOrders, &a.Sales, &a.Unpaid, &a.UnpaidCount, &last, &a.OldestUnpaidID, &a.OldestUnpaidNumber, &a.OldestUnpaidBalance); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan customer activity: %w", err)
		}
		a.LastOrderOn = &last
		out[id] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("customer activity: %w", err)
	}

	rows, err = r.repos.DB.Query(ctx, `
		SELECT customer_id, id, number, order_date, status, total::float8,
		       COALESCE(invoice_id, 0), COALESCE(invoice_number, 0), COALESCE(invoice_status, ''),
		       COALESCE(invoice_paid, 0)::float8, COALESCE(invoice_due, 0)::float8,
		       COALESCE((SELECT sum(sr.net_cents + sr.tax_cents) FROM sale_reversals sr WHERE sr.order_id = ranked.id), 0)::float8 / 100,
		       EXISTS (SELECT 1 FROM sale_reversals sr WHERE sr.order_id = ranked.id AND sr.kind = 'void')
		FROM (
			SELECT o.customer_id, o.id, o.number, o.order_date, o.status, o.total,
			       i.id AS invoice_id, i.number AS invoice_number, i.status AS invoice_status, i.amount_paid AS invoice_paid, i.amount - i.amount_paid AS invoice_due,
			       row_number() OVER (PARTITION BY o.customer_id ORDER BY o.order_date DESC, o.number DESC) AS n
			FROM orders o
			LEFT JOIN invoices i ON i.order_id = o.id
			WHERE o.workspace_id = $1
		) ranked
		WHERE n <= $2
		ORDER BY customer_id, n
	`, workspaceID, recent)
	if err != nil {
		return nil, fmt.Errorf("customer orders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var o domain.CustomerOrder
		if err := rows.Scan(&id, &o.ID, &o.Number, &o.OrderDate, &o.Status, &o.Total,
			&o.InvoiceID, &o.InvoiceNumber, &o.InvoiceStatus, &o.InvoicePaid, &o.InvoiceDue, &o.Returned, &o.Voided); err != nil {
			return nil, fmt.Errorf("scan customer order: %w", err)
		}
		a := out[id]
		a.RecentOrders = append(a.RecentOrders, o)
		out[id] = a
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("customer orders: %w", err)
	}
	rows.Close()

	// The latest payments, returns and refunds, by the same rules as a
	// statement (statementEntries): nothing on a void invoice counts.
	rows, err = r.repos.DB.Query(ctx, `
		SELECT customer_id, d, kind, inv, note, cents
		FROM (
			SELECT e.*, row_number() OVER (PARTITION BY customer_id ORDER BY d DESC, ord DESC, rid DESC) AS n
			FROM (
				SELECT o.customer_id, r.reversal_date AS d, 2 AS ord, 'credit' AS kind, i.number AS inv,
				       r.kind AS note, -(r.net_cents + r.tax_cents)::bigint AS cents, r.id AS rid
				FROM sale_reversals r
				JOIN orders o ON o.id = r.order_id
				JOIN invoices i ON i.order_id = o.id AND i.workspace_id = o.workspace_id
				WHERE o.workspace_id = $1 AND i.status <> 'void'
				UNION ALL
				SELECT t.customer_id, t.business_date, CASE WHEN t.cents >= 0 THEN 3 ELSE 4 END,
				       CASE WHEN t.cents >= 0 THEN 'payment' ELSE 'refund' END,
				       COALESCE(t.invoice_number, 0), t.method, (-t.cents)::bigint, COALESCE(t.reversal_id, t.payment_id)
				FROM financial_tender_events t
				WHERE t.workspace_id = $1 AND t.customer_id IS NOT NULL
				  AND NOT EXISTS (SELECT 1 FROM invoices v
				      WHERE v.id = t.invoice_id AND v.workspace_id = t.workspace_id AND v.status = 'void')
			) e
		) ranked
		WHERE n <= $2
		ORDER BY customer_id, n
	`, workspaceID, recent)
	if err != nil {
		return nil, fmt.Errorf("customer payments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var l domain.StatementLine
		if err := rows.Scan(&id, &l.Date, &l.Kind, &l.Invoice, &l.Note, &l.Cents); err != nil {
			return nil, fmt.Errorf("scan customer payment: %w", err)
		}
		a := out[id]
		a.RecentMoney = append(a.RecentMoney, l)
		out[id] = a
	}
	return out, rows.Err()
}

func (r *customerRepository) List(ctx context.Context, workspaceID int) ([]domain.Customer, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, first_name, last_name, company, email,
		       phone_number, street_address, city, state, zip_code, notes,
		       status, created_at, updated_at, is_walk_in, price_level
		FROM customers
		WHERE workspace_id = $1
		ORDER BY lower(COALESCE(NULLIF(last_name, ''), company)), lower(first_name), id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list customers: %w", err)
	}
	defer rows.Close()

	var out []domain.Customer
	for rows.Next() {
		var c domain.Customer
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.FirstName, &c.LastName, &c.Company, &c.Email,
			&c.PhoneNumber, &c.Street, &c.City, &c.State, &c.ZipCode, &c.Notes,
			&c.Status, &c.CreatedAt, &c.UpdatedAt, &c.WalkIn, &c.PriceLevel,
		); err != nil {
			return nil, fmt.Errorf("scan customer: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *customerRepository) SetPhoto(ctx context.Context, workspaceID, customerID int, data []byte) (time.Time, error) {
	var at time.Time
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO customer_photos (customer_id, workspace_id, data)
		SELECT c.id, c.workspace_id, $3 FROM customers c WHERE c.id = $2 AND c.workspace_id = $1
		ON CONFLICT (customer_id) DO UPDATE SET data = EXCLUDED.data, updated_at = NOW()
		RETURNING updated_at
	`, workspaceID, customerID, data).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("set customer photo: %w", err)
	}
	return at, nil
}

func (r *customerRepository) Photo(ctx context.Context, workspaceID, customerID int) ([]byte, time.Time, error) {
	var data []byte
	var at time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT data, updated_at FROM customer_photos WHERE workspace_id = $1 AND customer_id = $2
	`, workspaceID, customerID).Scan(&data, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, ErrNotFound
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("customer photo: %w", err)
	}
	return data, at, nil
}

func (r *customerRepository) PhotoVersions(ctx context.Context, workspaceID int) (map[int]time.Time, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT customer_id, updated_at FROM customer_photos WHERE workspace_id = $1
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("customer photo versions: %w", err)
	}
	defer rows.Close()
	out := map[int]time.Time{}
	for rows.Next() {
		var id int
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("scan customer photo versions: %w", err)
		}
		out[id] = at
	}
	return out, rows.Err()
}
