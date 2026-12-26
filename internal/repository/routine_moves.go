package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// RoutineMove is one routine's time, before and after a suggestion was
// applied (#1429).
type RoutineMove struct {
	RoutineID int
	Title     string // read back, for the page
	From, To  string
}

// MoveBatch is one tap that applied suggested times.
type MoveBatch struct {
	ID     int
	Week   time.Time
	At     time.Time
	Undone bool
	Moves  []RoutineMove
}

// ErrMovesUndone means the tap was already undone.
var ErrMovesUndone = errors.New("these times were already put back")

// MoveRoutines gives each routine its new time, but only one whose time is
// still the one the owner was shown, and records what changed so it can be
// undone. It returns the batch, 0 when nothing moved, and what moved.
// Rounds already made are kept; the next comes at the new time.
func (r *RoutineRepository) MoveRoutines(ctx context.Context, ws, userID int, week time.Time, moves []RoutineMove, now time.Time) (int, []RoutineMove, error) {
	var batch int
	var done []RoutineMove
	err := pgx.BeginFunc(ctx, r.db(), func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO routine_move_batches (workspace_id, week, created_by) VALUES ($1, $2, $3) RETURNING id`,
			ws, week, nullIfZero(userID)).Scan(&batch); err != nil {
			return fmt.Errorf("routine move batch: %w", err)
		}
		for _, m := range moves {
			var title string
			err := tx.QueryRow(ctx, `
				UPDATE routines SET cadence = $4, updated_at = NOW(),
				    made_until = CASE WHEN made_until IS NOT NULL THEN $5 ELSE made_until END
				WHERE workspace_id = $1 AND id = $2 AND cadence = $3 AND status <> 'removed'
				RETURNING title`, ws, m.RoutineID, m.From, m.To, now).Scan(&title)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // changed or removed since the owner looked
			}
			if err != nil {
				return fmt.Errorf("move routine: %w", err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO routine_moves (batch_id, workspace_id, routine_id, from_cadence, to_cadence) VALUES ($1, $2, $3, $4, $5)`,
				batch, ws, m.RoutineID, m.From, m.To); err != nil {
				return fmt.Errorf("record routine move: %w", err)
			}
			m.Title = title
			done = append(done, m)
		}
		if len(done) == 0 {
			_, err := tx.Exec(ctx, `DELETE FROM routine_move_batches WHERE id = $1 AND workspace_id = $2`, batch, ws)
			batch = 0
			return err
		}
		return nil
	})
	if err != nil {
		return 0, nil, err
	}
	return batch, done, nil
}

// MoveBatch reads one tap of this workspace's, with the routines' titles.
func (r *RoutineRepository) MoveBatch(ctx context.Context, ws, id int) (MoveBatch, error) {
	out := MoveBatch{ID: id}
	var undone *time.Time
	err := r.db().QueryRow(ctx, `SELECT week, created_at, undone_at FROM routine_move_batches WHERE workspace_id = $1 AND id = $2`, ws, id).
		Scan(&out.Week, &out.At, &undone)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, fmt.Errorf("routine move batch: %w", err)
	}
	out.Undone = undone != nil
	rows, err := r.db().Query(ctx, `
		SELECT m.routine_id, r.title, m.from_cadence, m.to_cadence
		FROM routine_moves m JOIN routines r ON r.id = m.routine_id AND r.workspace_id = m.workspace_id
		WHERE m.workspace_id = $1 AND m.batch_id = $2 ORDER BY r.title, m.routine_id`, ws, id)
	if err != nil {
		return out, fmt.Errorf("routine moves: %w", err)
	}
	out.Moves, err = pgx.CollectRows(rows, pgx.RowToStructByPos[RoutineMove])
	if err != nil {
		return out, fmt.Errorf("routine moves: %w", err)
	}
	return out, nil
}

// UndoMoves puts back the times of one tap, for the routines in only. One
// whose time was changed again since, or that was removed, is left as it
// is. It returns how many were put back.
func (r *RoutineRepository) UndoMoves(ctx context.Context, ws, userID, id int, only []int, now time.Time) (int, error) {
	n := 0
	err := pgx.BeginFunc(ctx, r.db(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE routine_move_batches SET undone_at = $3, undone_by = $4 WHERE workspace_id = $1 AND id = $2 AND undone_at IS NULL`,
			ws, id, now, nullIfZero(userID))
		if err != nil {
			return fmt.Errorf("undo routine moves: %w", err)
		}
		if tag.RowsAffected() == 0 {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM routine_move_batches WHERE workspace_id = $1 AND id = $2)`, ws, id).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return ErrMovesUndone
			}
			return ErrNotFound
		}
		tag, err = tx.Exec(ctx, `
			UPDATE routines r SET cadence = m.from_cadence, updated_at = NOW(),
			    made_until = CASE WHEN r.made_until IS NOT NULL THEN $4 ELSE r.made_until END
			FROM routine_moves m
			WHERE m.workspace_id = $1 AND m.batch_id = $2 AND m.routine_id = ANY($3)
			  AND r.id = m.routine_id AND r.workspace_id = $1 AND r.cadence = m.to_cadence AND r.status <> 'removed'`,
			ws, id, only, now)
		if err != nil {
			return fmt.Errorf("undo routine moves: %w", err)
		}
		n = int(tag.RowsAffected())
		return nil
	})
	return n, err
}
