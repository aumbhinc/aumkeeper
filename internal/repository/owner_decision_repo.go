package repository

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// OwnerDecisionRepository stores recommendations and their terminal decisions.
type OwnerDecisionRepository struct {
	repos *Repositories
}

func NewOwnerDecisionRepository(r *Repositories) *OwnerDecisionRepository {
	return &OwnerDecisionRepository{repos: r}
}

var ErrStaleOwnerDecision = errors.New("recommendation is no longer current")

// identifyByRecords makes a recommendation that only counts things ("1
// products are out of stock") depend on which things they are. Otherwise an
// answer about one product would silence another that runs out while the
// count stays the same.
func identifyByRecords(ctx context.Context, tx db, ws int, today time.Time, ds []domain.OwnerDecision) ([]domain.OwnerDecision, error) {
	records := map[string]string{
		"inventory": `SELECT COALESCE(string_agg(id::text, ',' ORDER BY id), '') FROM products
			WHERE workspace_id = $1 AND $2::date IS NOT NULL AND status = 'active' AND track_stock
			  AND (stock_quantity <= 0 OR (reorder_level > 0 AND stock_quantity <= reorder_level))`,
		"workforce-tasks": `SELECT COALESCE(string_agg(id::text, ',' ORDER BY id), '') FROM tasks
			WHERE workspace_id = $1 AND status IN ('todo', 'in_progress') AND due_date < $2::date`,
		"receivables": `SELECT COALESCE(string_agg(id::text, ',' ORDER BY id), '') FROM invoices
			WHERE workspace_id = $1 AND status = 'unpaid' AND due_date < $2::date`,
	}
	for i := range ds {
		query, ok := records[ds[i].Kind]
		if !ok {
			continue
		}
		var ids string
		if err := tx.QueryRow(ctx, query, ws, today.Format("2006-01-02")).Scan(&ids); err != nil {
			return nil, fmt.Errorf("records behind %s: %w", ds[i].Kind, err)
		}
		digest := sha256.Sum256([]byte(ds[i].Summary + "\n" + ids))
		ds[i].ID = fmt.Sprintf("%s-%s-%x", ds[i].Kind, today.Format("2006-01-02"), digest[:12])
	}
	return ds, nil
}

// ownerDecisionQuietHours is how long the same facts stay unasked after the
// owner approves ("I'll handle it") or rejects them. A shift open 12+ hours is
// a payroll risk, and its ID only knows how many, so tomorrow's "1 shift"
// may be a different one: it goes quiet for a day, everything else for a week.
func ownerDecisionQuietHours(kind string) int {
	if kind == "workforce-shifts" {
		return 24
	}
	return 7 * 24
}

// recentlyDecided reports whether this workspace's owner decided the same kind
// and summary digest (the end of the ID) within the quiet period. The period
// runs from the decision, so it holds across midnight; decided_at and the
// cutoff both come from the database clock.
func recentlyDecided(ctx context.Context, tx pgx.Tx, ws int, d domain.OwnerDecision) (bool, error) {
	digest := d.ID[strings.LastIndexByte(d.ID, '-'):]
	var decided bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM owner_decision_audit a
			JOIN owner_decisions o ON o.workspace_id = a.workspace_id AND o.id = a.decision_id
			WHERE a.workspace_id = $1 AND o.kind = $2 AND right(o.id, length($3)) = $3
			  AND a.decided_at > transaction_timestamp() - make_interval(hours => $4)
		)
	`, ws, d.Kind, digest, ownerDecisionQuietHours(d.Kind)).Scan(&decided)
	return decided, err
}

// Refresh publishes and expires recommendations in the same transaction as
// the source snapshot. A failed read leaves the last successful snapshot intact.
func (r *OwnerDecisionRepository) Refresh(ctx context.Context, ws int) error {
	return r.serializable(ctx, func(tx pgx.Tx) error {
		recommendations, expires, err := readOwnerRecommendations(ctx, tx, ws)
		if err != nil {
			return err
		}
		active := make([]string, 0, len(recommendations))
		for _, d := range recommendations {
			quiet, err := recentlyDecided(ctx, tx, ws, d)
			if err != nil {
				return err
			}
			if quiet {
				// Left out of active, so a pending copy of it expires below.
				continue
			}
			active = append(active, d.ID)
			if _, err := tx.Exec(ctx, `
				INSERT INTO owner_decisions (workspace_id, id, kind, summary, expires_at)
				VALUES ($1, $2, $3, $4, $5)
				ON CONFLICT (workspace_id, id) DO UPDATE SET expires_at = EXCLUDED.expires_at
				WHERE owner_decisions.status = 'pending'
				  AND owner_decisions.expires_at IS DISTINCT FROM EXCLUDED.expires_at
			`, ws, d.ID, d.Kind, d.Summary, expires); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `
			UPDATE owner_decisions SET expires_at = NOW()
			WHERE workspace_id = $1 AND status = 'pending'
			  AND (expires_at IS NULL OR expires_at > NOW()) AND NOT (id = ANY($2::text[]))
		`, ws, active)
		return err
	})
}

func (r *OwnerDecisionRepository) serializable(ctx context.Context, f func(pgx.Tx) error) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		err = pgx.BeginTxFunc(ctx, r.repos.DB, pgx.TxOptions{IsoLevel: pgx.Serializable}, f)
		var state interface{ SQLState() string }
		if !errors.As(err, &state) || state.SQLState() != "40001" || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// Decide requires actor and workspace IDs from authenticated server context.
// Membership and decision rows are locked until the audit and state commit.
func (r *OwnerDecisionRepository) Decide(ctx context.Context, ws, actor int, id, status, reason string) error {
	return r.serializable(ctx, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `
			SELECT role FROM workspace_members
			WHERE workspace_id = $1 AND user_id = $2 FOR UPDATE
		`, ws, actor).Scan(&role); err != nil {
			return err
		}
		var d domain.OwnerDecision
		if err := tx.QueryRow(ctx, `
			SELECT workspace_id, id, kind, summary, status FROM owner_decisions
			WHERE workspace_id = $1 AND id = $2 AND (expires_at IS NULL OR expires_at > clock_timestamp()) FOR UPDATE
		`, ws, id).Scan(&d.WorkspaceID, &d.ID, &d.Kind, &d.Summary, &d.Status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrStaleOwnerDecision
			}
			return err
		}
		next, audit, err := d.Decide(ws, actor, role == "owner", status, reason, time.Now())
		if err != nil {
			return err
		}
		if status == "approved" {
			recommendations, expires, err := readOwnerRecommendations(ctx, tx, ws)
			if err != nil {
				return err
			}
			if !time.Now().Before(expires) || !slices.ContainsFunc(recommendations, func(current domain.OwnerDecision) bool {
				return current.ID == d.ID && current.Summary == d.Summary
			}) {
				return ErrStaleOwnerDecision
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE owner_decisions SET status = $3 WHERE workspace_id = $1 AND id = $2
		`, ws, id, next.Status); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO owner_decision_audit
			(workspace_id, decision_id, actor_id, from_status, to_status, reason, decided_at)
			VALUES ($1, $2, $3, $4, $5, $6, clock_timestamp())
		`, audit.WorkspaceID, audit.DecisionID, audit.ActorID, audit.From, audit.To, audit.Reason); err != nil {
			return err
		}
		return nil
	})
}

type OwnerDecisionRow struct {
	domain.OwnerDecision
	ActorID   int
	Reason    string
	DecidedAt *time.Time
}

// List returns only decisions in a workspace where the actor is an owner.
func (r *OwnerDecisionRepository) List(ctx context.Context, ws, actor int) ([]OwnerDecisionRow, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT d.workspace_id, d.id, d.kind, d.summary, d.status,
		       COALESCE(a.actor_id, 0), COALESCE(a.reason, ''), a.decided_at
		FROM owner_decisions d
		JOIN workspace_members m ON m.workspace_id = d.workspace_id
		    AND m.user_id = $2 AND m.role = 'owner'
		LEFT JOIN owner_decision_audit a ON a.workspace_id = d.workspace_id AND a.decision_id = d.id
		WHERE d.workspace_id = $1 AND (d.status <> 'pending' OR d.expires_at IS NULL OR d.expires_at > NOW())
		ORDER BY (d.status = 'pending') DESC,
		         CASE WHEN d.status = 'pending' THEN CASE d.kind
		           WHEN 'workforce-shifts' THEN 1 WHEN 'receivables' THEN 2 WHEN 'inventory' THEN 3
		           WHEN 'workforce-tasks' THEN 4 WHEN 'gross-loss' THEN 5 WHEN 'cost-coverage' THEN 6 END END,
		         a.decided_at DESC NULLS LAST, d.id
		LIMIT 100
	`, ws, actor)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OwnerDecisionRow
	for rows.Next() {
		var d OwnerDecisionRow
		if err := rows.Scan(&d.WorkspaceID, &d.ID, &d.Kind, &d.Summary, &d.Status, &d.ActorID, &d.Reason, &d.DecidedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// WorkspaceIDs enumerates workspaces for the trusted background worker.
func (r *OwnerDecisionRepository) WorkspaceIDs(ctx context.Context) ([]int, error) {
	rows, err := r.repos.DB.Query(ctx, "SELECT id FROM workspaces ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
