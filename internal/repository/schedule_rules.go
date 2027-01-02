package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// Rules returns the business's open hours and rules; Saved is false when it
// has none.
func (r *shiftRepository) Rules(ctx context.Context, workspaceID int) (domain.ScheduleRules, error) {
	var out domain.ScheduleRules
	var days []byte
	err := r.repos.DB.QueryRow(ctx, `SELECT days, rest_hours, daily_hours, notice_days FROM schedule_rules WHERE workspace_id = $1`, workspaceID).
		Scan(&days, &out.RestHours, &out.DailyHours, &out.NoticeDays)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ScheduleRules{}, nil
	}
	if err != nil {
		return domain.ScheduleRules{}, fmt.Errorf("schedule rules: %w", err)
	}
	if err := json.Unmarshal(days, &out.Days); err != nil {
		return domain.ScheduleRules{}, fmt.Errorf("schedule rules: %w", err)
	}
	out.Saved = true
	return out, nil
}

// SaveRules replaces the business's open hours and rules.
func (r *shiftRepository) SaveRules(ctx context.Context, workspaceID int, v domain.ScheduleRules) error {
	days, err := json.Marshal(v.Days)
	if err != nil {
		return err
	}
	_, err = r.repos.DB.Exec(ctx, `INSERT INTO schedule_rules (workspace_id, days, rest_hours, daily_hours, notice_days)
		VALUES ($1, $2::jsonb, $3, $4, $5)
		ON CONFLICT (workspace_id) DO UPDATE SET days = excluded.days, rest_hours = excluded.rest_hours,
			daily_hours = excluded.daily_hours, notice_days = excluded.notice_days, updated_at = now()`,
		workspaceID, string(days), v.RestHours, v.DailyHours, v.NoticeDays)
	if err != nil {
		return fmt.Errorf("save schedule rules: %w", err)
	}
	return nil
}
