package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// ErrPickupUnavailable means the store is not taking pickup orders at the
// moment of submission (paused, closed or past its last order time). No
// order was placed.
type ErrPickupUnavailable struct{ Availability domain.PickupAvailability }

func (e *ErrPickupUnavailable) Error() string {
	return "pickup orders unavailable: " + e.Availability.Reason
}

// ErrPickupSchedule means pickup hours or a closure could not be saved as
// given (an invalid interval, prep or cutoff time, date or note).
var ErrPickupSchedule = errors.New("invalid pickup schedule")

type pickupRows interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

type txBeginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

// StoreLocation is the store's time zone: the business's own, or the
// app's default when none is set.
func StoreLocation(s Storefront) *time.Location {
	if s.TimeZone != "" {
		if loc, err := time.LoadLocation(s.TimeZone); err == nil {
			return loc
		}
	}
	return config.Location()
}

// LoadPickupSchedule reads the store's pickup hours, its closures from two
// days before now on, prep time, cutoff and pause, ready for
// domain.PickupSchedule.At(now).
func LoadPickupSchedule(ctx context.Context, db pickupRows, s Storefront, now time.Time) (domain.PickupSchedule, error) {
	sched := domain.PickupSchedule{Location: StoreLocation(s), PrepMinutes: s.PrepMinutes,
		CutoffMinutes: s.CutoffMinutes, Paused: s.PickupPaused}
	rows, err := db.Query(ctx, `SELECT weekday, opens_minute, closes_minute FROM storefront_pickup_hours
		WHERE workspace_id = $1 ORDER BY weekday, opens_minute`, s.WorkspaceID)
	if err != nil {
		return sched, fmt.Errorf("pickup hours: %w", err)
	}
	for rows.Next() {
		var h domain.PickupInterval
		var day int
		if err := rows.Scan(&day, &h.Opens, &h.Closes); err != nil {
			rows.Close()
			return sched, err
		}
		h.Weekday = time.Weekday(day)
		sched.Hours = append(sched.Hours, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return sched, err
	}
	// Closures are calendar days in the store's zone; compare with the
	// store's own today, not the database server's.
	since := now.In(sched.Location).AddDate(0, 0, -2).Format(time.DateOnly)
	rows, err = db.Query(ctx, `SELECT to_char(day, 'YYYY-MM-DD'), note FROM storefront_pickup_closures
		WHERE workspace_id = $1 AND day >= $2::date ORDER BY day`, s.WorkspaceID, since)
	if err != nil {
		return sched, fmt.Errorf("pickup closures: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c domain.PickupClosure
		if err := rows.Scan(&c.Day, &c.Note); err != nil {
			return sched, err
		}
		sched.Closures = append(sched.Closures, c)
	}
	return sched, rows.Err()
}

// PickupAvailability decides, for the shop, cart and checkout pages,
// whether the store takes pickup orders at now. Submission decides again
// inside its own transaction.
func PickupAvailability(ctx context.Context, db pickupRows, s Storefront, now time.Time) (domain.PickupAvailability, error) {
	sched, err := LoadPickupSchedule(ctx, db, s, now)
	if err != nil {
		return domain.PickupAvailability{}, err
	}
	return sched.At(now), nil
}

// lockStorefrontRow locks the store's settings row so pickup changes and
// order submission (which holds it FOR SHARE) take turns. pgx.ErrNoRows if
// the workspace has no store.
func lockStorefrontRow(ctx context.Context, tx pgx.Tx, workspaceID int) error {
	var id int
	return tx.QueryRow(ctx, `UPDATE storefronts SET updated_at = now() WHERE workspace_id = $1 RETURNING workspace_id`, workspaceID).Scan(&id)
}

// SavePickupSchedule replaces the store's weekly pickup hours, prep time and
// last-order cutoff. No hours means the store takes orders at any time, as
// before hours existed.
func SavePickupSchedule(ctx context.Context, db txBeginner, workspaceID int, hours []domain.PickupInterval, prep, cutoff int) error {
	if workspaceID <= 0 || prep < 0 || prep > 720 || cutoff < 0 || cutoff > 720 || len(hours) > 28 {
		return ErrPickupSchedule
	}
	for _, h := range hours {
		if !h.Valid() {
			return ErrPickupSchedule
		}
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockStorefrontRow(ctx, tx, workspaceID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE storefronts SET pickup_prep_minutes = $2, pickup_cutoff_minutes = $3 WHERE workspace_id = $1`, workspaceID, prep, cutoff); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM storefront_pickup_hours WHERE workspace_id = $1`, workspaceID); err != nil {
		return err
	}
	for _, h := range hours {
		if _, err := tx.Exec(ctx, `INSERT INTO storefront_pickup_hours (workspace_id, weekday, opens_minute, closes_minute) VALUES ($1, $2, $3, $4)`,
			workspaceID, int(h.Weekday), h.Opens, h.Closes); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SetPickupClosure adds (or renames) a closed day; remove deletes it.
func SetPickupClosure(ctx context.Context, db txBeginner, workspaceID int, day, note string, remove bool) error {
	note = strings.TrimSpace(note)
	if _, err := time.Parse(time.DateOnly, day); err != nil || workspaceID <= 0 ||
		utf8.RuneCountInString(note) > 120 || !utf8.ValidString(note) || strings.ContainsRune(note, 0) {
		return ErrPickupSchedule
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockStorefrontRow(ctx, tx, workspaceID); err != nil {
		return err
	}
	if remove {
		_, err = tx.Exec(ctx, `DELETE FROM storefront_pickup_closures WHERE workspace_id = $1 AND day = $2::date`, workspaceID, day)
	} else {
		_, err = tx.Exec(ctx, `INSERT INTO storefront_pickup_closures (workspace_id, day, note) VALUES ($1, $2::date, $3)
			ON CONFLICT (workspace_id, day) DO UPDATE SET note = EXCLUDED.note`, workspaceID, day, note)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SetPickupPaused pauses or resumes new pickup orders and records who did
// it in the business's audit history. Orders already placed are not
// affected. Repeating the current state changes and records nothing.
func SetPickupPaused(ctx context.Context, db txBeginner, workspaceID int, actor domain.User, paused bool) error {
	if workspaceID <= 0 || actor.ID <= 0 {
		return errors.New("invalid pickup pause")
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var was bool
	if err := tx.QueryRow(ctx, `SELECT pickup_paused FROM storefronts WHERE workspace_id = $1 FOR UPDATE`, workspaceID).Scan(&was); err != nil {
		return err
	}
	if was == paused {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE storefronts SET pickup_paused = $2, updated_at = now() WHERE workspace_id = $1`, workspaceID, paused); err != nil {
		return err
	}
	field := "resumed"
	if paused {
		field = "paused"
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_events (workspace_id, actor_user_id, actor_label, subject, subject_id, action, fields)
		VALUES ($1, $2, $3, 'pickup orders', $1, 'update', ARRAY[$4::text])`, workspaceID, actor.ID, actor.Email, field); err != nil {
		return fmt.Errorf("audit pickup pause: %w", err)
	}
	return tx.Commit(ctx)
}

// PickupClosures lists the store's closed days from today on, for the
// owner's settings page.
func PickupClosures(ctx context.Context, db pickupRows, s Storefront) ([]domain.PickupClosure, error) {
	today := time.Now().In(StoreLocation(s)).Format(time.DateOnly)
	rows, err := db.Query(ctx, `SELECT to_char(day, 'YYYY-MM-DD'), note FROM storefront_pickup_closures
		WHERE workspace_id = $1 AND day >= $2::date ORDER BY day LIMIT 100`, s.WorkspaceID, today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.PickupClosure
	for rows.Next() {
		var c domain.PickupClosure
		if err := rows.Scan(&c.Day, &c.Note); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
