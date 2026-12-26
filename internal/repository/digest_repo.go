package repository

import (
	"context"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/digest"
)

// DigestStore reads daily digest contents and records sends
// (digest.Store), and keeps each person's digest settings.
type DigestStore struct{ repos *Repositories }

func NewDigestStore(r *Repositories) *DigestStore { return &DigestStore{repos: r} }

var _ digest.Store = (*DigestStore)(nil)

// Due lists businesses that can still use the app (paying, payment being
// retried, or a trial that hasn't ended) where clock says it is time to
// send, with something to act on today.
func (s *DigestStore) Due(ctx context.Context, clock digest.Clock) ([]digest.Workspace, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT w.id, w.name, w.currency, w.time_zone
		FROM workspaces w JOIN subscriptions sub ON sub.workspace_id = w.id
		WHERE sub.status IN ('active', 'past_due')
		   OR (sub.status = 'trialing' AND sub.trial_ends_at > NOW())
		ORDER BY w.id`)
	if err != nil {
		return nil, fmt.Errorf("digest workspaces: %w", err)
	}
	var spaces []digest.Workspace
	for rows.Next() {
		var w digest.Workspace
		var zone string
		if err := rows.Scan(&w.ID, &w.Business, &w.Currency, &zone); err != nil {
			rows.Close()
			return nil, fmt.Errorf("digest workspaces: %w", err)
		}
		var send bool
		if w.Today, send = clock(zone); send {
			spaces = append(spaces, w)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("digest workspaces: %w", err)
	}

	var out []digest.Workspace
	for _, w := range spaces {
		if err := s.fill(ctx, &w, w.Today.Format("2006-01-02"), w.Today); err != nil {
			return nil, err
		}
		if w.Tasks.Count+w.Stock.Count+w.Invoices.Count > 0 {
			out = append(out, w)
		}
	}
	return out, nil
}

// fill reads one workspace's three parts: the first few of each, most
// urgent first, with the full count.
func (s *DigestStore) fill(ctx context.Context, w *digest.Workspace, day string, today time.Time) error {
	db := s.repos.DB

	rows, err := db.Query(ctx, `
		SELECT t.title, COALESCE(NULLIF(TRIM(st.first_name || ' ' || st.last_name), ''), 'Unassigned'),
		       t.due_date, count(*) OVER ()
		FROM tasks t LEFT JOIN staff st ON st.id = t.staff_id AND st.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1 AND t.status IN ('todo', 'in_progress') AND t.due_date < $2::date
		ORDER BY t.due_date, t.id
		LIMIT $3`, w.ID, day, digest.MaxItems)
	if err != nil {
		return fmt.Errorf("digest tasks: %w", err)
	}
	for rows.Next() {
		var title, who string
		var due time.Time
		if err := rows.Scan(&title, &who, &due, &w.Tasks.Count); err != nil {
			rows.Close()
			return fmt.Errorf("digest tasks: %w", err)
		}
		w.Tasks.Items = append(w.Tasks.Items, digest.Item{Title: title, Detail: who + " · due " + due.Format("Jan 2")})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("digest tasks: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT name, stock_quantity, reorder_level, count(*) OVER ()
		FROM products p
		WHERE p.workspace_id = $1 AND `+onReorderList+`
		ORDER BY stock_quantity, name, id
		LIMIT $2`, w.ID, digest.MaxItems)
	if err != nil {
		return fmt.Errorf("digest stock: %w", err)
	}
	for rows.Next() {
		var name string
		var qty, reorder int
		if err := rows.Scan(&name, &qty, &reorder, &w.Stock.Count); err != nil {
			rows.Close()
			return fmt.Errorf("digest stock: %w", err)
		}
		detail := fmt.Sprintf("%d left", qty)
		if qty <= 0 {
			detail = "out of stock"
		}
		if reorder > 0 {
			detail += fmt.Sprintf(" · reorder at %d", reorder)
		}
		w.Stock.Items = append(w.Stock.Items, digest.Item{Title: name, Detail: detail})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("digest stock: %w", err)
	}

	rows, err = db.Query(ctx, `
		SELECT i.number,
		       COALESCE(NULLIF(TRIM(c.first_name || ' ' || c.last_name), ''), NULLIF(c.company, ''), 'Customer'),
		       (i.amount - i.amount_paid)::float8, i.due_date,
		       count(*) OVER (), (SUM(i.amount - i.amount_paid) OVER ())::float8
		FROM invoices i
		JOIN orders o ON o.id = i.order_id AND o.workspace_id = i.workspace_id
		JOIN customers c ON c.id = o.customer_id AND c.workspace_id = i.workspace_id
		WHERE i.workspace_id = $1 AND i.status = 'unpaid' AND i.due_date < $2::date
		  AND i.amount > i.amount_paid
		ORDER BY i.due_date, i.id
		LIMIT $3`, w.ID, day, digest.MaxItems)
	if err != nil {
		return fmt.Errorf("digest invoices: %w", err)
	}
	defer rows.Close()
	money := currency.For(w.Currency).Format
	var total float64
	for rows.Next() {
		var number int
		var customer string
		var balance float64
		var due time.Time
		if err := rows.Scan(&number, &customer, &balance, &due, &w.Invoices.Count, &total); err != nil {
			return fmt.Errorf("digest invoices: %w", err)
		}
		late := int(today.Sub(time.Date(due.Year(), due.Month(), due.Day(), 0, 0, 0, 0, time.UTC)).Hours() / 24)
		days := "days"
		if late == 1 {
			days = "day"
		}
		w.Invoices.Items = append(w.Invoices.Items, digest.Item{
			Title:  fmt.Sprintf("INV-%04d · %s", number, customer),
			Detail: fmt.Sprintf("%s · %d %s late", money(balance), late, days),
		})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("digest invoices: %w", err)
	}
	if w.Invoices.Count > 0 {
		w.Invoices.Total = money(total) + " overdue"
	}
	return nil
}

func (s *DigestStore) Recipients(ctx context.Context, workspaceID int) ([]digest.Recipient, error) {
	rows, err := s.repos.DB.Query(ctx, `
		SELECT m.user_id, u.email,
		       COALESCE(p.tasks, true), COALESCE(p.stock, true), COALESCE(p.invoices, true)
		FROM workspace_members m
		JOIN users u ON u.id = m.user_id
		LEFT JOIN digest_prefs p ON p.workspace_id = m.workspace_id AND p.user_id = m.user_id
		WHERE m.workspace_id = $1 AND m.role IN ('owner', 'admin') AND u.email <> ''
		ORDER BY m.user_id`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("digest recipients: %w", err)
	}
	defer rows.Close()
	var out []digest.Recipient
	for rows.Next() {
		var r digest.Recipient
		if err := rows.Scan(&r.UserID, &r.Email, &r.Prefs.Tasks, &r.Prefs.Stock, &r.Prefs.Invoices); err != nil {
			return nil, fmt.Errorf("digest recipients: %w", err)
		}
		r.Email = strings.TrimSpace(r.Email)
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *DigestStore) Claim(ctx context.Context, workspaceID, userID int, day time.Time) (bool, error) {
	tag, err := s.repos.DB.Exec(ctx,
		`INSERT INTO digest_sends (workspace_id, user_id, day) VALUES ($1, $2, $3::date) ON CONFLICT DO NOTHING`,
		workspaceID, userID, day.Format("2006-01-02"))
	if err != nil {
		return false, fmt.Errorf("digest claim: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *DigestStore) Release(ctx context.Context, workspaceID, userID int, day time.Time) error {
	if _, err := s.repos.DB.Exec(ctx,
		`DELETE FROM digest_sends WHERE workspace_id = $1 AND user_id = $2 AND day = $3::date`,
		workspaceID, userID, day.Format("2006-01-02")); err != nil {
		return fmt.Errorf("digest release: %w", err)
	}
	return nil
}

// Prefs is what userID wants in their digest for workspaceID (everything,
// until they change it).
func (s *DigestStore) Prefs(ctx context.Context, workspaceID, userID int) (digest.Prefs, error) {
	p := digest.AllOn
	err := s.repos.DB.QueryRow(ctx, `
		SELECT COALESCE((SELECT tasks FROM digest_prefs WHERE workspace_id = $1 AND user_id = $2), true),
		       COALESCE((SELECT stock FROM digest_prefs WHERE workspace_id = $1 AND user_id = $2), true),
		       COALESCE((SELECT invoices FROM digest_prefs WHERE workspace_id = $1 AND user_id = $2), true)`,
		workspaceID, userID).Scan(&p.Tasks, &p.Stock, &p.Invoices)
	if err != nil {
		return digest.AllOn, fmt.Errorf("digest prefs: %w", err)
	}
	return p, nil
}

// SetPrefs saves what userID wants in their digest for workspaceID.
func (s *DigestStore) SetPrefs(ctx context.Context, workspaceID, userID int, p digest.Prefs) error {
	_, err := s.repos.DB.Exec(ctx, `
		INSERT INTO digest_prefs (workspace_id, user_id, tasks, stock, invoices)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workspace_id, user_id) DO UPDATE
		SET tasks = EXCLUDED.tasks, stock = EXCLUDED.stock, invoices = EXCLUDED.invoices, updated_at = NOW()`,
		workspaceID, userID, p.Tasks, p.Stock, p.Invoices)
	if err != nil {
		return fmt.Errorf("save digest prefs: %w", err)
	}
	return nil
}
