package memory

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store keeps memories in Postgres (aum_memories). Every statement is
// scoped by workspace, membership is checked on every call, and a private
// memory is visible only to its person.
type Store struct {
	Pool *pgxpool.Pool
}

// NewStore returns a store on pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

const columns = `id, workspace_id, COALESCE(user_id, 0), kind, content, source, source_ref,
	COALESCE(created_by, 0), status, COALESCE(supersedes, 0), expires_at, created_at, updated_at,
	basis, COALESCE(metric, ''), COALESCE(metric_value, 0)`

func scan(row pgx.Row) (Memory, error) {
	var m Memory
	var kind, source, basis string
	err := row.Scan(&m.ID, &m.WorkspaceID, &m.UserID, &kind, &m.Content, &source, &m.SourceRef,
		&m.CreatedBy, &m.Status, &m.Supersedes, &m.ExpiresAt, &m.CreatedAt, &m.UpdatedAt,
		&basis, &m.Metric, &m.MetricValue)
	if errors.Is(err, pgx.ErrNoRows) {
		return Memory{}, ErrNotFound
	}
	m.Kind, m.Source, m.Basis = Kind(kind), Source(source), Basis(basis)
	return m, err
}

func scanAll(rows pgx.Rows) ([]Memory, error) {
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		m, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// querier is a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// role returns the actor's role in their workspace, or ErrDenied if they
// are not a member. lock holds the membership row so a removal cannot
// commit in the middle of a write.
func role(ctx context.Context, q querier, a Actor, lock bool) (string, error) {
	if a.WorkspaceID <= 0 || a.UserID <= 0 {
		return "", ErrDenied
	}
	sql := `SELECT role FROM workspace_members WHERE workspace_id = $1 AND user_id = $2`
	if lock {
		sql += ` FOR SHARE`
	}
	var r string
	err := q.QueryRow(ctx, sql, a.WorkspaceID, a.UserID).Scan(&r)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrDenied
	}
	return r, err
}

// lockWorkspace serializes memory writes within one workspace for the rest
// of the transaction, so the cap is counted atomically and a correction
// cannot slip in while a memory and its versions are being forgotten.
// Memory writes are rare, so one lock per workspace costs nothing.
func lockWorkspace(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, advisoryKey, int32(workspaceID))
	return err
}

// advisoryKey is the first key of the per-workspace memory lock.
const advisoryKey int32 = 727642

func manager(role string) bool { return role == "owner" || role == "admin" }

// canEdit: a private memory only by its person; a shared one only by an
// owner or admin.
func canEdit(m Memory, a Actor, role string) bool {
	if m.Private() {
		return m.UserID == a.UserID
	}
	return manager(role)
}

// visible is the SQL condition for memories the actor may see ($1
// workspace, $2 user).
const visible = `workspace_id = $1 AND (user_id IS NULL OR user_id = $2)`

// Remember records a memory. A shared memory from a person needs an owner
// or admin; members record private ones. Anything Aum proposes starts as
// 'proposed' and is not retrieved until a person confirms it.
func (s *Store) Remember(ctx context.Context, a Actor, n New, now time.Time) (Memory, error) {
	n, err := n.validate(now)
	if err != nil {
		return Memory{}, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback(ctx)
	r, err := role(ctx, tx, a, true)
	if err != nil {
		return Memory{}, err
	}
	if !n.Private && n.Source == SourcePerson && !manager(r) {
		return Memory{}, ErrDenied
	}
	if err := lockWorkspace(ctx, tx, a.WorkspaceID); err != nil {
		return Memory{}, err
	}
	var count, proposals int
	if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE status = 'proposed' AND created_by = $2)
		FROM aum_memories WHERE workspace_id = $1 AND status <> 'superseded'`,
		a.WorkspaceID, a.UserID).Scan(&count, &proposals); err != nil {
		return Memory{}, err
	}
	if count >= MaxPerWorkspace {
		return Memory{}, ErrFull
	}
	// One person's unreviewed suggestions cannot fill the business's
	// memory and lock out its owners.
	if n.Source == SourceAum && proposals >= MaxProposalsPerPerson {
		return Memory{}, ErrFull
	}
	status := StatusActive
	if n.Source == SourceAum {
		status = StatusProposed
	}
	owner := 0
	if n.Private {
		owner = a.UserID
	}
	m, err := scan(tx.QueryRow(ctx, `INSERT INTO aum_memories
		(workspace_id, user_id, kind, content, source, source_ref, created_by, status, expires_at, created_at, updated_at,
		 basis, metric, metric_value)
		VALUES ($1, NULLIF($2, 0), $3, $4, $5, $6, $7, $8, $9, $10, $10, $11, NULLIF($12, ''), NULLIF($13::bigint, 0))
		RETURNING `+columns,
		a.WorkspaceID, owner, string(n.Kind), n.Content, string(n.Source), n.SourceRef, a.UserID, status, n.ExpiresAt, now,
		string(n.Basis), n.Metric, n.MetricValue))
	if err != nil {
		return Memory{}, err
	}
	return m, tx.Commit(ctx)
}

// Get returns one memory the actor can see, or ErrNotFound (also for
// another workspace's or another person's private memory).
func (s *Store) Get(ctx context.Context, a Actor, id int64) (Memory, error) {
	if _, err := role(ctx, s.Pool, a, false); err != nil {
		return Memory{}, err
	}
	return scan(s.Pool.QueryRow(ctx, `SELECT `+columns+` FROM aum_memories WHERE `+visible+` AND id = $3`,
		a.WorkspaceID, a.UserID, id))
}

// List returns the memories the actor can review: active and proposed,
// newest first, expired ones included until they are purged.
func (s *Store) List(ctx context.Context, a Actor) ([]Memory, error) {
	if _, err := role(ctx, s.Pool, a, false); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+columns+` FROM aum_memories
		WHERE `+visible+` AND status IN ('active', 'proposed')
		ORDER BY created_at DESC, id DESC LIMIT $3`, a.WorkspaceID, a.UserID, MaxPerWorkspace)
	if err != nil {
		return nil, err
	}
	return scanAll(rows)
}

// Retrieve returns what Aum may use for the actor now: active, unexpired
// memories the actor can see, newest first, at most limit (DefaultRetrieve
// if limit <= 0, never more than MaxRetrieve).
func (s *Store) Retrieve(ctx context.Context, a Actor, limit int, now time.Time) ([]Memory, error) {
	if limit <= 0 {
		limit = DefaultRetrieve
	}
	if limit > MaxRetrieve {
		limit = MaxRetrieve
	}
	if _, err := role(ctx, s.Pool, a, false); err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT `+columns+` FROM aum_memories
		WHERE `+visible+` AND status = 'active' AND (expires_at IS NULL OR expires_at > $3)
		ORDER BY created_at DESC, id DESC LIMIT $4`, a.WorkspaceID, a.UserID, now, limit)
	if err != nil {
		return nil, err
	}
	return scanAll(rows)
}

// History returns the memory and the versions it corrected, newest first.
func (s *Store) History(ctx context.Context, a Actor, id int64) ([]Memory, error) {
	m, err := s.Get(ctx, a, id)
	if err != nil {
		return nil, err
	}
	out := []Memory{m}
	for m.Supersedes != 0 && len(out) < 100 {
		m, err = scan(s.Pool.QueryRow(ctx, `SELECT `+columns+` FROM aum_memories WHERE `+visible+` AND id = $3`,
			a.WorkspaceID, a.UserID, m.Supersedes))
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// lockEditable loads a memory for update and checks the actor may change it.
func lockEditable(ctx context.Context, tx pgx.Tx, a Actor, id int64) (Memory, error) {
	r, err := role(ctx, tx, a, true)
	if err != nil {
		return Memory{}, err
	}
	if err := lockWorkspace(ctx, tx, a.WorkspaceID); err != nil {
		return Memory{}, err
	}
	m, err := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM aum_memories WHERE `+visible+` AND id = $3 FOR UPDATE`,
		a.WorkspaceID, a.UserID, id))
	if err != nil {
		return Memory{}, err
	}
	if !canEdit(m, a, r) {
		return Memory{}, ErrDenied
	}
	return m, nil
}

// Confirm makes a proposed memory active. Confirming an active memory does
// nothing.
func (s *Store) Confirm(ctx context.Context, a Actor, id int64, now time.Time) (Memory, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback(ctx)
	m, err := lockEditable(ctx, tx, a, id)
	if err != nil {
		return Memory{}, err
	}
	switch m.Status {
	case StatusActive:
		return m, nil
	case StatusSuperseded:
		return Memory{}, fmt.Errorf("%w: memory was corrected", ErrInvalid)
	}
	m, err = scan(tx.QueryRow(ctx, `UPDATE aum_memories SET status = 'active', updated_at = $3
		WHERE workspace_id = $1 AND id = $2 RETURNING `+columns, a.WorkspaceID, id, now))
	if err != nil {
		return Memory{}, err
	}
	return m, tx.Commit(ctx)
}

// Correct replaces a memory's text and keeps everything else.
func (s *Store) Correct(ctx context.Context, a Actor, id int64, content string, now time.Time) (Memory, error) {
	return s.Revise(ctx, a, id, Revision{Content: content}, now)
}

// Revision is what a person changes on a memory. Content is required; an
// empty Basis or a zero MetricValue keeps the old one's.
type Revision struct {
	Content     string
	Basis       Basis
	MetricValue int64
}

// Revise replaces a memory's text, and optionally its basis and its
// objective number. The old version is kept as 'superseded' for
// provenance; the new one is active, recorded by a person and keeps the
// old one's kind, scope, metric name and expiry.
func (s *Store) Revise(ctx context.Context, a Actor, id int64, rev Revision, now time.Time) (Memory, error) {
	content, err := cleanContent(rev.Content)
	if err != nil {
		return Memory{}, err
	}
	if rev.Basis != "" && !validBasis(rev.Basis) {
		return Memory{}, fmt.Errorf("%w: unknown basis %q", ErrInvalid, rev.Basis)
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Memory{}, err
	}
	defer tx.Rollback(ctx)
	old, err := lockEditable(ctx, tx, a, id)
	if err != nil {
		return Memory{}, err
	}
	if old.Status == StatusSuperseded {
		return Memory{}, fmt.Errorf("%w: memory was already corrected", ErrInvalid)
	}
	basis, value := old.Basis, old.MetricValue
	if rev.Basis != "" {
		basis = rev.Basis
	}
	if rev.MetricValue != 0 {
		value = rev.MetricValue
	}
	if err := validMetric(old.Kind, old.Metric, value); err != nil {
		return Memory{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE aum_memories SET status = 'superseded', updated_at = $3
		WHERE workspace_id = $1 AND id = $2`, a.WorkspaceID, id, now); err != nil {
		return Memory{}, err
	}
	m, err := scan(tx.QueryRow(ctx, `INSERT INTO aum_memories
		(workspace_id, user_id, kind, content, source, source_ref, created_by, status, supersedes, expires_at, created_at, updated_at,
		 basis, metric, metric_value)
		VALUES ($1, NULLIF($2, 0), $3, $4, 'person', $5, $6, 'active', $7, $8, $9, $9, $10, NULLIF($11, ''), NULLIF($12::bigint, 0))
		RETURNING `+columns,
		a.WorkspaceID, old.UserID, string(old.Kind), content, old.SourceRef, a.UserID, id, old.ExpiresAt, now,
		string(basis), old.Metric, value))
	if err != nil {
		return Memory{}, err
	}
	return m, tx.Commit(ctx)
}

// Forget deletes a memory and every version of it, earlier or later. It returns how
// many rows were deleted.
func (s *Store) Forget(ctx context.Context, a Actor, id int64) (int64, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if _, err := lockEditable(ctx, tx, a, id); err != nil {
		return 0, err
	}
	// The whole chain goes, whichever version was named: earlier versions
	// (supersedes) and later corrections (rows that supersede one in the
	// chain). UNION drops repeats, so the walk ends.
	tag, err := tx.Exec(ctx, `WITH RECURSIVE chain(id, supersedes) AS (
			SELECT id, supersedes FROM aum_memories WHERE workspace_id = $1 AND id = $2
			UNION
			SELECT m.id, m.supersedes FROM aum_memories m JOIN chain c ON m.id = c.supersedes OR m.supersedes = c.id
			WHERE m.workspace_id = $1
		) DELETE FROM aum_memories WHERE workspace_id = $1 AND id IN (SELECT id FROM chain)`, a.WorkspaceID, id)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), tx.Commit(ctx)
}

// ForgetPerson deletes every private memory of one person in the actor's
// workspace: a person may erase their own, an owner may erase anyone's.
func (s *Store) ForgetPerson(ctx context.Context, a Actor, userID int) (int64, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	r, err := role(ctx, tx, a, true)
	if err != nil {
		return 0, err
	}
	if userID != a.UserID && r != "owner" {
		return 0, ErrDenied
	}
	if err := lockWorkspace(ctx, tx, a.WorkspaceID); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `DELETE FROM aum_memories WHERE workspace_id = $1 AND user_id = $2`, a.WorkspaceID, userID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), tx.Commit(ctx)
}

// Objective returns the newest active, unexpired objective shared with the
// business that carries the metric, or ok false. Private objectives are
// never used for the business's own figures.
func (s *Store) Objective(ctx context.Context, a Actor, metric string, now time.Time) (m Memory, ok bool, err error) {
	if _, err := role(ctx, s.Pool, a, false); err != nil {
		return Memory{}, false, err
	}
	m, err = scan(s.Pool.QueryRow(ctx, `SELECT `+columns+` FROM aum_memories
		WHERE workspace_id = $1 AND user_id IS NULL AND kind = 'objective' AND metric = $2
		  AND status = 'active' AND (expires_at IS NULL OR expires_at > $3)
		ORDER BY created_at DESC, id DESC LIMIT 1`, a.WorkspaceID, metric, now))
	if errors.Is(err, ErrNotFound) {
		return Memory{}, false, nil
	}
	return m, err == nil, err
}

// PurgeExpired deletes memories whose expiry has passed, in every
// workspace. It is the retention job; it reads no content.
func (s *Store) PurgeExpired(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `DELETE FROM aum_memories WHERE expires_at IS NOT NULL AND expires_at <= $1`, now)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// retentionGrace keeps an expired memory one more day before deleting it for
// good. The last day to keep ends at midnight UTC, which is still that day's
// afternoon or evening in the Americas.
const retentionGrace = 24 * time.Hour

// RunRetention purges expired memories now and then every interval, until
// ctx ends (#1517).
func (s *Store) RunRetention(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if n, err := s.PurgeExpired(ctx, time.Now().Add(-retentionGrace)); err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("aum memories: retention purge: %v", err)
		} else if n > 0 {
			log.Printf("aum memories: purged %d past their last day", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
