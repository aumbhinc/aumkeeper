package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Support case errors.
var (
	// ErrSupportForbidden means the user is not a member of the workspace,
	// or the action is for owners and admins and they are neither.
	ErrSupportForbidden = errors.New("you can't do that on a support case")
	// ErrSupportInvalid means something entered is missing, too long, or
	// points at a customer, sale or person that doesn't fit.
	ErrSupportInvalid = errors.New("check what you entered")
	// ErrSupportResolved means the case is already resolved (or, for a
	// change that needs it open, resolved so it can't be changed).
	ErrSupportResolved = errors.New("this case is already resolved")
	// ErrSupportNotResolved means only a resolved case can be reopened.
	ErrSupportNotResolved = errors.New("this case is not resolved")
)

// SupportOpen is what a new case needs. Give a customer, a sale, or both
// (the sale's customer must match). OrderID 0 means no sale.
type SupportOpen struct {
	CustomerID, OrderID int
	Kind, Subject       string
	Details             string
	Due                 *time.Time
}

// SupportFilter narrows the list. Status is "open" (open and waiting, the
// default), "resolved" or "all".
type SupportFilter struct {
	Status                          string
	AssigneeID, CustomerID, OrderID int
}

// SupportRepository stores support cases. Every method is scoped to one
// workspace and checks the user's role itself:
//
//   - any member of the workspace may open a case and add a note;
//   - owners and admins assign, set the due date, mark waiting on the
//     customer, resolve and reopen.
//
// A case only records. Nothing here writes to orders, invoices, payments,
// the ledger or stock, and nothing here sends a message to anyone.
type SupportRepository interface {
	Open(ctx context.Context, workspaceID, userID int, in SupportOpen) (int, error)
	Get(ctx context.Context, workspaceID, id int) (domain.SupportCase, []domain.SupportEvent, error)
	List(ctx context.Context, workspaceID int, f SupportFilter) ([]domain.SupportCase, error)
	// Link checks a customer and/or sale for a new case and returns the
	// customer, their name and the sale's number (0 for none).
	Link(ctx context.Context, workspaceID, customerID, orderID int) (int, string, int, error)
	// People are the workspace members a case can be assigned to.
	People(ctx context.Context, workspaceID int) ([]domain.SupportPerson, error)
	AddNote(ctx context.Context, workspaceID, userID, id int, body string) error
	// Assign sets the owner (0 for nobody) and due date (nil for none).
	Assign(ctx context.Context, workspaceID, userID, id, assigneeID int, due *time.Time) error
	SetWaiting(ctx context.Context, workspaceID, userID, id int, waiting bool) error
	Resolve(ctx context.Context, workspaceID, userID, id int, resolution string) error
	Reopen(ctx context.Context, workspaceID, userID, id int, reason string) error
}

type supportRepository struct{ repos *Repositories }

func NewSupportRepository(r *Repositories) SupportRepository { return &supportRepository{repos: r} }

const (
	supportUserName     = `COALESCE(NULLIF(%s.full_name, ''), %s.email)`
	supportCustomerName = `COALESCE(NULLIF(BTRIM(cu.first_name || ' ' || cu.last_name), ''), NULLIF(cu.company, ''), c.customer_name)`
)

func userNameSQL(alias string) string { return fmt.Sprintf(supportUserName, alias, alias) }

var supportSelect = `SELECT c.id, c.workspace_id, COALESCE(c.customer_id, 0), ` + supportCustomerName + `,
	COALESCE(c.order_id, 0), COALESCE(o.number, 0), c.kind, c.subject, c.details, c.status,
	COALESCE(c.assigned_to, 0), COALESCE(` + userNameSQL("a") + `, ''), c.due_date, c.resolution,
	c.resolved_at, COALESCE(` + userNameSQL("rb") + `, ''), c.reopened_count, c.reopened_at,
	COALESCE(` + userNameSQL("ob") + `, ''), c.created_at, c.updated_at
	FROM support_cases c
	LEFT JOIN customers cu ON cu.id = c.customer_id AND cu.workspace_id = c.workspace_id
	LEFT JOIN orders o ON o.id = c.order_id AND o.workspace_id = c.workspace_id
	LEFT JOIN users a ON a.id = c.assigned_to
	LEFT JOIN users rb ON rb.id = c.resolved_by
	LEFT JOIN users ob ON ob.id = c.opened_by `

func scanSupportCase(row interface{ Scan(...any) error }) (domain.SupportCase, error) {
	var c domain.SupportCase
	err := row.Scan(&c.ID, &c.WorkspaceID, &c.CustomerID, &c.CustomerName, &c.OrderID, &c.OrderNumber,
		&c.Kind, &c.Subject, &c.Details, &c.Status, &c.AssigneeID, &c.AssigneeName, &c.Due, &c.Resolution,
		&c.ResolvedAt, &c.ResolvedByName, &c.ReopenedCount, &c.ReopenedAt, &c.OpenedByName,
		&c.CreatedAt, &c.Updated)
	return c, err
}

// supportActor is the signed-in member doing something.
type supportActor struct {
	ID      int
	Name    string
	Manager bool
}

// actor reads the user's role in the workspace; ErrSupportForbidden when
// they are not a member (a store-device sign-in has no user).
func supportWho(ctx context.Context, tx pgx.Tx, workspaceID, userID int) (supportActor, error) {
	a := supportActor{ID: userID}
	var role string
	err := tx.QueryRow(ctx, `SELECT m.role, `+userNameSQL("u")+` FROM workspace_members m
		JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2`, workspaceID, userID).Scan(&role, &a.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrSupportForbidden
	}
	if err != nil {
		return a, fmt.Errorf("check support role: %w", err)
	}
	a.Manager = role == domain.RoleOwner || role == domain.RoleAdmin
	return a, nil
}

func supportManager(ctx context.Context, tx pgx.Tx, workspaceID, userID int) (supportActor, error) {
	a, err := supportWho(ctx, tx, workspaceID, userID)
	if err != nil {
		return a, err
	}
	if !a.Manager {
		return a, ErrSupportForbidden
	}
	return a, nil
}

// lockSupportCase locks the case row and returns its status.
func lockSupportCase(ctx context.Context, tx pgx.Tx, workspaceID, id int) (string, error) {
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM support_cases WHERE id = $1 AND workspace_id = $2 FOR UPDATE`,
		id, workspaceID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("lock support case: %w", err)
	}
	return status, nil
}

func addSupportEvent(ctx context.Context, tx pgx.Tx, workspaceID, caseID int, kind, body string, a supportActor) error {
	if _, err := tx.Exec(ctx, `INSERT INTO support_case_events (case_id, workspace_id, kind, body, actor_id, actor_name)
		VALUES ($1, $2, $3, $4, $5, $6)`, caseID, workspaceID, kind, body, a.ID, a.Name); err != nil {
		return fmt.Errorf("record support event: %w", err)
	}
	return nil
}

func cleanSupportText(s string, max int, required bool) (string, bool) {
	s = strings.TrimSpace(s)
	if (required && s == "") || utf8.RuneCountInString(s) > max {
		return "", false
	}
	return s, true
}

type supportQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// supportLink checks what a case would be about: a customer, a sale, or a
// sale and its customer. Both must belong to the workspace and agree. It
// returns the customer, the customer's name and the sale's number (0 for no
// sale). ErrNotFound for something that isn't in this workspace.
func supportLink(ctx context.Context, q supportQuerier, workspaceID, customerID, orderID int) (int, string, int, error) {
	number := 0
	if orderID > 0 {
		var orderCustomer int
		err := q.QueryRow(ctx, `SELECT customer_id, number FROM orders WHERE id = $1 AND workspace_id = $2`,
			orderID, workspaceID).Scan(&orderCustomer, &number)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, "", 0, ErrNotFound
		}
		if err != nil {
			return 0, "", 0, fmt.Errorf("read sale: %w", err)
		}
		if customerID != 0 && customerID != orderCustomer {
			return 0, "", 0, ErrSupportInvalid
		}
		customerID = orderCustomer
	}
	if customerID <= 0 {
		return 0, "", 0, ErrSupportInvalid
	}
	var name string
	err := q.QueryRow(ctx, `SELECT COALESCE(NULLIF(BTRIM(first_name || ' ' || last_name), ''), NULLIF(company, ''), 'Customer')
		FROM customers WHERE id = $1 AND workspace_id = $2`, customerID, workspaceID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", 0, ErrNotFound
	}
	if err != nil {
		return 0, "", 0, fmt.Errorf("read customer: %w", err)
	}
	return customerID, name, number, nil
}

func (r *supportRepository) Link(ctx context.Context, workspaceID, customerID, orderID int) (int, string, int, error) {
	return supportLink(ctx, r.repos.DB, workspaceID, customerID, orderID)
}

func (r *supportRepository) Open(ctx context.Context, workspaceID, userID int, in SupportOpen) (int, error) {
	subject, ok1 := cleanSupportText(in.Subject, domain.SupportSubjectMax, true)
	details, ok2 := cleanSupportText(in.Details, domain.SupportNoteMax, false)
	if !ok1 || !ok2 || !domain.ValidSupportKind(in.Kind) {
		return 0, ErrSupportInvalid
	}
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	who, err := supportWho(ctx, tx, workspaceID, userID)
	if err != nil {
		return 0, err
	}
	customerID, name, _, err := supportLink(ctx, tx, workspaceID, in.CustomerID, in.OrderID)
	if err != nil {
		return 0, err
	}
	var orderID *int
	if in.OrderID > 0 {
		orderID = &in.OrderID
	}
	var id int
	if err := tx.QueryRow(ctx, `INSERT INTO support_cases
		(workspace_id, customer_id, customer_name, order_id, kind, subject, details, due_date, opened_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING id`,
		workspaceID, customerID, name, orderID, in.Kind, subject, details, in.Due, userID).Scan(&id); err != nil {
		return 0, fmt.Errorf("open support case: %w", err)
	}
	if err := addSupportEvent(ctx, tx, workspaceID, id, "opened", subject, who); err != nil {
		return 0, err
	}
	return id, tx.Commit(ctx)
}

func (r *supportRepository) Get(ctx context.Context, workspaceID, id int) (domain.SupportCase, []domain.SupportEvent, error) {
	c, err := scanSupportCase(r.repos.DB.QueryRow(ctx, supportSelect+`WHERE c.id = $1 AND c.workspace_id = $2`, id, workspaceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return c, nil, ErrNotFound
	}
	if err != nil {
		return c, nil, fmt.Errorf("read support case: %w", err)
	}
	rows, err := r.repos.DB.Query(ctx, `SELECT id, kind, body, actor_name, created_at FROM support_case_events
		WHERE case_id = $1 AND workspace_id = $2 ORDER BY id`, id, workspaceID)
	if err != nil {
		return c, nil, fmt.Errorf("read support history: %w", err)
	}
	defer rows.Close()
	var events []domain.SupportEvent
	for rows.Next() {
		var e domain.SupportEvent
		if err := rows.Scan(&e.ID, &e.Kind, &e.Body, &e.ActorName, &e.CreatedAt); err != nil {
			return c, nil, err
		}
		events = append(events, e)
	}
	return c, events, rows.Err()
}

func (r *supportRepository) List(ctx context.Context, workspaceID int, f SupportFilter) ([]domain.SupportCase, error) {
	q := supportSelect + `WHERE c.workspace_id = $1`
	args := []any{workspaceID}
	add := func(cond string, v any) {
		args = append(args, v)
		q += fmt.Sprintf(" AND "+cond, len(args))
	}
	switch f.Status {
	case "all":
	case domain.SupportResolved:
		q += ` AND c.status = 'resolved'`
	default:
		q += ` AND c.status <> 'resolved'`
	}
	if f.AssigneeID > 0 {
		add("c.assigned_to = $%d", f.AssigneeID)
	}
	if f.CustomerID > 0 {
		add("c.customer_id = $%d", f.CustomerID)
	}
	if f.OrderID > 0 {
		add("c.order_id = $%d", f.OrderID)
	}
	q += ` ORDER BY (c.status = 'resolved'), c.due_date NULLS LAST, c.id DESC LIMIT 200`
	rows, err := r.repos.DB.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list support cases: %w", err)
	}
	defer rows.Close()
	var out []domain.SupportCase
	for rows.Next() {
		c, err := scanSupportCase(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// People are who a case can be assigned to. Not an accountant, who can't
// open one (#1537).
func (r *supportRepository) People(ctx context.Context, workspaceID int) ([]domain.SupportPerson, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT m.user_id, `+userNameSQL("u")+` FROM workspace_members m
		JOIN users u ON u.id = m.user_id WHERE m.workspace_id = $1 AND m.role <> 'accountant' ORDER BY 2, 1`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list support people: %w", err)
	}
	defer rows.Close()
	var out []domain.SupportPerson
	for rows.Next() {
		var p domain.SupportPerson
		if err := rows.Scan(&p.UserID, &p.Name); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// change runs one locked change to a case: check the role, lock the case,
// run fn, bump updated_at, commit.
func (r *supportRepository) change(ctx context.Context, workspaceID, userID, id int, manager bool,
	fn func(tx pgx.Tx, who supportActor, status string) error) error {
	tx, err := r.repos.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var who supportActor
	if manager {
		who, err = supportManager(ctx, tx, workspaceID, userID)
	} else {
		who, err = supportWho(ctx, tx, workspaceID, userID)
	}
	if err != nil {
		return err
	}
	status, err := lockSupportCase(ctx, tx, workspaceID, id)
	if err != nil {
		return err
	}
	if err := fn(tx, who, status); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE support_cases SET updated_at = NOW() WHERE id = $1 AND workspace_id = $2`, id, workspaceID); err != nil {
		return fmt.Errorf("touch support case: %w", err)
	}
	return tx.Commit(ctx)
}

func (r *supportRepository) AddNote(ctx context.Context, workspaceID, userID, id int, body string) error {
	body, ok := cleanSupportText(body, domain.SupportNoteMax, true)
	if !ok {
		return ErrSupportInvalid
	}
	return r.change(ctx, workspaceID, userID, id, false, func(tx pgx.Tx, who supportActor, _ string) error {
		return addSupportEvent(ctx, tx, workspaceID, id, "note", body, who)
	})
}

func (r *supportRepository) Assign(ctx context.Context, workspaceID, userID, id, assigneeID int, due *time.Time) error {
	return r.change(ctx, workspaceID, userID, id, true, func(tx pgx.Tx, who supportActor, status string) error {
		if status == domain.SupportResolved {
			return ErrSupportResolved
		}
		var curAssignee int
		var curDue *time.Time
		if err := tx.QueryRow(ctx, `SELECT COALESCE(assigned_to, 0), due_date FROM support_cases
			WHERE id = $1 AND workspace_id = $2`, id, workspaceID).Scan(&curAssignee, &curDue); err != nil {
			return fmt.Errorf("read support owner: %w", err)
		}
		if assigneeID != curAssignee {
			label := "Nobody"
			var to *int
			if assigneeID > 0 {
				err := tx.QueryRow(ctx, `SELECT `+userNameSQL("u")+` FROM workspace_members m
					JOIN users u ON u.id = m.user_id WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role <> 'accountant'`,
					workspaceID, assigneeID).Scan(&label)
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrSupportInvalid
				}
				if err != nil {
					return fmt.Errorf("read assignee: %w", err)
				}
				to = &assigneeID
			}
			if _, err := tx.Exec(ctx, `UPDATE support_cases SET assigned_to = $3 WHERE id = $1 AND workspace_id = $2`,
				id, workspaceID, to); err != nil {
				return fmt.Errorf("assign support case: %w", err)
			}
			if err := addSupportEvent(ctx, tx, workspaceID, id, "assigned", label, who); err != nil {
				return err
			}
		}
		if !sameSupportDate(curDue, due) {
			label := "No due date"
			if due != nil {
				label = due.Format("Jan 2, 2006")
			}
			if _, err := tx.Exec(ctx, `UPDATE support_cases SET due_date = $3 WHERE id = $1 AND workspace_id = $2`,
				id, workspaceID, due); err != nil {
				return fmt.Errorf("set support due date: %w", err)
			}
			if err := addSupportEvent(ctx, tx, workspaceID, id, "due", label, who); err != nil {
				return err
			}
		}
		return nil
	})
}

func sameSupportDate(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Format("2006-01-02") == b.Format("2006-01-02")
}

func (r *supportRepository) SetWaiting(ctx context.Context, workspaceID, userID, id int, waiting bool) error {
	return r.change(ctx, workspaceID, userID, id, true, func(tx pgx.Tx, who supportActor, status string) error {
		if status == domain.SupportResolved {
			return ErrSupportResolved
		}
		want, kind := domain.SupportOpen, "resumed"
		if waiting {
			want, kind = domain.SupportWaiting, "waiting"
		}
		if status == want {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE support_cases SET status = $3 WHERE id = $1 AND workspace_id = $2`,
			id, workspaceID, want); err != nil {
			return fmt.Errorf("set support status: %w", err)
		}
		return addSupportEvent(ctx, tx, workspaceID, id, kind, "", who)
	})
}

func (r *supportRepository) Resolve(ctx context.Context, workspaceID, userID, id int, resolution string) error {
	resolution, ok := cleanSupportText(resolution, domain.SupportNoteMax, true)
	if !ok {
		return ErrSupportInvalid
	}
	return r.change(ctx, workspaceID, userID, id, true, func(tx pgx.Tx, who supportActor, status string) error {
		if status == domain.SupportResolved {
			return ErrSupportResolved
		}
		// Only the case row changes. Resolving never touches a sale, a
		// payment, the ledger or stock: a refund or credit is its own
		// action with its own confirmation.
		if _, err := tx.Exec(ctx, `UPDATE support_cases SET status = 'resolved', resolution = $3,
			resolved_at = NOW(), resolved_by = $4 WHERE id = $1 AND workspace_id = $2`,
			id, workspaceID, resolution, who.ID); err != nil {
			return fmt.Errorf("resolve support case: %w", err)
		}
		return addSupportEvent(ctx, tx, workspaceID, id, "resolved", resolution, who)
	})
}

func (r *supportRepository) Reopen(ctx context.Context, workspaceID, userID, id int, reason string) error {
	reason, ok := cleanSupportText(reason, domain.SupportNoteMax, false)
	if !ok {
		return ErrSupportInvalid
	}
	return r.change(ctx, workspaceID, userID, id, true, func(tx pgx.Tx, who supportActor, status string) error {
		if status != domain.SupportResolved {
			return ErrSupportNotResolved
		}
		// The resolution text stays, and the "resolved" entry in the
		// history stays; the case just needs work again.
		if _, err := tx.Exec(ctx, `UPDATE support_cases SET status = 'open', resolved_at = NULL, resolved_by = NULL,
			reopened_count = reopened_count + 1, reopened_at = NOW() WHERE id = $1 AND workspace_id = $2`,
			id, workspaceID); err != nil {
			return fmt.Errorf("reopen support case: %w", err)
		}
		return addSupportEvent(ctx, tx, workspaceID, id, "reopened", reason, who)
	})
}
