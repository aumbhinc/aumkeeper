package repository

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/routines"

	"github.com/jackc/pgx/v5"
)

// RoutineRepository stores routines and their rounds (#1405). Every
// method that takes a workspace sees only that workspace's rows.
type RoutineRepository struct{ repos *Repositories }

func NewRoutineRepository(r *Repositories) *RoutineRepository { return &RoutineRepository{repos: r} }

// Settings returns the business's shift times and kitchen hours.
func (r *RoutineRepository) Settings(ctx context.Context, ws int) (routines.Settings, error) {
	var s routines.Settings
	var from, to *int
	err := r.repos.DB.QueryRow(ctx, `SELECT shift_starts, kitchen_from, kitchen_to FROM routine_settings WHERE workspace_id = $1`, ws).
		Scan(&s.ShiftStarts, &from, &to)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("routine settings: %w", err)
	}
	if from != nil && to != nil {
		s.Kitchen = &routines.Window{From: *from, To: *to}
	}
	return s, nil
}

// SaveSettings replaces them. Every running routine starts again from now,
// so new shift times never make rounds for hours already past.
func (r *RoutineRepository) SaveSettings(ctx context.Context, ws int, s routines.Settings, now time.Time) error {
	var from, to any
	if s.Kitchen != nil {
		from, to = s.Kitchen.From, s.Kitchen.To
	}
	starts := s.ShiftStarts
	if starts == nil {
		starts = []int{}
	}
	return pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			INSERT INTO routine_settings (workspace_id, shift_starts, kitchen_from, kitchen_to) VALUES ($1, $2, $3, $4)
			ON CONFLICT (workspace_id) DO UPDATE SET shift_starts = EXCLUDED.shift_starts,
			    kitchen_from = EXCLUDED.kitchen_from, kitchen_to = EXCLUDED.kitchen_to, updated_at = NOW()`,
			ws, starts, from, to); err != nil {
			return fmt.Errorf("save routine settings: %w", err)
		}
		_, err := tx.Exec(ctx, `UPDATE routines SET made_until = $2 WHERE workspace_id = $1 AND status = 'active'`, ws, now)
		return err
	})
}

// CookUntil returns the kitchen closing time until which the owner confirmed
// that a cook stays, or -1.
func (r *RoutineRepository) CookUntil(ctx context.Context, ws int) (int, error) {
	until := -1
	err := r.repos.DB.QueryRow(ctx, `SELECT COALESCE(cook_until, -1) FROM routine_settings WHERE workspace_id = $1`, ws).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return until, err
}

// SaveCookUntil keeps it; -1 takes it back.
func (r *RoutineRepository) SaveCookUntil(ctx context.Context, ws, until int) error {
	_, err := r.repos.DB.Exec(ctx, `UPDATE routine_settings SET cook_until = NULLIF($2::int, -1), updated_at = NOW() WHERE workspace_id = $1`, ws, until)
	return err
}

// ManagersEmailed is how many owners and admins get task emails, which
// carry the ones about emergencies.
func (r *RoutineRepository) ManagersEmailed(ctx context.Context, ws int) (int, error) {
	n := 0
	err := r.repos.DB.QueryRow(ctx, `
		SELECT count(*) FROM workspace_members m JOIN users u ON u.id = m.user_id
		LEFT JOIN digest_prefs p ON p.workspace_id = m.workspace_id AND p.user_id = m.user_id
		WHERE m.workspace_id = $1 AND m.role IN ('owner', 'admin') AND trim(u.email) <> '' AND COALESCE(p.tasks, true)`, ws).Scan(&n)
	return n, err
}

// Site returns where the business is and what it has.
func (r *RoutineRepository) Site(ctx context.Context, ws int) (routines.Site, error) {
	var s routines.Site
	err := r.repos.DB.QueryRow(ctx, `SELECT jurisdictions, features FROM routine_settings WHERE workspace_id = $1`, ws).Scan(&s.Jurisdictions, &s.Has)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	return s, err
}

// SaveSite keeps it. What is already staged or running does not change.
func (r *RoutineRepository) SaveSite(ctx context.Context, ws int, s routines.Site) error {
	_, err := r.repos.DB.Exec(ctx, `
		INSERT INTO routine_settings (workspace_id, jurisdictions, features) VALUES ($1, $2, $3)
		ON CONFLICT (workspace_id) DO UPDATE SET jurisdictions = EXCLUDED.jurisdictions, features = EXCLUDED.features, updated_at = NOW()`,
		ws, append([]string{}, s.Jurisdictions...), append([]string{}, s.Has...))
	return err
}

// ClaimSummary takes the right to send day's summary, once per business.
func (r *RoutineRepository) ClaimSummary(ctx context.Context, ws int, day time.Time) (bool, error) {
	tag, err := r.repos.DB.Exec(ctx, `
		INSERT INTO routine_settings (workspace_id, last_summary_on) VALUES ($1, $2::date)
		ON CONFLICT (workspace_id) DO UPDATE SET last_summary_on = EXCLUDED.last_summary_on
		WHERE routine_settings.last_summary_on IS NULL OR routine_settings.last_summary_on < EXCLUDED.last_summary_on`, ws, day.Format(time.DateOnly))
	return err == nil && tag.RowsAffected() == 1, err
}

// Package returns the key of the set the business prepared last, or "", and
// the site it was prepared for.
func (r *RoutineRepository) Package(ctx context.Context, ws int) (string, routines.Site, error) {
	var key string
	var site routines.Site
	var raw []byte
	err := r.repos.DB.QueryRow(ctx, `SELECT package, prepared FROM routine_settings WHERE workspace_id = $1`, ws).Scan(&key, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", site, nil
	}
	if err == nil && raw != nil {
		err = json.Unmarshal(raw, &site)
	}
	return key, site, err
}

// SavePackage remembers them.
func (r *RoutineRepository) SavePackage(ctx context.Context, ws int, key string, site routines.Site) error {
	raw, err := json.Marshal(site)
	if err != nil {
		return err
	}
	_, err = r.repos.DB.Exec(ctx, `
		INSERT INTO routine_settings (workspace_id, package, prepared) VALUES ($1, $2, $3)
		ON CONFLICT (workspace_id) DO UPDATE SET package = EXCLUDED.package, prepared = EXCLUDED.prepared`, ws, key, raw)
	return err
}

// Stage adds templates as drafts and says how many were new. One the
// business already has keeps its timing, steps and state; only why it
// exists and what it takes follow the library.
func (r *RoutineRepository) Stage(ctx context.Context, ws, userID int, list []routines.Template) (int, error) {
	added := 0
	err := pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		for _, t := range list {
			steps, proof, err := encode(t)
			if err != nil {
				return err
			}
			var isNew bool
			err = tx.QueryRow(ctx, `
				INSERT INTO routines (workspace_id, key, title, category, department, role, location, priority, cadence,
				    due_minutes, steps, proof, approval, source, confirm, starts_paused, created_by, basis, minutes, away, people, qualified)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22)
				ON CONFLICT (workspace_id, key) WHERE status <> 'removed' DO UPDATE SET
				    basis = CASE WHEN `+weaker+` THEN routines.basis ELSE EXCLUDED.basis END,
				    source = CASE WHEN `+weaker+` THEN routines.source ELSE EXCLUDED.source END,
				    confirm = CASE WHEN `+weaker+` THEN routines.confirm ELSE EXCLUDED.confirm END,
				    minutes = EXCLUDED.minutes, away = EXCLUDED.away, people = EXCLUDED.people, qualified = EXCLUDED.qualified
				RETURNING xmax = 0`,
				ws, t.Key, t.Title, t.Category, t.Department, t.Role, t.Location, t.Priority, t.Cadence,
				int(t.Due().Minutes()), steps, proof, t.Approval, t.Source, t.Confirm, t.Off, nullIfZero(userID),
				cmp.Or(t.Basis, routines.BasisAdvice), t.Minutes, t.Away, max(t.People, 1), t.Qualified).Scan(&isNew)
			if err != nil {
				return fmt.Errorf("stage %s: %w", t.Key, err)
			}
			if isNew {
				added++
			}
		}
		return nil
	})
	return added, err
}

// weaker keeps a routine's reason when a set prepared for another place
// gives it a lesser one.
const weaker = `array_position(ARRAY['advice','standard','safety','law'], EXCLUDED.basis) < array_position(ARRAY['advice','standard','safety','law'], routines.basis)`

func encode(t routines.Template) (steps, proof []byte, err error) {
	if steps, err = json.Marshal(t.Steps); err != nil {
		return nil, nil, err
	}
	p := t.Proof
	if p == nil {
		p = []routines.Proof{}
	}
	proof, err = json.Marshal(p)
	return steps, proof, err
}

const routineColumns = `r.id, r.workspace_id, r.key, r.title, r.category, r.department, r.role, COALESCE(r.staff_id, 0),
	COALESCE(trim(s.first_name || ' ' || s.last_name), ''), r.location, r.priority, r.cadence, r.due_minutes, r.steps, r.proof,
	r.approval, r.source, r.confirm, r.status, r.starts_paused, COALESCE(r.made_until, 'epoch'),
	r.basis, r.minutes, r.away, r.people, r.qualified`

func scanRoutine(row pgx.Row) (domain.Routine, error) {
	var x domain.Routine
	var steps, proof []byte
	if err := row.Scan(&x.ID, &x.WorkspaceID, &x.Key, &x.Title, &x.Category, &x.Department, &x.Role, &x.StaffID, &x.StaffName,
		&x.Location, &x.Priority, &x.Cadence, &x.DueMinutes, &steps, &proof, &x.Approval, &x.Source, &x.Confirm,
		&x.Status, &x.StartsPaused, &x.MadeUntil, &x.Basis, &x.Minutes, &x.Away, &x.People, &x.Qualified); err != nil {
		return x, err
	}
	if err := json.Unmarshal(steps, &x.Steps); err != nil {
		return x, err
	}
	return x, json.Unmarshal(proof, &x.Proof)
}

// List returns every routine that is not removed.
func (r *RoutineRepository) List(ctx context.Context, ws int) ([]domain.Routine, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+routineColumns+` FROM routines r LEFT JOIN staff s ON s.id = r.staff_id
		WHERE r.workspace_id = $1 AND r.status <> 'removed' ORDER BY r.id`, ws)
	if err != nil {
		return nil, fmt.Errorf("list routines: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Routine, error) { return scanRoutine(row) })
}

// Get returns one routine; ErrNotFound if it is removed or not theirs.
func (r *RoutineRepository) Get(ctx context.Context, ws, id int) (domain.Routine, error) {
	x, err := scanRoutine(r.repos.DB.QueryRow(ctx, `
		SELECT `+routineColumns+` FROM routines r LEFT JOIN staff s ON s.id = r.staff_id
		WHERE r.workspace_id = $1 AND r.id = $2 AND r.status <> 'removed'`, ws, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// Update saves an owner's changes. New timing starts from now.
func (r *RoutineRepository) Update(ctx context.Context, x domain.Routine, now time.Time) error {
	steps, proof, err := encode(x.Template)
	if err != nil {
		return err
	}
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE routines SET title = $3, role = $4, staff_id = $5, location = $6, priority = $7, due_minutes = $9,
		    steps = $10, proof = $11, approval = $12, updated_at = NOW(),
		    made_until = CASE WHEN cadence <> $8 AND made_until IS NOT NULL THEN $13 ELSE made_until END,
		    cadence = $8
		WHERE workspace_id = $1 AND id = $2 AND status <> 'removed'
		  AND ($5::bigint IS NULL OR EXISTS (SELECT 1 FROM staff WHERE id = $5 AND workspace_id = $1 AND status = 'active'))`,
		x.WorkspaceID, x.ID, x.Title, x.Role, nullIfZero(x.StaffID), x.Location, x.Priority, x.Cadence, x.DueMinutes,
		steps, proof, x.Approval, now)
	if err != nil {
		return fmt.Errorf("update routine: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// draftPrint is a fingerprint of the drafts up to $2, as they read.
const draftPrint = `SELECT COALESCE(md5(string_agg(md5(concat_ws('|', id, title, role, staff_id, location, priority, cadence, due_minutes, steps, proof, approval, starts_paused)), '' ORDER BY id)), '')
	FROM routines WHERE workspace_id = $1 AND status = 'draft' AND id <= $2`

// DraftPrint returns that fingerprint, for the page an owner approves from.
func (r *RoutineRepository) DraftPrint(ctx context.Context, ws, upTo int) (string, error) {
	var p string
	err := r.repos.DB.QueryRow(ctx, draftPrint, ws, upTo).Scan(&p)
	return p, err
}

// ErrDraftsChanged means a draft was edited after the owner read it.
var ErrDraftsChanged = errors.New("the drafts changed")

// Approve turns every draft on, or to paused when it was offered that way.
// Only the ones up to upTo, the last the owner was shown, are turned on,
// and only if they still read as seen, their DraftPrint, says.
func (r *RoutineRepository) Approve(ctx context.Context, ws, userID, upTo int, seen string, now time.Time) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		// AumKeeper staff may be preparing this business under support
		// access (#1683). Wait until they are done (WithSupportRoutines
		// holds this row), then refuse if answers they estimated are still
		// unconfirmed: the owner was shown the page before they changed.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM workspaces WHERE id = $1 FOR NO KEY UPDATE`, ws); err != nil {
			return err
		}
		var estimated bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routine_settings WHERE workspace_id = $1 AND estimated_at IS NOT NULL)`, ws).Scan(&estimated); err != nil {
			return err
		}
		if estimated {
			return ErrEstimatesUnconfirmed
		}
		if _, err := tx.Exec(ctx, `SELECT 1 FROM routines WHERE workspace_id = $1 AND status = 'draft' FOR UPDATE`, ws); err != nil {
			return err
		}
		var current string
		if err := tx.QueryRow(ctx, draftPrint, ws, upTo).Scan(&current); err != nil {
			return err
		}
		if current != seen && current != "" {
			return ErrDraftsChanged
		}
		tag, err := tx.Exec(ctx, `
			UPDATE routines SET status = CASE WHEN starts_paused THEN 'paused' ELSE 'active' END,
			    approved_by = $2, approved_at = $3, made_until = $3, updated_at = NOW()
			WHERE workspace_id = $1 AND status = 'draft' AND id <= $4`, ws, nullIfZero(userID), now, upTo)
		n = int(tag.RowsAffected())
		return err
	})
	if errors.Is(err, ErrDraftsChanged) || errors.Is(err, ErrEstimatesUnconfirmed) {
		return 0, err
	}
	if err != nil {
		return 0, fmt.Errorf("approve routines: %w", err)
	}
	return n, nil
}

// DiscardDrafts deletes what was staged and never approved.
func (r *RoutineRepository) DiscardDrafts(ctx context.Context, ws int) error {
	_, err := r.repos.DB.Exec(ctx, `DELETE FROM routines WHERE workspace_id = $1 AND status = 'draft'`, ws)
	return err
}

// SetStatus pauses, resumes or removes a routine. A draft can only be
// removed or kept off: running it takes Approve. Resuming starts from now.
// Pausing or removing calls off rounds that are not due yet and marks late
// ones missed. What a person reported, or work sent back to be redone,
// stays open: it still needs someone.
func (r *RoutineRepository) SetStatus(ctx context.Context, ws, id int, status string, now time.Time) error {
	return pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE routines SET status = $3, made_until = $4, updated_at = NOW()
			WHERE workspace_id = $1 AND id = $2 AND status <> 'removed'
			  AND ($3 = 'removed' OR approved_at IS NOT NULL)`, ws, id, status, now)
		if err != nil {
			return fmt.Errorf("set routine status: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if status == domain.RoutineActive {
			return nil
		}
		// Not done and not missed: the owner called it off.
		if _, err = tx.Exec(ctx, `
			DELETE FROM routine_rounds WHERE workspace_id = $1 AND routine_id = $2 AND status = 'open'
			  AND report = '' AND checked_at IS NULL AND due_at > $3`, ws, id, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			UPDATE routine_rounds SET status = 'missed' WHERE workspace_id = $1 AND routine_id = $2 AND status = 'open'
			  AND report = '' AND checked_at IS NULL`, ws, id)
		return err
	})
}

// RoutineBusiness is a workspace with routines running.
type RoutineBusiness struct {
	ID       int
	Name     string
	TimeZone string
	// SummaryOn is the last day a summary was sent, or zero.
	SummaryOn time.Time
}

// Businesses lists workspaces with a running routine.
func (r *RoutineRepository) Businesses(ctx context.Context) ([]RoutineBusiness, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT w.id, w.name, w.time_zone, COALESCE(rs.last_summary_on, 'epoch')::timestamptz
		FROM workspaces w LEFT JOIN routine_settings rs ON rs.workspace_id = w.id
		WHERE EXISTS (SELECT 1 FROM routines r WHERE r.workspace_id = w.id AND r.status = 'active') ORDER BY w.id`)
	if err != nil {
		return nil, fmt.Errorf("routine businesses: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[RoutineBusiness])
}

// PassOver records that a round came and went unseen, for example while
// the app was down. Nothing is made up for it.
func (r *RoutineRepository) PassOver(ctx context.Context, routineID int, at time.Time) error {
	_, err := r.repos.DB.Exec(ctx, `UPDATE routines SET made_until = $2 WHERE id = $1 AND status = 'active' AND made_until < $2`, routineID, at)
	return err
}

// Make creates the round of x that came due at at and marks that
// routine's older open rounds missed. It returns false, and changes
// nothing, when another machine already made it, or the routine was
// paused, edited or moved on since x was read.
func (r *RoutineRepository) Make(ctx context.Context, x domain.Routine, at time.Time) (bool, error) {
	made := false
	err := pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE routines SET made_until = $2
			WHERE id = $1 AND status = 'active' AND cadence = $3 AND made_until = $4 AND made_until < $2`,
			x.ID, at, x.Cadence, x.MadeUntil)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err = insertRound(ctx, tx, x.WorkspaceID, x.ID, at, ""); err != nil {
			return err
		}
		made = true
		_, err = tx.Exec(ctx, `UPDATE routine_rounds SET status = 'missed' WHERE routine_id = $1 AND status = 'open' AND checked_at IS NULL AND occurs_at < $2`, x.ID, at)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("make round: %w", err)
	}
	return made, nil
}

func insertRound(ctx context.Context, tx pgx.Tx, ws, routineID int, at time.Time, report string) (int, error) {
	var id int
	err := tx.QueryRow(ctx, `
		INSERT INTO routine_rounds (workspace_id, routine_id, occurs_at, due_at, title, category, department, role, staff_id,
		    location, priority, steps, proof, approval, report, basis, qualified)
		SELECT workspace_id, id, $3::timestamptz, $3::timestamptz + make_interval(mins => due_minutes), title, category, department, role, staff_id,
		    location, priority, steps, proof, approval, $4, basis, qualified
		FROM routines WHERE workspace_id = $1 AND id = $2
		ON CONFLICT (routine_id, occurs_at) DO UPDATE SET routine_id = EXCLUDED.routine_id
		RETURNING id`, ws, routineID, at, report).Scan(&id)
	return id, err
}

// Report starts the running routines that wait for event. joined says that
// it repeats an earlier report, whose first round is returned instead. The
// token finds a form sent twice, but Back brings the same form back for
// something else, so only the same kind in the same words is a repeat.
// fresh says that they meant another report than their earlier ones, so only
// the same form sent again joins one. ErrNotFound when no running routine
// waits for it. fix, if set, opens a repair with it.
func (r *RoutineRepository) Report(ctx context.Context, ws int, userID, staffID int, event, report, token string, fresh bool, at time.Time, fix *Finish) (ids []int, joined bool, err error) {
	err = pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO routine_reports (workspace_id, token, created_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, ws, token, at)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			// The same tap twice, while the first is still being dealt with.
			// Ten minutes later it is a new emergency, from a page left open.
			// Lock first and look after, to see what the other tap just saved.
			if _, err := tx.Exec(ctx, `SELECT 1 FROM routine_reports WHERE workspace_id = $1 AND token = $2 FOR UPDATE`, ws, token); err != nil {
				return err
			}
			var id int
			err := tx.QueryRow(ctx, `
				SELECT d.id FROM routine_rounds d JOIN routines e ON e.id = d.routine_id
				WHERE d.workspace_id = $1 AND e.cadence = 'on ' || $2::text AND d.report = $3 AND d.status = 'open'
				  AND d.occurs_at > $4::timestamptz - interval '10 minutes' AND (d.reported_by = $5 OR d.reported_by_staff = $6)
				  AND (NOT $7 OR d.occurs_at >= (SELECT created_at FROM routine_reports WHERE workspace_id = $1 AND token = $8))
				ORDER BY d.occurs_at DESC, d.id LIMIT 1`, ws, event, report, at, nullIfZero(userID), nullIfZero(staffID), fresh, token).Scan(&id)
			if err == nil {
				ids, joined = []int{id}, true
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT id FROM routines WHERE workspace_id = $1 AND status = 'active' AND cadence = 'on ' || $2::text ORDER BY id FOR UPDATE`, ws, event)
		if err != nil {
			return err
		}
		routineIDs, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return err
		}
		if len(routineIDs) == 0 {
			return ErrNotFound
		}
		if !fresh && slices.Contains(routines.Emergencies, event) {
			first, err := join(ctx, tx, ws, userID, staffID, routineIDs, report, at)
			if err != nil {
				return fmt.Errorf("join report: %w", err)
			}
			if first != 0 {
				ids, joined = []int{first}, true
				_, err := tx.Exec(ctx, `UPDATE routine_reports SET round_id = $3 WHERE workspace_id = $1 AND token = $2`, ws, token, first)
				return err
			}
		}
		// Two reports in the same instant are still two. The routines are
		// locked, so a free moment stays free.
		for taken := true; taken; {
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routine_rounds WHERE routine_id = ANY($1) AND occurs_at = $2)`, routineIDs, at).Scan(&taken); err != nil {
				return err
			}
			if taken {
				at = at.Add(time.Microsecond)
			}
		}
		for _, id := range routineIDs {
			round, err := insertRound(ctx, tx, ws, id, at, report)
			if err != nil {
				return err
			}
			ids = append(ids, round)
		}
		if _, err := tx.Exec(ctx, `UPDATE routine_rounds SET reported_by = $3, reported_by_staff = $4 WHERE workspace_id = $1 AND id = ANY($2)`, ws, ids, nullIfZero(userID), nullIfZero(staffID)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE routine_reports SET round_id = $3 WHERE workspace_id = $1 AND token = $2`, ws, token, ids[0]); err != nil {
			return err
		}
		if fix != nil {
			return repair(ctx, tx, ws, ids[0], routineIDs[0], *fix)
		}
		return nil
	})
	return ids, joined, err
}

// OneTap is what a report says when an emergency button was tapped.
const OneTap = "Reported with one tap. Details to follow."

// join finds the same emergency, reported by the same person in the last ten
// minutes and still open, for example before they loaded the page again. It
// returns 0 when there is none, or when both reports say different things in
// their own words: that is a second emergency.
func join(ctx context.Context, tx pgx.Tx, ws, userID, staffID int, routineIDs []int, report string, at time.Time) (int, error) {
	var id int
	var said string
	var when time.Time
	err := tx.QueryRow(ctx, `
		SELECT id, report, occurs_at FROM routine_rounds
		WHERE workspace_id = $1 AND routine_id = $2 AND status = 'open' AND occurs_at > $3::timestamptz - interval '10 minutes'
		  AND (reported_by = $4 OR reported_by_staff = $5) AND ($6 = $7 OR report IN ($6, $7))
		ORDER BY occurs_at DESC, id DESC LIMIT 1`, ws, routineIDs[0], at, nullIfZero(userID), nullIfZero(staffID), report, OneTap).Scan(&id, &said, &when)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err == nil && said == OneTap && report != OneTap { // now they say what happened
		_, err = tx.Exec(ctx, `
			UPDATE routine_rounds SET report = $4 WHERE workspace_id = $1 AND routine_id = ANY($2) AND occurs_at = $3 AND report = $5`,
			ws, routineIDs, when, report, OneTap)
	}
	return id, err
}

const roundColumns = `d.id, d.workspace_id, d.routine_id, d.occurs_at, d.due_at, d.title, d.category, d.department, d.role,
	COALESCE(d.staff_id, 0), COALESCE(trim(s.first_name || ' ' || s.last_name), ''), d.location, d.priority, d.steps, d.proof,
	d.approval, d.report, d.status, d.readings, d.out_of_range, d.note, COALESCE(d.done_by_staff, 0), COALESCE(d.done_by_user, 0), d.done_by_name, d.done_at,
	d.checked_by_name, d.check_note, COALESCE(d.task_id, 0), EXISTS (SELECT 1 FROM routine_photos p WHERE p.round_id = d.id),
	d.basis, d.qualified, COALESCE(d.reported_by, 0), COALESCE(d.reported_by_staff, 0),
	COALESCE((SELECT substr(e.cadence, 4) FROM routines e WHERE e.id = d.routine_id AND e.cadence LIKE 'on %'), '')`

const roundFrom = ` FROM routine_rounds d LEFT JOIN staff s ON s.id = d.staff_id `

func scanRound(row pgx.Row) (domain.Round, error) {
	var x domain.Round
	var steps, proof, readings []byte
	if err := row.Scan(&x.ID, &x.WorkspaceID, &x.RoutineID, &x.OccursAt, &x.DueAt, &x.Title, &x.Category, &x.Department, &x.Role,
		&x.StaffID, &x.StaffName, &x.Location, &x.Priority, &steps, &proof, &x.Approval, &x.Report, &x.Status, &readings,
		&x.OutOfRange, &x.Note, &x.DoneByStaff, &x.DoneByUser, &x.DoneByName, &x.DoneAt, &x.CheckedByName, &x.CheckNote, &x.TaskID, &x.HasPhoto, &x.Basis, &x.Qualified, &x.ReportedBy, &x.ReportedByStaff, &x.Event); err != nil {
		return x, err
	}
	return x, errors.Join(json.Unmarshal(steps, &x.Steps), json.Unmarshal(proof, &x.Proof), json.Unmarshal(readings, &x.Readings))
}

func collectRounds(rows pgx.Rows, err error) ([]domain.Round, error) {
	if err != nil {
		return nil, fmt.Errorf("list rounds: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Round, error) { return scanRound(row) })
}

// Open lists rounds still to do, most urgent first.
func (r *RoutineRepository) Open(ctx context.Context, ws int) ([]domain.Round, error) {
	return collectRounds(r.repos.DB.Query(ctx, `SELECT `+roundColumns+roundFrom+`
		WHERE d.workspace_id = $1 AND d.status = 'open'
		ORDER BY d.due_at, array_position(ARRAY['critical','high','medium','low'], d.priority), d.id`, ws))
}

// Waiting lists rounds an owner or admin has to check.
func (r *RoutineRepository) Waiting(ctx context.Context, ws int) ([]domain.Round, error) {
	return collectRounds(r.repos.DB.Query(ctx, `SELECT `+roundColumns+roundFrom+`
		WHERE d.workspace_id = $1 AND d.status = 'submitted' ORDER BY d.done_at, d.id LIMIT 100`, ws))
}

// Between lists rounds that came due in [from, to), oldest first.
func (r *RoutineRepository) Between(ctx context.Context, ws int, from, to time.Time) ([]domain.Round, error) {
	return collectRounds(r.repos.DB.Query(ctx, `SELECT `+roundColumns+roundFrom+`
		WHERE d.workspace_id = $1 AND d.occurs_at >= $2 AND d.occurs_at < $3 ORDER BY d.occurs_at, d.id`, ws, from, to))
}

// DueOrDone lists rounds that fell due, or were done, in [from, to).
func (r *RoutineRepository) DueOrDone(ctx context.Context, ws int, from, to time.Time) ([]domain.Round, error) {
	return collectRounds(r.repos.DB.Query(ctx, `SELECT `+roundColumns+roundFrom+`
		WHERE d.workspace_id = $1 AND (d.due_at >= $2 AND d.due_at < $3 OR d.done_at >= $2 AND d.done_at < $3) ORDER BY d.due_at, d.id`, ws, from, to))
}

// Round returns one round; ErrNotFound if it is not theirs.
func (r *RoutineRepository) Round(ctx context.Context, ws, id int) (domain.Round, error) {
	x, err := scanRound(r.repos.DB.QueryRow(ctx, `SELECT `+roundColumns+roundFrom+` WHERE d.workspace_id = $1 AND d.id = $2`, ws, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return x, ErrNotFound
	}
	return x, err
}

// Photo returns a round's photo; ErrNotFound if it has none.
func (r *RoutineRepository) Photo(ctx context.Context, ws, id int) (contentType string, data []byte, at time.Time, err error) {
	err = r.repos.DB.QueryRow(ctx, `SELECT content_type, data, created_at FROM routine_photos WHERE workspace_id = $1 AND round_id = $2`, ws, id).
		Scan(&contentType, &data, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return contentType, data, at, err
}

// Finish is what a person recorded for a round.
type Finish struct {
	Readings        []domain.Reading
	OutOfRange      bool
	Note            string
	PhotoType       string
	Photo           []byte
	StaffID, UserID int
	Name            string
	At              time.Time
	// Repair, if set, becomes a new task, or a comment on SameAs when that
	// is an open repair of the same routine.
	Repair *domain.Task
	SameAs int
}

// Done records a finished round. A missed one is accepted while it is
// less than an hour past due, so work done on time but sent late is not
// lost; it stays marked late. ErrAlreadyDone when it is already finished.
func (r *RoutineRepository) Done(ctx context.Context, ws, id int, f Finish) error {
	readings, err := json.Marshal(append([]domain.Reading{}, f.Readings...))
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		// The routine is locked before its round, the order Make uses.
		if _, err := tx.Exec(ctx, `
			SELECT 1 FROM routines WHERE id = (SELECT routine_id FROM routine_rounds WHERE workspace_id = $1 AND id = $2) FOR UPDATE`, ws, id); err != nil {
			return fmt.Errorf("lock routine: %w", err)
		}
		var routineID int
		err := tx.QueryRow(ctx, `
			UPDATE routine_rounds SET status = CASE WHEN approval THEN 'submitted' ELSE 'done' END, readings = $3, out_of_range = $4,
			    note = $5, done_by_staff = $6, done_by_user = $7, done_by_name = $8, done_at = $9,
			    alerted_at = CASE WHEN $4 THEN NULL ELSE alerted_at END -- a bad reading is news, even after a late alert
			WHERE workspace_id = $1 AND id = $2 AND (status = 'open' OR status = 'missed' AND due_at > $9::timestamptz - interval '1 hour')
			RETURNING routine_id`,
			ws, id, readings, f.OutOfRange, f.Note, nullIfZero(f.StaffID), nullIfZero(f.UserID), f.Name, f.At).Scan(&routineID)
		if errors.Is(err, pgx.ErrNoRows) {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routine_rounds WHERE workspace_id = $1 AND id = $2)`, ws, id).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrAlreadyDone
			}
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("finish round: %w", err)
		}
		if len(f.Photo) > 0 {
			if _, err := tx.Exec(ctx, `
				INSERT INTO routine_photos (round_id, workspace_id, content_type, data) VALUES ($1, $2, $3, $4)
				ON CONFLICT (round_id) DO UPDATE SET content_type = EXCLUDED.content_type, data = EXCLUDED.data, created_at = NOW()`,
				id, ws, f.PhotoType, f.Photo); err != nil {
				return fmt.Errorf("save round photo: %w", err)
			}
		}
		if f.Repair == nil {
			return nil
		}
		return repair(ctx, tx, ws, id, routineID, f)
	})
}

// repair links the round to its repair task.
func repair(ctx context.Context, tx pgx.Tx, ws, roundID, routineID int, f Finish) error {
	task := 0
	if f.SameAs != 0 {
		err := tx.QueryRow(ctx, `
			SELECT t.id FROM tasks t WHERE t.workspace_id = $1 AND t.id = $3 AND t.status IN ('todo', 'in_progress', 'submitted')
			  AND EXISTS (SELECT 1 FROM routine_rounds d WHERE d.workspace_id = $1 AND d.routine_id = $2 AND d.task_id = t.id)`,
			ws, routineID, f.SameAs).Scan(&task)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("find repair: %w", err)
		}
	}
	if task == 0 { // new, or the old one was closed meanwhile
		if err := tx.QueryRow(ctx, `
			INSERT INTO tasks (workspace_id, title, notes, priority, status, created_by, needs_check)
			VALUES ($1, $2, $3, $4, 'todo', $5, TRUE) RETURNING id`,
			ws, f.Repair.Title, f.Repair.Notes, f.Repair.Priority, nullIfZero(f.UserID)).Scan(&task); err != nil {
			return fmt.Errorf("open repair: %w", err)
		}
	} else {
		body := []rune("Reported again: " + f.Repair.Notes)
		if _, err := tx.Exec(ctx, `INSERT INTO task_comments (task_id, user_id, author, body) VALUES ($1, $2, $3, $4)`,
			task, nullIfZero(f.UserID), f.Name, string(body[:min(len(body), 1000)])); err != nil {
			return fmt.Errorf("add to repair: %w", err)
		}
	}
	_, err := tx.Exec(ctx, `UPDATE routine_rounds SET task_id = $2 WHERE id = $1`, roundID, task)
	return err
}

// OpenRepairs lists a routine's repairs that are not finished.
func (r *RoutineRepository) OpenRepairs(ctx context.Context, ws, routineID int) ([]domain.Task, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT t.id, t.title FROM tasks t WHERE t.workspace_id = $1 AND t.status IN ('todo', 'in_progress', 'submitted')
		  AND EXISTS (SELECT 1 FROM routine_rounds d WHERE d.workspace_id = $1 AND d.routine_id = $2 AND d.task_id = t.id)
		ORDER BY t.id DESC LIMIT 20`, ws, routineID)
	if err != nil {
		return nil, fmt.Errorf("open repairs: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Task, error) {
		var t domain.Task
		err := row.Scan(&t.ID, &t.Title)
		return t, err
	})
}

// Check approves a submitted round or opens it again with a note.
func (r *RoutineRepository) Check(ctx context.Context, ws, id int, ok bool, note, by string, at time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE routine_rounds SET status = CASE WHEN $3 THEN 'done' ELSE 'open' END,
		    done_at = CASE WHEN $3 THEN done_at END, check_note = $4, checked_by_name = $5, checked_at = $6
		WHERE workspace_id = $1 AND id = $2 AND status = 'submitted'`, ws, id, ok, note, by, at)
	if err != nil {
		return fmt.Errorf("check round: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// maxPunch is the longest anyone is taken to be at work without clocking
// out. An older open punch is one somebody forgot to close.
const maxPunch = 16 * time.Hour

// OnShift lists staff who are clocked in, or on a published shift, at at.
// The value is true for those who are really clocked in.
func (r *RoutineRepository) OnShift(ctx context.Context, ws int, at time.Time) (map[int]bool, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, clocked FROM (
		    SELECT s.id,
		        EXISTS (SELECT 1 FROM time_entries t WHERE t.staff_id = s.id AND t.clock_out IS NULL AND t.clock_in > $3) AS clocked,
		        EXISTS (SELECT 1 FROM shifts h WHERE h.staff_id = s.id AND h.workspace_id = $1 AND h.published_at IS NOT NULL
		                AND h.starts_at <= $2 AND h.ends_at > $2) AS planned
		    FROM staff s WHERE s.workspace_id = $1 AND s.status = 'active') x
		WHERE clocked OR planned`, ws, at, at.Add(-maxPunch))
	if err != nil {
		return nil, fmt.Errorf("staff on shift: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var id int
		var clocked bool
		if err := rows.Scan(&id, &clocked); err != nil {
			return nil, err
		}
		out[id] = clocked
	}
	return out, rows.Err()
}

// JobTitles returns each active staff member's job title.
func (r *RoutineRepository) JobTitles(ctx context.Context, ws int) (map[int]string, error) {
	rows, err := r.repos.DB.Query(ctx, `SELECT id, job_role FROM staff WHERE workspace_id = $1 AND status = 'active'`, ws)
	if err != nil {
		return nil, fmt.Errorf("job titles: %w", err)
	}
	defer rows.Close()
	out := map[int]string{}
	for rows.Next() {
		var id int
		var role string
		if err := rows.Scan(&id, &role); err != nil {
			return nil, err
		}
		out[id] = role
	}
	return out, rows.Err()
}

// HoursBetween is how long each person was clocked in during [from, to).
func (r *RoutineRepository) HoursBetween(ctx context.Context, ws int, from, to time.Time) (map[int]float64, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT t.staff_id, sum(extract(epoch FROM LEAST(COALESCE(t.clock_out, $3), $3) - GREATEST(t.clock_in, $2)))::float8 / 3600
		FROM time_entries t JOIN staff s ON s.id = t.staff_id
		WHERE s.workspace_id = $1 AND t.clock_in < $3 AND COALESCE(t.clock_out, $3) > $2 GROUP BY t.staff_id`, ws, from, to)
	if err != nil {
		return nil, fmt.Errorf("hours: %w", err)
	}
	defer rows.Close()
	out := map[int]float64{}
	for rows.Next() {
		var id int
		var h float64
		if err := rows.Scan(&id, &h); err != nil {
			return nil, err
		}
		out[id] = h
	}
	return out, rows.Err()
}

// ClaimAlerts takes the critical rounds that are late or were out of range
// and have not been emailed. A business gets at most one email per gap.
func (r *RoutineRepository) ClaimAlerts(ctx context.Context, ws int, now time.Time, gap time.Duration) ([]domain.Round, error) {
	var out []domain.Round
	err := pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		// Settings first, the order SaveSettings uses.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM routine_settings WHERE workspace_id = $1 FOR UPDATE`, ws); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT id FROM routine_rounds
			WHERE workspace_id = $1 AND priority = 'critical' AND alerted_at IS NULL AND occurs_at > $2::timestamptz - interval '90 days'
			  AND (status IN ('open', 'missed') AND checked_at IS NULL AND (told_at IS NULL OR report <> '') AND due_at < $2 AND due_at > $2::timestamptz - interval '12 hours'
			       OR out_of_range AND done_at > $2::timestamptz - interval '12 hours')
			ORDER BY due_at LIMIT 100 FOR UPDATE SKIP LOCKED`, ws, now)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil || len(ids) == 0 {
			return err
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO routine_settings (workspace_id, last_alert_at) VALUES ($1, $2)
			ON CONFLICT (workspace_id) DO UPDATE SET last_alert_at = EXCLUDED.last_alert_at
			WHERE routine_settings.last_alert_at IS NULL OR routine_settings.last_alert_at <= $3`, ws, now, now.Add(-gap))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil // emailed less than a gap ago; these wait
		}
		if _, err = tx.Exec(ctx, `UPDATE routine_rounds SET alerted_at = $2 WHERE id = ANY($1::bigint[])`, ids, now); err != nil {
			return err
		}
		// Read before committing: a claim nobody can send is not kept.
		out, err = collectRounds(tx.Query(ctx, `SELECT `+roundColumns+roundFrom+` WHERE d.id = ANY($1::bigint[]) ORDER BY d.due_at, d.id`, ids))
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("claim alerts: %w", err)
	}
	return out, nil
}

// ReleaseAlerts puts back a claim whose email reached nobody.
func (r *RoutineRepository) ReleaseAlerts(ctx context.Context, ws int, ids []int) error {
	return pgx.BeginFunc(ctx, r.repos.DB, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE routine_rounds SET alerted_at = NULL WHERE workspace_id = $1 AND id = ANY($2::bigint[])`, ws, ids); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE routine_settings SET last_alert_at = NULL WHERE workspace_id = $1`, ws)
		return err
	})
}

// ClaimReports takes the emergencies people reported that no manager has
// been told about, and check-ins a lone clerk missed. Each is told once,
// with no hourly limit. after, if set, leaves out what is not newer than it.
func (r *RoutineRepository) ClaimReports(ctx context.Context, ws int, now, after time.Time) ([]domain.Round, error) {
	rows, err := r.repos.DB.Query(ctx, `
		UPDATE routine_rounds SET told_at = $2 WHERE id IN (
		    SELECT d.id FROM routine_rounds d JOIN routines r ON r.id = d.routine_id
		    WHERE d.workspace_id = $1 AND d.told_at IS NULL AND d.occurs_at > $2::timestamptz - interval '12 hours'
		      AND (d.report <> '' AND r.cadence LIKE 'on %' AND substr(r.cadence, 4) = ANY($4::text[]) AND d.occurs_at > $5
		           OR r.key = $3 AND d.status IN ('open', 'missed') AND d.due_at < $2 AND d.due_at >= $5)
		    ORDER BY array_position($4::text[], substr(r.cadence, 4)) NULLS FIRST, d.id LIMIT 100 FOR UPDATE OF d SKIP LOCKED)
		RETURNING id`, ws, now, routines.CheckIn, routines.Emergencies, after)
	if err != nil {
		return nil, fmt.Errorf("claim reports: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	return collectRounds(r.repos.DB.Query(ctx, `SELECT `+roundColumns+roundFrom+` WHERE d.id = ANY($1::bigint[]) ORDER BY d.id`, ids))
}

// ReleaseReports puts back a claim whose email reached nobody.
func (r *RoutineRepository) ReleaseReports(ctx context.Context, ws int, ids []int) error {
	_, err := r.repos.DB.Exec(ctx, `UPDATE routine_rounds SET told_at = NULL WHERE workspace_id = $1 AND id = ANY($2::bigint[])`, ws, ids)
	return err
}

// Events lists the events a running routine waits for.
func (r *RoutineRepository) Events(ctx context.Context, ws int) ([]string, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT DISTINCT substr(cadence, 4) FROM routines
		WHERE workspace_id = $1 AND status = 'active' AND cadence LIKE 'on %' ORDER BY 1`, ws)
	if err != nil {
		return nil, fmt.Errorf("routine events: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
