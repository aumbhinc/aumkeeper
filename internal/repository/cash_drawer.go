package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

var (
	ErrDrawerClosed      = errors.New("the cash drawer is closed for that business day")
	ErrDrawerAlreadyOpen = errors.New("opening cash is already recorded for that business day")
	ErrDrawerNotOpen     = errors.New("open the drawer before recording cash")
	ErrDrawerChanged     = errors.New("drawer totals changed. Review them and enter the counts again")
	ErrDrawerCounts      = errors.New("enter a count for every tender")
	ErrDrawerNote        = errors.New("explain why the drawer is over or short")
	ErrDrawerAmount      = errors.New("enter a valid cash amount and reason")
	ErrDrawerRole        = errors.New("only owners and admins can manage the cash drawer")
)

const maxDrawerCents = 100_000_000_000

// Tender writers take the workspace lock before any order or invoice lock.
func lockDrawerWorkspace(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	var id int
	err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE id = $1 FOR UPDATE`, workspaceID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// shareWorkspace is the lock a write takes before it touches a product. A
// sale locks the workspace first and its products second. History and stock
// rows reference the workspace, so inserting one waits for that sale; a
// write that already holds the product then deadlocks with it, and the
// database fails one of the two (#544, #1430). Writes holding this lock
// don't wait for each other.
func shareWorkspace(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR KEY SHARE`, workspaceID); err != nil {
		return fmt.Errorf("lock workspace: %w", err)
	}
	return nil
}

func checkDrawerDay(ctx context.Context, tx pgx.Tx, workspaceID int, day time.Time) error {
	var closed bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM cash_drawer_days
		WHERE workspace_id = $1 AND business_date = $2 AND closed_at IS NOT NULL)`,
		workspaceID, day.Format(time.DateOnly)).Scan(&closed)
	if err != nil {
		return err
	}
	if closed {
		return ErrDrawerClosed
	}
	return nil
}

type CashDrawerStore struct{ repos *Repositories }

func NewCashDrawerStore(repos *Repositories) *CashDrawerStore {
	return &CashDrawerStore{repos: repos}
}

func (s *CashDrawerStore) Read(ctx context.Context, workspaceID int, day time.Time) (domain.CashDrawer, error) {
	tx, err := s.repos.DB.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return domain.CashDrawer{}, err
	}
	defer tx.Rollback(ctx)
	return readDrawer(ctx, tx, workspaceID, day)
}

func readDrawer(ctx context.Context, tx pgx.Tx, ws int, day time.Time) (domain.CashDrawer, error) {
	d := domain.CashDrawer{Date: day}
	date := day.Format(time.DateOnly)
	var closedAt *time.Time
	var record []byte
	err := tx.QueryRow(ctx, `
		SELECT opening_cents, opened_at, opened_by, closed_at, COALESCE(closed_by, ''), close_record
		FROM cash_drawer_days WHERE workspace_id = $1 AND business_date = $2`, ws, date).
		Scan(&d.OpeningCents, &d.OpenedAt, &d.OpenedBy, &closedAt, &d.ClosedBy, &record)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return d, err
	}
	if closedAt != nil {
		if err := json.Unmarshal(record, &d); err != nil {
			return d, fmt.Errorf("read closed drawer: %w", err)
		}
		return d, nil
	}

	rows, err := tx.Query(ctx, `
		SELECT payment_id, COALESCE(reversal_id, 0), invoice_id, invoice_number, method, cents
		FROM financial_tender_events WHERE workspace_id = $1 AND business_date = $2
		ORDER BY 2, 1`, ws, date)
	if err != nil {
		return d, err
	}
	d.Sources, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DrawerSource, error) {
		var event domain.DrawerSource
		err := row.Scan(&event.PaymentID, &event.ReversalID, &event.InvoiceID, &event.Number, &event.Method, &event.Cents)
		return event, err
	})
	if err != nil {
		return d, err
	}
	rows, err = tx.Query(ctx, `
		SELECT id, kind, cents, reason, recorded_at, recorded_by FROM cash_drawer_movements
		WHERE workspace_id = $1 AND business_date = $2 ORDER BY id`, ws, date)
	if err != nil {
		return d, err
	}
	d.Movements, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.DrawerMovement, error) {
		var move domain.DrawerMovement
		err := row.Scan(&move.ID, &move.Kind, &move.Cents, &move.Reason, &move.RecordedAt, &move.RecordedBy)
		return move, err
	})
	if err != nil {
		return d, err
	}
	for _, m := range d.Movements {
		if m.Kind == "paid_in" {
			d.CashPaidIn += m.Cents
		} else {
			d.CashPaidOut += m.Cents
		}
	}
	totals := map[string]domain.DrawerTender{domain.PayCash: {Method: domain.PayCash}}
	for _, e := range d.Sources {
		t := totals[e.Method]
		t.Method = e.Method
		if e.Cents < 0 {
			t.Refunds -= e.Cents
		} else {
			t.Receipts += e.Cents
		}
		totals[e.Method] = t
	}
	for _, method := range domain.PaymentMethods {
		t := totals[method.Key]
		t.Method = method.Key
		t.Expected = t.Receipts - t.Refunds
		if t.Method == domain.PayCash {
			t.Expected += d.OpeningCents + d.CashPaidIn - d.CashPaidOut
		}
		d.Tenders = append(d.Tenders, t)
	}
	payload, err := json.Marshal(d)
	if err != nil {
		return d, err
	}
	digest := sha256.Sum256(payload)
	d.Review = hex.EncodeToString(digest[:])
	return d, nil
}

// Record serializes drawer changes with payment and reversal writes.
func (s *CashDrawerStore) Record(ctx context.Context, ws, actor int, day time.Time, action domain.DrawerAction) error {
	if day.IsZero() || len(action.Token) == 0 || len(action.Token) > 64 || utf8.RuneCountInString(action.Note) > 500 ||
		action.Cents < 0 || action.Cents > maxDrawerCents {
		return ErrDrawerAmount
	}
	tx, err := s.repos.DB.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockDrawerWorkspace(ctx, tx, ws); err != nil {
		return err
	}
	var email string
	err = tx.QueryRow(ctx, `
		SELECT u.email FROM workspace_members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 AND m.user_id = $2 AND m.role IN ('owner', 'admin')
		FOR SHARE OF m`, ws, actor).Scan(&email)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDrawerRole
	}
	if err != nil {
		return err
	}
	switch action.Kind {
	case "open":
		var fresh bool
		fresh, err = openDrawer(ctx, tx, ws, day, action.Cents, email)
		if err == nil && fresh {
			// Only the request that creates the day posts; a replay of the
			// same open finds the day and posts nothing.
			err = postDrawerFloat(ctx, tx, ws, actor, day, action.Cents)
		}
	case "paid_in", "paid_out":
		err = recordDrawerMovement(ctx, tx, ws, actor, day, action, email)
	case "close":
		err = closeDrawer(ctx, tx, ws, actor, day, action, email)
	default:
		return ErrDrawerAmount
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// openDrawer creates the day's row. fresh is true only for the request
// that inserted it.
func openDrawer(ctx context.Context, tx pgx.Tx, ws int, day time.Time, opening int64, email string) (fresh bool, err error) {
	date := day.Format(time.DateOnly)
	tag, err := tx.Exec(ctx, `
		INSERT INTO cash_drawer_days (workspace_id,business_date,opening_cents,opened_by)
		VALUES ($1,$2,$3,$4) ON CONFLICT (workspace_id,business_date) DO NOTHING`, ws, date, opening, email)
	if err != nil || tag.RowsAffected() != 0 {
		return err == nil, err
	}
	var saved int64
	if err := tx.QueryRow(ctx, `SELECT opening_cents FROM cash_drawer_days WHERE workspace_id = $1 AND business_date = $2`,
		ws, date).Scan(&saved); err != nil {
		return false, err
	}
	if saved != opening {
		return false, ErrDrawerAlreadyOpen
	}
	return false, nil
}

func recordDrawerMovement(ctx context.Context, tx pgx.Tx, ws, actor int, day time.Time, a domain.DrawerAction, email string) error {
	if a.Cents == 0 || strings.TrimSpace(a.Note) == "" {
		return ErrDrawerAmount
	}
	var same bool
	err := tx.QueryRow(ctx, `
		SELECT kind = $4 AND cents = $5 AND reason = $6
		FROM cash_drawer_movements WHERE workspace_id = $1 AND business_date = $2 AND token = $3`,
		ws, day.Format(time.DateOnly), a.Token, a.Kind, a.Cents, a.Note).Scan(&same)
	if err == nil {
		if same {
			return nil
		}
		return ErrDrawerAmount
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err := checkDrawerDay(ctx, tx, ws, day); err != nil {
		return err
	}
	var id int
	err = tx.QueryRow(ctx, `
		INSERT INTO cash_drawer_movements (workspace_id,business_date,token,kind,cents,reason,recorded_by)
		SELECT workspace_id,business_date,$3,$4,$5,$6,$7 FROM cash_drawer_days
		WHERE workspace_id = $1 AND business_date = $2 RETURNING id`,
		ws, day.Format(time.DateOnly), a.Token, a.Kind, a.Cents, a.Note, email).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDrawerNotOpen
	}
	if err != nil {
		return err
	}
	return postDrawerMovement(ctx, tx, ws, actor, day, id, a.Kind, a.Cents)
}

// CheckDrawerCounts validates a count against the current open drawer.
// Record checks it again under the workspace lock before closing the day.
func CheckDrawerCounts(d domain.CashDrawer, a domain.DrawerAction) error {
	if !d.ClosedAt.IsZero() {
		return ErrDrawerClosed
	}
	if d.OpenedAt.IsZero() {
		return ErrDrawerNotOpen
	}
	if a.Review != d.Review {
		return ErrDrawerChanged
	}
	for _, t := range d.Tenders {
		counted, ok := a.Counted[t.Method]
		if (!ok && (t.Method == domain.PayCash || t.Receipts != 0 || t.Refunds != 0)) || counted < -maxDrawerCents || counted > maxDrawerCents ||
			(t.Method == domain.PayCash && counted < 0) {
			return ErrDrawerCounts
		}
	}
	return nil
}

func closeDrawer(ctx context.Context, tx pgx.Tx, ws, actor int, day time.Time, a domain.DrawerAction, email string) error {
	d, err := readDrawer(ctx, tx, ws, day)
	if err != nil {
		return err
	}
	date := day.Format(time.DateOnly)
	if !d.ClosedAt.IsZero() {
		var replay bool
		err := tx.QueryRow(ctx, `
			SELECT close_token = $3 FROM cash_drawer_days WHERE workspace_id = $1 AND business_date = $2`,
			ws, date, a.Token).Scan(&replay)
		if err != nil {
			return err
		}
		if replay {
			return nil
		}
		return ErrDrawerClosed
	}
	if err := CheckDrawerCounts(d, a); err != nil {
		return err
	}
	for i := range d.Tenders {
		t := &d.Tenders[i]
		t.Counted = a.Counted[t.Method]
		if t.Counted != t.Expected && strings.TrimSpace(a.Note) == "" {
			return ErrDrawerNote
		}
	}
	visible := d.Tenders[:0]
	for _, t := range d.Tenders {
		if t.Method == domain.PayCash || t.Receipts != 0 || t.Refunds != 0 || t.Counted != 0 {
			visible = append(visible, t)
		}
	}
	d.Tenders = visible
	d.Note, d.ClosedBy, d.ClosedAt = a.Note, email, time.Now().UTC()
	record, err := json.Marshal(d)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		UPDATE cash_drawer_days SET closed_at = $3, closed_by = $4, close_token = $5, close_record = $6::jsonb
		WHERE workspace_id = $1 AND business_date = $2 AND closed_at IS NULL`,
		ws, date, d.ClosedAt, email, a.Token, record)
	if err != nil {
		return err
	}
	return postDrawerVariance(ctx, tx, ws, actor, d)
}
