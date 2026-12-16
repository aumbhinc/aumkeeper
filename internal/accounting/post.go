package accounting

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// DB starts a transaction. A *pgxpool.Pool starts a new one; a pgx.Tx
// starts a savepoint, so a caller can post a journal inside the same
// transaction as the business event it records (#575): both commit or
// neither does.
type DB interface {
	Begin(context.Context) (pgx.Tx, error)
}

// Line is one side of one account in a journal, in cents. Exactly one of
// DebitCents and CreditCents is positive.
type Line struct {
	AccountID   int64
	DebitCents  int64
	CreditCents int64
}

// Journal is a balanced entry for one business event.
type Journal struct {
	WorkspaceID int64
	// Date is the posting date; only its calendar day counts.
	Date time.Time
	// SourceKey identifies the business event ("pos-sale:42"). One event
	// posts at most one journal per workspace.
	SourceKey   string
	Description string
	Lines       []Line
	// PostedBy is the user who approved the event, or 0 for the system.
	PostedBy int64
	// Reverses is the posted journal, in the same workspace, that this
	// one reverses (fully or in part), or 0.
	Reverses int64
}

// Errors Post returns. Wrapped errors keep these for errors.Is.
var (
	ErrInvalidJournal = errors.New("accounting: invalid journal")
	ErrUnbalanced     = errors.New("accounting: unbalanced journal")
	ErrAccount        = errors.New("accounting: account missing, archived or in another workspace")
	ErrReverses       = errors.New("accounting: reversed journal missing, unposted or in another workspace")
	// ErrReplayConflict means the event was already posted with different
	// entries. The original stands; nothing is changed.
	ErrReplayConflict = errors.New("accounting: event already posted with different entries")
)

// Limits on a journal.
const (
	maxLines     = 1000
	maxSourceKey = 200
	minYear      = 2000
	maxYear      = 9999
)

// Validate checks the journal on its own: header, one-sided positive
// lines, debits equal credits, and both totals within int64 so no report
// can overflow summing it.
func (j Journal) Validate() error {
	key := strings.TrimSpace(j.SourceKey)
	switch {
	case j.WorkspaceID <= 0:
		return fmt.Errorf("%w: no workspace", ErrInvalidJournal)
	case j.Date.IsZero() || j.Date.Year() < minYear || j.Date.Year() > maxYear:
		return fmt.Errorf("%w: posting date %s", ErrInvalidJournal, j.Date.Format(time.DateOnly))
	case key == "" || key != j.SourceKey || len(key) > maxSourceKey:
		return fmt.Errorf("%w: source key %q", ErrInvalidJournal, j.SourceKey)
	case len(j.Lines) < 2 || len(j.Lines) > maxLines:
		return fmt.Errorf("%w: %d lines", ErrInvalidJournal, len(j.Lines))
	case j.PostedBy < 0 || j.Reverses < 0:
		return fmt.Errorf("%w: actor or reversal reference", ErrInvalidJournal)
	}
	var debit, credit big.Int
	for i, l := range j.Lines {
		if l.AccountID <= 0 || !((l.DebitCents > 0 && l.CreditCents == 0) || (l.CreditCents > 0 && l.DebitCents == 0)) {
			return fmt.Errorf("%w: line %d needs an account and one positive side", ErrInvalidJournal, i+1)
		}
		debit.Add(&debit, big.NewInt(l.DebitCents))
		credit.Add(&credit, big.NewInt(l.CreditCents))
	}
	if !debit.IsInt64() || !credit.IsInt64() {
		return fmt.Errorf("%w: totals too large", ErrInvalidJournal)
	}
	if debit.Cmp(&credit) != 0 {
		return fmt.Errorf("%w: debits %s, credits %s", ErrUnbalanced, debit.String(), credit.String())
	}
	return nil
}

// fingerprint is what makes two postings of one event the same: the day,
// the reversal reference and the lines in any order. The description and
// the approving user are not part of it, so two people approving the same
// event at once still post it once.
func (j Journal) fingerprint() string {
	lines := make([]string, len(j.Lines))
	for i, l := range j.Lines {
		lines[i] = fmt.Sprintf("%d:%d:%d", l.AccountID, l.DebitCents, l.CreditCents)
	}
	slices.Sort(lines)
	return j.Date.Format(time.DateOnly) + "|" + fmt.Sprint(j.Reverses) + "|" + strings.Join(lines, ",")
}

// SeedCatalog adds missing accounts without overwriting tenant customization.
func SeedCatalog(ctx context.Context, db DB, workspaceID int64) error {
	if workspaceID <= 0 {
		return errors.New("invalid workspace")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, a := range StarterCatalog() {
		_, err = tx.Exec(ctx, `INSERT INTO accounting_accounts (workspace_id,code,name,account_group,normal_side) VALUES ($1,$2,$3,$4,$5) ON CONFLICT (workspace_id,code) DO NOTHING`, workspaceID, a.Code, a.Name, a.Group, a.NormalSide)
		if err != nil {
			return fmt.Errorf("seed account %s: %w", a.Code, err)
		}
	}
	return tx.Commit(ctx)
}

// Posted is the outcome of PostEntry.
type Posted struct {
	JournalID int64
	// Replayed is true when the event was already posted with the same
	// entries; nothing new was written.
	Replayed bool
}

// Post creates a balanced journal and returns its ID. See PostEntry.
func Post(ctx context.Context, db DB, j Journal) (int64, error) {
	p, err := PostEntry(ctx, db, j)
	return p.JournalID, err
}

// PostEntry atomically creates a balanced journal for one business event.
// Every account must be an active account of j.WorkspaceID. If the event
// (workspace, source key) was already posted, the same entries return the
// original journal with Replayed set, and different entries return
// ErrReplayConflict; either way nothing is written. Concurrent posts of
// one event wait for each other and commit once.
//
// A journal dated on or before the business's closed-through date is
// refused with a *PeriodClosedError (ErrPeriodClosed) and nothing is
// written; replays of events posted earlier are never refused.
//
// Callers authorize the workspace, the user and the event before calling.
// Pass the business transaction as db to post atomically with it.
func PostEntry(ctx context.Context, db DB, j Journal) (Posted, error) {
	if err := j.Validate(); err != nil {
		return Posted{}, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return Posted{}, err
	}
	defer tx.Rollback(ctx)

	if j.Reverses > 0 {
		var posted bool
		err := tx.QueryRow(ctx, `SELECT posted FROM accounting_journals WHERE workspace_id = $1 AND id = $2`,
			j.WorkspaceID, j.Reverses).Scan(&posted)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !posted) {
			return Posted{}, ErrReverses
		}
		if err != nil {
			return Posted{}, err
		}
	}

	day := time.Date(j.Date.Year(), j.Date.Month(), j.Date.Day(), 0, 0, 0, 0, time.UTC)
	var id int64
	err = tx.QueryRow(ctx, `INSERT INTO accounting_journals
		(workspace_id, entry_date, source_key, description, posted_by, reverses_journal_id)
		VALUES ($1, $2, $3, $4, NULLIF($5, 0), NULLIF($6, 0))
		ON CONFLICT (workspace_id, source_key) DO NOTHING RETURNING id`,
		j.WorkspaceID, day, j.SourceKey, j.Description, j.PostedBy, j.Reverses).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return replay(ctx, tx, j)
	}
	if err != nil {
		return Posted{}, fmt.Errorf("create journal: %w", err)
	}
	// A new journal in a closed period is refused (#587); the rollback
	// removes the header just written. A replay returned above, untouched.
	if err = checkPeriod(ctx, tx, j.WorkspaceID, day); err != nil {
		return Posted{}, err
	}
	for i, l := range j.Lines {
		tag, err := tx.Exec(ctx, `INSERT INTO accounting_lines (workspace_id, journal_id, account_id, debit_cents, credit_cents)
			SELECT $1, $2, id, $4, $5 FROM accounting_accounts WHERE workspace_id = $1 AND id = $3 AND active`,
			j.WorkspaceID, id, l.AccountID, l.DebitCents, l.CreditCents)
		if err != nil {
			return Posted{}, err
		}
		if tag.RowsAffected() != 1 {
			return Posted{}, fmt.Errorf("%w: line %d, account %d", ErrAccount, i+1, l.AccountID)
		}
	}
	// The database checks the balance again when the journal is posted.
	if _, err = tx.Exec(ctx, `UPDATE accounting_journals SET posted = true WHERE workspace_id = $1 AND id = $2`, j.WorkspaceID, id); err != nil {
		return Posted{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Posted{}, err
	}
	return Posted{JournalID: id}, nil
}

// replay compares j with the journal already posted for its event.
func replay(ctx context.Context, tx pgx.Tx, j Journal) (Posted, error) {
	var stored Journal
	var id int64
	var posted bool
	err := tx.QueryRow(ctx, `SELECT id, posted, entry_date, COALESCE(reverses_journal_id, 0) FROM accounting_journals
		WHERE workspace_id = $1 AND source_key = $2`, j.WorkspaceID, j.SourceKey).Scan(&id, &posted, &stored.Date, &stored.Reverses)
	if err != nil {
		return Posted{}, fmt.Errorf("read posted journal: %w", err)
	}
	if !posted {
		return Posted{}, fmt.Errorf("%w: journal %d for %q is not posted", ErrReplayConflict, id, j.SourceKey)
	}
	rows, err := tx.Query(ctx, `SELECT account_id, debit_cents, credit_cents FROM accounting_lines
		WHERE workspace_id = $1 AND journal_id = $2`, j.WorkspaceID, id)
	if err != nil {
		return Posted{}, err
	}
	stored.Lines, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Line, error) {
		var l Line
		err := r.Scan(&l.AccountID, &l.DebitCents, &l.CreditCents)
		return l, err
	})
	if err != nil {
		return Posted{}, err
	}
	if stored.fingerprint() != j.fingerprint() {
		return Posted{}, fmt.Errorf("%w: %q is journal %d", ErrReplayConflict, j.SourceKey, id)
	}
	return Posted{JournalID: id, Replayed: true}, nil
}
