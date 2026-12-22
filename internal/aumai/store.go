package aumai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/success"
)

// Beginner is a pool or a transaction.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Querier reads.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// SyncResult counts what one run did.
type SyncResult struct {
	Opened      int     // new incidents
	Seen        int     // incidents still present
	Cleared     int     // verified resolved: the records no longer show it
	Held        int     // still present, but the founder closed it as an exception
	Checkpoints []int64 // critical incidents that got a checkpoint
}

// Sync records the findings at now. Incidents for businesses in scope whose
// problem is no longer found are resolved as verified cleared. scope is the
// workspaces that were examined; incidents of other workspaces are left as
// they are, so a truncated load never clears anything by mistake.
func Sync(ctx context.Context, db Beginner, findings []Finding, scope []int64, now time.Time) (SyncResult, error) {
	var res SyncResult
	tx, err := db.Begin(ctx)
	if err != nil {
		return res, fmt.Errorf("aum ai sync: %w", err)
	}
	defer tx.Rollback(ctx)

	for _, f := range findings {
		r := RuleFor(f.Code)
		ev, err := json.Marshal(f.Evidence)
		if err != nil {
			return res, fmt.Errorf("aum ai sync: %w", err)
		}
		// A problem the founder closed as an exception stays closed while it
		// persists: the run only notes that it is still there. The exception
		// is lifted once a run no longer finds the problem, so a later return
		// is a true recurrence.
		held, err := tx.Exec(ctx, `
			UPDATE aum_incidents SET last_seen_at = $3, evidence = $4
			WHERE workspace_id = $1 AND code = $2 AND exception_held`,
			f.WorkspaceID, string(f.Code), now, ev)
		if err != nil {
			return res, fmt.Errorf("aum ai sync: held: %w", err)
		}
		if held.RowsAffected() > 0 {
			res.Held++
			continue
		}
		var inserted bool
		if err := tx.QueryRow(ctx, `
			INSERT INTO aum_incidents (workspace_id, code, severity, owner_kind, evidence, detected_at, last_seen_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)
			ON CONFLICT (workspace_id, code) WHERE status <> 'resolved'
			DO UPDATE SET last_seen_at = EXCLUDED.last_seen_at, evidence = EXCLUDED.evidence,
			              severity = EXCLUDED.severity, owner_kind = EXCLUDED.owner_kind
			RETURNING (xmax = 0)`,
			f.WorkspaceID, string(f.Code), string(r.Severity), string(r.Owner), ev, now).Scan(&inserted); err != nil {
			return res, fmt.Errorf("aum ai sync: record: %w", err)
		}
		if inserted {
			res.Opened++
		} else {
			res.Seen++
		}
	}

	tag, err := tx.Exec(ctx, `
		UPDATE aum_incidents
		SET status = 'resolved', resolved_at = $1, resolution = 'verified_cleared'
		WHERE status <> 'resolved' AND last_seen_at < $1::timestamptz AND workspace_id = ANY($2::bigint[])`, now, scope)
	if err != nil {
		return res, fmt.Errorf("aum ai sync: clear: %w", err)
	}
	res.Cleared = int(tag.RowsAffected())

	// Lift exceptions whose problem this run examined and no longer found.
	if _, err := tx.Exec(ctx, `
		UPDATE aum_incidents SET exception_held = false
		WHERE exception_held AND last_seen_at < $1::timestamptz AND workspace_id = ANY($2::bigint[])`, now, scope); err != nil {
		return res, fmt.Errorf("aum ai sync: lift exceptions: %w", err)
	}

	rows, err := tx.Query(ctx, `
		UPDATE aum_incidents
		SET checkpoints = checkpoints + 1, last_checkpoint_at = $1::timestamptz
		WHERE status <> 'resolved' AND severity = 'critical'
		  -- Only incidents this run examined and found again: a business left
		  -- out of the scan is unknown, not confirmed still active.
		  AND workspace_id = ANY($2::bigint[]) AND last_seen_at = $1::timestamptz
		  AND (last_checkpoint_at IS NULL OR last_checkpoint_at <= $1::timestamptz -
		       CASE WHEN $1::timestamptz - detected_at < interval '1 hour'
		            THEN interval '2 minutes' ELSE interval '15 minutes' END)
		RETURNING id`, now, scope)
	if err != nil {
		return res, fmt.Errorf("aum ai sync: checkpoints: %w", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return res, fmt.Errorf("aum ai sync: checkpoints: %w", err)
		}
		res.Checkpoints = append(res.Checkpoints, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("aum ai sync: checkpoints: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return res, fmt.Errorf("aum ai sync: %w", err)
	}
	return res, nil
}

// Incident is one stored incident.
type Incident struct {
	ID             int64
	WorkspaceID    int64
	Business       string // the business name, for the founder's page only
	Code           Code
	Severity       Severity
	Owner          Owner
	Evidence       map[string]int
	Status         string
	DetectedAt     time.Time
	LastSeenAt     time.Time
	Checkpoints    int
	LastCheckpoint *time.Time
	AcknowledgedAt *time.Time
	ResolvedAt     *time.Time
	Resolution     string
	IssueURL       string
}

// Rule is the incident's rule.
func (i Incident) Rule() Rule { return RuleFor(i.Code) }

// Draft is the incident's sanitized issue draft.
func (i Incident) Draft() IssueDraft { return Draft(i.WorkspaceID, i.Code, i.Evidence, i.DetectedAt) }

// Metrics measure detection and resolution.
type Metrics struct {
	Open        int
	Critical    int
	Resolved7d  int
	MeanResolve time.Duration // over incidents verified cleared in 7 days
	Recurred7d  int           // incidents opened in 7 days for a problem that was resolved before
	LastRun     *time.Time
}

// Inbox is the founder's Action Required inbox.
type Inbox struct {
	Action   []Incident // founder decisions and critical incidents, open or acknowledged
	Others   []Incident // other unresolved incidents (engineering, owner)
	Resolved []Incident // resolved in the last 24 hours, with how
	Metrics  Metrics
}

const incidentCols = `i.id, i.workspace_id, COALESCE(w.name, ''), i.code, i.severity, i.owner_kind, i.evidence,
	i.status, i.detected_at, i.last_seen_at, i.checkpoints, i.last_checkpoint_at, i.acknowledged_at,
	i.resolved_at, COALESCE(i.resolution, ''), COALESCE(i.issue_url, '')`

func scanIncidents(rows pgx.Rows) ([]Incident, error) {
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		var i Incident
		var code, sev, owner string
		var ev []byte
		if err := rows.Scan(&i.ID, &i.WorkspaceID, &i.Business, &code, &sev, &owner, &ev,
			&i.Status, &i.DetectedAt, &i.LastSeenAt, &i.Checkpoints, &i.LastCheckpoint, &i.AcknowledgedAt,
			&i.ResolvedAt, &i.Resolution, &i.IssueURL); err != nil {
			return nil, err
		}
		i.Code, i.Severity, i.Owner = Code(code), Severity(sev), Owner(owner)
		if err := json.Unmarshal(ev, &i.Evidence); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// LoadInbox reads the inbox at now.
func LoadInbox(ctx context.Context, db Querier, now time.Time) (Inbox, error) {
	var in Inbox
	rows, err := db.Query(ctx, `SELECT `+incidentCols+`
		FROM aum_incidents i LEFT JOIN workspaces w ON w.id = i.workspace_id
		WHERE i.status <> 'resolved'
		   OR i.resolved_at >= $1::timestamptz - interval '24 hours'
		ORDER BY i.status = 'resolved', -- unresolved first, so resolved ones never crowd out an action
		         CASE i.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 ELSE 2 END,
		         i.detected_at, i.id
		LIMIT 500`, now)
	if err != nil {
		return in, fmt.Errorf("aum ai inbox: %w", err)
	}
	all, err := scanIncidents(rows)
	if err != nil {
		return in, fmt.Errorf("aum ai inbox: %w", err)
	}
	for _, i := range all {
		switch {
		case i.Status == "resolved":
			in.Resolved = append(in.Resolved, i)
		case i.Owner == Founder || i.Severity == Critical:
			in.Action = append(in.Action, i)
		default:
			in.Others = append(in.Others, i)
		}
	}

	var meanSeconds *float64
	if err := db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE status <> 'resolved'),
		       count(*) FILTER (WHERE status <> 'resolved' AND severity = 'critical'),
		       count(*) FILTER (WHERE resolved_at >= $1::timestamptz - interval '7 days'),
		       (avg(EXTRACT(EPOCH FROM resolved_at - detected_at))
		           FILTER (WHERE resolution = 'verified_cleared' AND resolved_at >= $1::timestamptz - interval '7 days'))::float8,
		       count(*) FILTER (WHERE detected_at >= $1::timestamptz - interval '7 days' AND EXISTS (
		           SELECT 1 FROM aum_incidents p WHERE p.workspace_id = aum_incidents.workspace_id
		              AND p.code = aum_incidents.code AND p.id <> aum_incidents.id
		              AND p.resolved_at IS NOT NULL AND p.resolved_at <= aum_incidents.detected_at)),
		       max(last_seen_at)
		FROM aum_incidents`, now).Scan(&in.Metrics.Open, &in.Metrics.Critical, &in.Metrics.Resolved7d,
		&meanSeconds, &in.Metrics.Recurred7d, &in.Metrics.LastRun); err != nil {
		return in, fmt.Errorf("aum ai metrics: %w", err)
	}
	if meanSeconds != nil {
		in.Metrics.MeanResolve = time.Duration(*meanSeconds * float64(time.Second))
	}
	return in, nil
}

// ErrNoChange is returned when an action does not apply to the incident's
// current status (already acknowledged, already resolved, unknown id).
var ErrNoChange = errors.New("aum ai: incident is not in a state for that action")

// Act applies a founder action: "acknowledge" (open → acknowledged) or
// "close" (unresolved → resolved as a founder exception, held while the
// problem persists so the next run does not reopen it). Neither approves
// or changes anything outside the incident.
func Act(ctx context.Context, db Beginner, id int64, action string, userID int64, now time.Time) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var sql string
	switch action {
	case "acknowledge":
		sql = `UPDATE aum_incidents SET status = 'acknowledged', acknowledged_at = $2, acknowledged_by = $3
		       WHERE id = $1 AND status = 'open'`
	case "close":
		sql = `UPDATE aum_incidents SET status = 'resolved', resolved_at = $2, resolution = 'founder_closed', exception_held = true,
		       acknowledged_at = COALESCE(acknowledged_at, $2), acknowledged_by = COALESCE(acknowledged_by, $3)
		       WHERE id = $1 AND status <> 'resolved'`
	default:
		return ErrNoChange
	}
	var by *int64
	if userID > 0 {
		by = &userID
	}
	tag, err := tx.Exec(ctx, sql, id, now, by)
	if err != nil {
		return fmt.Errorf("aum ai act: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrNoChange
	}
	return tx.Commit(ctx)
}

// lockID keeps one Aum AI run active across all app machines.
const lockID = 727201

// Worker runs detection on a timer.
type Worker struct {
	DB  *pgxpool.Pool
	Now func() time.Time
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// RunOnce does one detection run, unless another machine holds the lock.
func (w *Worker) RunOnce(ctx context.Context) (SyncResult, error) {
	var res SyncResult
	conn, err := w.DB.Acquire(ctx)
	if err != nil {
		return res, fmt.Errorf("aum ai: %w", err)
	}
	defer conn.Release()
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, lockID).Scan(&got); err != nil {
		return res, fmt.Errorf("aum ai lock: %w", err)
	}
	if !got {
		return res, nil
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID)

	now := w.now()
	// Every business, not just the newest page: a business left out would
	// never be checked (review of #1203).
	list, err := success.LoadAll(ctx, w.DB, now)
	if err != nil {
		return res, err
	}
	scope := make([]int64, 0, len(list))
	for _, c := range list {
		scope = append(scope, c.WorkspaceID)
	}
	res, err = Sync(ctx, w.DB, Detect(list), scope, now)
	if err != nil {
		return res, err
	}
	if res.Opened > 0 || res.Cleared > 0 {
		log.Printf("aum ai: opened=%d cleared=%d still_open=%d", res.Opened, res.Cleared, res.Seen)
	}
	for _, id := range res.Checkpoints {
		// Sanitized: incident id only. Details are on /admin/success.
		log.Printf("🚨 aum ai checkpoint: critical incident %d still active", id)
	}
	return res, nil
}

// Run calls RunOnce after first, then every interval, until ctx ends. The
// interval must be at most a minute to keep two-minute checkpoints.
func (w *Worker) Run(ctx context.Context, first, interval time.Duration) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(ctx, 50*time.Second)
		if _, err := w.RunOnce(runCtx); err != nil {
			log.Printf("❌ aum ai: %v", err)
		}
		cancel()
		timer.Reset(interval)
	}
}

// FromEnv builds the worker, or nil when AUM_AI_DISABLED is "true".
func FromEnv(db *pgxpool.Pool) *Worker {
	if os.Getenv("AUM_AI_DISABLED") == "true" {
		log.Println("aum ai is switched off (AUM_AI_DISABLED=true)")
		return nil
	}
	return &Worker{DB: db}
}
