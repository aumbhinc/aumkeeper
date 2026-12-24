package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// DateRange is an inclusive range of calendar days (midnight UTC values).
// A nil end is open.
type DateRange struct {
	From, To *time.Time
}

func dayArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Format("2006-01-02")
}

// PerformanceRepository reads and writes staff performance data. Every
// method only sees rows in the given workspace. tz is the IANA timezone
// that splits days (for example "America/Chicago").
//
// A task belongs to the day it is due, or the day it was created when it
// has no due date. A review belongs to the day its task was completed (the
// day it was reviewed, if that is unknown).
type PerformanceRepository interface {
	// TaskCounts returns task numbers per staff member (staffID 0 for
	// everyone). Only tasks assigned to someone are counted. today decides
	// what is overdue.
	TaskCounts(ctx context.Context, workspaceID int, r DateRange, today time.Time, tz string, staffID int) ([]domain.StaffTaskCounts, error)
	// RatingStats averages submitted reviews per staff member.
	RatingStats(ctx context.Context, workspaceID int, r DateRange, tz string, staffID int) ([]domain.StaffRatingStats, error)
	// Trend returns one point per week or month (unit "week" or "month")
	// from the bucket holding from up to the one holding today, oldest
	// first, for one staff member (0 for all) and job role ("" for all).
	Trend(ctx context.Context, workspaceID int, unit string, from, today time.Time, tz string, staffID int, role string) ([]domain.TrendPoint, error)

	// Reviews returns a staff member's reviews, newest first.
	Reviews(ctx context.Context, workspaceID, staffID, limit int) ([]domain.TaskReview, error)
	// ReviewForTask returns reviewerID's rating of a task; ErrNotFound if
	// they haven't rated it.
	ReviewForTask(ctx context.Context, workspaceID, taskID, reviewerID int) (domain.TaskReview, error)
	// TeammateRating returns reviewerID's teammate rating of staffID on
	// day; ErrNotFound if there is none.
	TeammateRating(ctx context.Context, workspaceID, staffID, reviewerID int, day time.Time) (domain.TaskReview, error)
	// SaveTeammateRating saves (or replaces that day's) teammate rating,
	// copying in the person's name and position; ErrNotFound if the staff
	// member isn't in the workspace.
	SaveTeammateRating(ctx context.Context, rv domain.TaskReview, day time.Time) (domain.TaskReview, error)
	// RateableTasks returns done, assigned tasks completed since since that
	// reviewerID hasn't rated, leaving out tasks of the staff in skip.
	RateableTasks(ctx context.Context, workspaceID, reviewerID int, skip []int, since time.Time, limit int) ([]domain.Task, error)
	// SaveReview saves (or replaces) the review of rv.TaskID, copying in
	// the staff member's name and position and the task's details. It
	// returns ErrNotFound unless the task is in the workspace, done and
	// assigned.
	SaveReview(ctx context.Context, rv domain.TaskReview, tz string) (domain.TaskReview, error)
	// Unreviewed returns done, assigned tasks no manager has rated yet,
	// newest first.
	Unreviewed(ctx context.Context, workspaceID, staffID, limit int) ([]domain.Task, error)
	// AwaitingReview counts done, assigned tasks no manager has rated.
	AwaitingReview(ctx context.Context, workspaceID int) (int, error)

	// AddFeedback saves a manager comment; ErrNotFound if the staff member
	// is not in the workspace.
	AddFeedback(ctx context.Context, workspaceID, authorID int, f domain.StaffFeedback) (domain.StaffFeedback, error)
	Feedback(ctx context.Context, workspaceID, staffID, limit int) ([]domain.StaffFeedback, error)

	// CreatePlan opens an improvement plan, recording the staff member's
	// average rating over the previous 90 days as its baseline.
	// ErrNotFound if the staff member is not in the workspace.
	CreatePlan(ctx context.Context, workspaceID, authorID int, p domain.ImprovementPlan) (domain.ImprovementPlan, error)
	// Plans returns a staff member's plans (open first, newest first) with
	// their training tasks, materials and ratings since they opened.
	// planID narrows it to one plan; staffID 0 means everyone.
	Plans(ctx context.Context, workspaceID, staffID, planID int) ([]domain.ImprovementPlan, error)
	// OpenPlans counts open plans per staff member.
	OpenPlans(ctx context.Context, workspaceID int) (map[int]int, error)
	// ClosePlan closes an open plan; ErrNotFound if there is none.
	ClosePlan(ctx context.Context, workspaceID, planID int, outcome string, at time.Time) error
	// AddResource attaches a link or a photo (image, a JPEG) to a plan;
	// ErrNotFound if the plan is not in the workspace.
	AddResource(ctx context.Context, workspaceID int, res domain.PlanResource, image []byte) (domain.PlanResource, error)
	// ResourceImage returns an attached photo; ErrNotFound if none.
	ResourceImage(ctx context.Context, workspaceID, resourceID int) ([]byte, time.Time, error)

	// SetPhoto stores a staff member's profile photo (a JPEG);
	// ErrNotFound if the staff member is not in the workspace.
	SetPhoto(ctx context.Context, workspaceID, staffID int, data []byte) (time.Time, error)
	// Photo returns a profile photo; ErrNotFound if there is none.
	Photo(ctx context.Context, workspaceID, staffID int) ([]byte, time.Time, error)
	// PhotoVersions maps staff IDs with photos to when they were saved.
	PhotoVersions(ctx context.Context, workspaceID int) (map[int]time.Time, error)
}

type performanceRepository struct {
	repos *Repositories
}

func NewPerformanceRepository(r *Repositories) PerformanceRepository {
	return &performanceRepository{repos: r}
}

// taskDay is the day a task belongs to, in SQL (tasks aliased t, tz $tz).
func taskDay(tz string) string {
	return "COALESCE(t.due_date, (t.created_at AT TIME ZONE " + tz + ")::date)"
}

// reviewDay is the day a review belongs to (task_reviews aliased rv).
func reviewDay(tz string) string {
	return "(COALESCE(rv.completed_at, rv.reviewed_at) AT TIME ZONE " + tz + ")::date"
}

func (r *performanceRepository) TaskCounts(ctx context.Context, workspaceID int, dr DateRange, today time.Time, tz string, staffID int) ([]domain.StaffTaskCounts, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT t.staff_id,
		       count(*) FILTER (WHERE t.status <> 'cancelled'),
		       count(*) FILTER (WHERE t.status = 'done'),
		       count(*) FILTER (WHERE t.status IN ('todo', 'in_progress')
		                          AND (t.due_date IS NULL OR t.due_date >= $4::date)),
		       count(*) FILTER (WHERE t.status IN ('todo', 'in_progress') AND t.due_date < $4::date),
		       count(*) FILTER (WHERE t.status = 'cancelled'),
		       count(*) FILTER (WHERE t.status = 'done' AND t.due_date IS NOT NULL),
		       count(*) FILTER (WHERE t.status = 'done' AND t.due_date IS NOT NULL
		                          AND (t.completed_at AT TIME ZONE $5)::date <= t.due_date)
		FROM tasks t
		JOIN staff s ON s.id = t.staff_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1
		  AND ($6 = 0 OR t.staff_id = $6)
		  AND ($2::date IS NULL OR `+taskDay("$5")+` >= $2::date)
		  AND ($3::date IS NULL OR `+taskDay("$5")+` <= $3::date)
		GROUP BY t.staff_id
	`, workspaceID, dayArg(dr.From), dayArg(dr.To), today.Format("2006-01-02"), tz, staffID)
	if err != nil {
		return nil, fmt.Errorf("task counts: %w", err)
	}
	defer rows.Close()
	var out []domain.StaffTaskCounts
	for rows.Next() {
		var c domain.StaffTaskCounts
		if err := rows.Scan(&c.StaffID, &c.Assigned, &c.Completed, &c.Pending, &c.Overdue,
			&c.Cancelled, &c.WithDue, &c.OnTime); err != nil {
			return nil, fmt.Errorf("scan task counts: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *performanceRepository) RatingStats(ctx context.Context, workspaceID int, dr DateRange, tz string, staffID int) ([]domain.StaffRatingStats, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT rv.staff_id, count(*),
		       avg(rv.overall)::float8, avg(rv.completion)::float8, avg(rv.quality)::float8,
		       avg(rv.timeliness)::float8, avg(rv.consistency)::float8,
		       COALESCE(avg(rv.training), 0)::float8, count(rv.training)
		FROM task_reviews rv
		JOIN staff s ON s.id = rv.staff_id AND s.workspace_id = rv.workspace_id
		WHERE rv.workspace_id = $1
		  AND ($5 = 0 OR rv.staff_id = $5)
		  AND ($2::date IS NULL OR `+reviewDay("$4")+` >= $2::date)
		  AND ($3::date IS NULL OR `+reviewDay("$4")+` <= $3::date)
		GROUP BY rv.staff_id
	`, workspaceID, dayArg(dr.From), dayArg(dr.To), tz, staffID)
	if err != nil {
		return nil, fmt.Errorf("rating stats: %w", err)
	}
	defer rows.Close()
	var out []domain.StaffRatingStats
	for rows.Next() {
		var s domain.StaffRatingStats
		if err := rows.Scan(&s.StaffID, &s.Reviews, &s.Overall, &s.Completion, &s.Quality,
			&s.Timeliness, &s.Consistency, &s.Training, &s.TrainingReviews); err != nil {
			return nil, fmt.Errorf("scan rating stats: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *performanceRepository) Trend(ctx context.Context, workspaceID int, unit string, from, today time.Time, tz string, staffID int, role string) ([]domain.TrendPoint, error) {
	if unit != "week" && unit != "month" {
		return nil, fmt.Errorf("trend: unknown unit %q", unit)
	}
	bucket := func(t time.Time) time.Time {
		if unit == "month" {
			return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
		}
		wd := (int(t.Weekday()) + 6) % 7 // Monday = 0
		return time.Date(t.Year(), t.Month(), t.Day()-wd, 0, 0, 0, 0, time.UTC)
	}
	start, end := bucket(from), bucket(today)
	points := map[time.Time]*domain.TrendPoint{}
	var out []*domain.TrendPoint
	for b := start; !b.After(end); {
		p := &domain.TrendPoint{Start: b}
		points[b] = p
		out = append(out, p)
		if unit == "month" {
			b = b.AddDate(0, 1, 0)
		} else {
			b = b.AddDate(0, 0, 7)
		}
	}

	rows, err := r.repos.DB.Query(ctx, `
		SELECT date_trunc($2, `+reviewDay("$4")+`::timestamp)::date, count(*), avg(rv.overall)::float8
		FROM task_reviews rv
		JOIN staff s ON s.id = rv.staff_id AND s.workspace_id = rv.workspace_id
		WHERE rv.workspace_id = $1
		  AND ($5 = 0 OR rv.staff_id = $5)
		  AND ($6 = '' OR s.job_role = $6)
		  AND `+reviewDay("$4")+` BETWEEN $3::date AND $7::date
		GROUP BY 1
	`, workspaceID, unit, start.Format("2006-01-02"), tz, staffID, role, today.Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("rating trend: %w", err)
	}
	for rows.Next() {
		var day time.Time
		var n int
		var avg float64
		if err := rows.Scan(&day, &n, &avg); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan rating trend: %w", err)
		}
		if p := points[day.UTC()]; p != nil {
			p.Reviews, p.Average = n, avg
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rating trend: %w", err)
	}

	rows, err = r.repos.DB.Query(ctx, `
		SELECT date_trunc($2, `+taskDay("$4")+`::timestamp)::date,
		       count(*) FILTER (WHERE t.status <> 'cancelled'),
		       count(*) FILTER (WHERE t.status = 'done')
		FROM tasks t
		JOIN staff s ON s.id = t.staff_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1
		  AND ($5 = 0 OR t.staff_id = $5)
		  AND ($6 = '' OR s.job_role = $6)
		  AND `+taskDay("$4")+` BETWEEN $3::date AND $7::date
		GROUP BY 1
	`, workspaceID, unit, start.Format("2006-01-02"), tz, staffID, role, today.Format("2006-01-02"))
	if err != nil {
		return nil, fmt.Errorf("completion trend: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var day time.Time
		var assigned, completed int
		if err := rows.Scan(&day, &assigned, &completed); err != nil {
			return nil, fmt.Errorf("scan completion trend: %w", err)
		}
		if p := points[day.UTC()]; p != nil {
			p.Assigned, p.Completed = assigned, completed
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("completion trend: %w", err)
	}

	result := make([]domain.TrendPoint, len(out))
	for i, p := range out {
		result[i] = *p
	}
	return result, nil
}

const reviewColumns = `rv.id, rv.workspace_id, COALESCE(rv.task_id, 0), COALESCE(rv.staff_id, 0),
	rv.staff_name, rv.job_role, rv.task_title, rv.task_kind, rv.due_date, rv.completed_at, rv.on_time,
	rv.completion, rv.quality, rv.timeliness, rv.consistency, COALESCE(rv.training, 0),
	rv.overall::float8, rv.comment, COALESCE(rv.reviewer_id, 0), rv.reviewer_name,
	rv.reviewed_at, rv.updated_at, rv.kind, rv.by_manager, rv.rated_on`

func scanReview(row interface{ Scan(...any) error }) (domain.TaskReview, error) {
	var rv domain.TaskReview
	err := row.Scan(&rv.ID, &rv.WorkspaceID, &rv.TaskID, &rv.StaffID,
		&rv.StaffName, &rv.JobRole, &rv.TaskTitle, &rv.TaskKind, &rv.DueDate, &rv.CompletedAt, &rv.OnTime,
		&rv.Completion, &rv.Quality, &rv.Timeliness, &rv.Consistency, &rv.Training,
		&rv.Overall, &rv.Comment, &rv.ReviewerID, &rv.ReviewerName,
		&rv.ReviewedAt, &rv.UpdatedAt, &rv.Kind, &rv.ByManager, &rv.RatedOn)
	return rv, err
}

func (r *performanceRepository) Reviews(ctx context.Context, workspaceID, staffID, limit int) ([]domain.TaskReview, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+reviewColumns+`
		FROM task_reviews rv
		WHERE rv.workspace_id = $1 AND rv.staff_id = $2
		ORDER BY COALESCE(rv.completed_at, rv.reviewed_at) DESC, rv.id DESC
		LIMIT $3
	`, workspaceID, staffID, limit)
	if err != nil {
		return nil, fmt.Errorf("list reviews: %w", err)
	}
	defer rows.Close()
	var out []domain.TaskReview
	for rows.Next() {
		rv, err := scanReview(rows)
		if err != nil {
			return nil, fmt.Errorf("scan review: %w", err)
		}
		out = append(out, rv)
	}
	return out, rows.Err()
}

func (r *performanceRepository) ReviewForTask(ctx context.Context, workspaceID, taskID, reviewerID int) (domain.TaskReview, error) {
	rv, err := scanReview(r.repos.DB.QueryRow(ctx, `
		SELECT `+reviewColumns+`
		FROM task_reviews rv
		WHERE rv.workspace_id = $1 AND rv.task_id = $2 AND rv.reviewer_id = $3
	`, workspaceID, taskID, reviewerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskReview{}, ErrNotFound
	}
	if err != nil {
		return domain.TaskReview{}, fmt.Errorf("get review: %w", err)
	}
	return rv, nil
}

func (r *performanceRepository) SaveReview(ctx context.Context, rv domain.TaskReview, tz string) (domain.TaskReview, error) {
	var id int
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.TaskReview{}, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		INSERT INTO task_reviews (
			workspace_id, task_id, staff_id, staff_name, job_role, task_title, task_kind,
			due_date, completed_at, on_time,
			completion, quality, timeliness, consistency, training, overall, comment,
			reviewer_id, reviewer_name, kind, by_manager)
		SELECT $1, t.id, t.staff_id,
		       concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), NULLIF(s.last_name, '')), s.job_role,
		       t.title, t.kind, t.due_date, t.completed_at,
		       CASE WHEN t.due_date IS NULL OR t.completed_at IS NULL THEN NULL
		            ELSE (t.completed_at AT TIME ZONE $3)::date <= t.due_date END,
		       $4, $5, $6, $7, $8, $9, $10, $11, $12, 'task', $13
		FROM tasks t
		JOIN staff s ON s.id = t.staff_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1 AND t.id = $2 AND t.status = 'done'
		ON CONFLICT (task_id, reviewer_id) WHERE task_id IS NOT NULL DO UPDATE
		SET completion = EXCLUDED.completion, quality = EXCLUDED.quality,
		    timeliness = EXCLUDED.timeliness, consistency = EXCLUDED.consistency,
		    training = EXCLUDED.training, overall = EXCLUDED.overall,
		    comment = EXCLUDED.comment, reviewer_name = EXCLUDED.reviewer_name,
		    by_manager = EXCLUDED.by_manager, updated_at = NOW()
		WHERE task_reviews.workspace_id = EXCLUDED.workspace_id
		RETURNING id
	`, rv.WorkspaceID, rv.TaskID, tz,
		rv.Completion, rv.Quality, rv.Timeliness, rv.Consistency, nullIfZero(rv.Training),
		rv.Overall, rv.Comment, nullIfZero(rv.ReviewerID), rv.ReviewerName, rv.ByManager,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskReview{}, ErrNotFound
	}
	if err != nil {
		return domain.TaskReview{}, fmt.Errorf("save review: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.TaskReview{}, err
	}
	return r.reviewByID(ctx, rv.WorkspaceID, id)
}

func (r *performanceRepository) reviewByID(ctx context.Context, workspaceID, id int) (domain.TaskReview, error) {
	rv, err := scanReview(r.repos.DB.QueryRow(ctx, `
		SELECT `+reviewColumns+` FROM task_reviews rv WHERE rv.workspace_id = $1 AND rv.id = $2
	`, workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskReview{}, ErrNotFound
	}
	if err != nil {
		return domain.TaskReview{}, fmt.Errorf("get review: %w", err)
	}
	return rv, nil
}

func (r *performanceRepository) TeammateRating(ctx context.Context, workspaceID, staffID, reviewerID int, day time.Time) (domain.TaskReview, error) {
	rv, err := scanReview(r.repos.DB.QueryRow(ctx, `
		SELECT `+reviewColumns+`
		FROM task_reviews rv
		WHERE rv.workspace_id = $1 AND rv.kind = 'teammate'
		  AND rv.staff_id = $2 AND rv.reviewer_id = $3 AND rv.rated_on = $4::date
	`, workspaceID, staffID, reviewerID, day.Format("2006-01-02")))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskReview{}, ErrNotFound
	}
	if err != nil {
		return domain.TaskReview{}, fmt.Errorf("get teammate rating: %w", err)
	}
	return rv, nil
}

func (r *performanceRepository) SaveTeammateRating(ctx context.Context, rv domain.TaskReview, day time.Time) (domain.TaskReview, error) {
	var id int
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.TaskReview{}, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		INSERT INTO task_reviews (
			workspace_id, task_id, staff_id, staff_name, job_role, task_title, task_kind,
			completion, quality, timeliness, consistency, training, overall, comment,
			reviewer_id, reviewer_name, kind, by_manager, rated_on, reviewed_at)
		SELECT $1, NULL, s.id,
		       concat_ws(' ', s.first_name, NULLIF(s.middle_name, ''), NULLIF(s.last_name, '')), s.job_role,
		       '', 'work',
		       $3, $4, $5, $6, $7, $8, $9, $10, $11, 'teammate', $12, $13::date, NOW()
		FROM staff s
		WHERE s.workspace_id = $1 AND s.id = $2
		ON CONFLICT (reviewer_id, staff_id, rated_on) WHERE kind = 'teammate' DO UPDATE
		SET completion = EXCLUDED.completion, quality = EXCLUDED.quality,
		    timeliness = EXCLUDED.timeliness, consistency = EXCLUDED.consistency,
		    training = EXCLUDED.training, overall = EXCLUDED.overall,
		    comment = EXCLUDED.comment, reviewer_name = EXCLUDED.reviewer_name,
		    by_manager = EXCLUDED.by_manager, updated_at = NOW()
		WHERE task_reviews.workspace_id = EXCLUDED.workspace_id
		RETURNING id
	`, rv.WorkspaceID, rv.StaffID,
		rv.Completion, rv.Quality, rv.Timeliness, rv.Consistency, nullIfZero(rv.Training),
		rv.Overall, rv.Comment, nullIfZero(rv.ReviewerID), rv.ReviewerName, rv.ByManager,
		day.Format("2006-01-02"),
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.TaskReview{}, ErrNotFound
	}
	if err != nil {
		return domain.TaskReview{}, fmt.Errorf("save teammate rating: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.TaskReview{}, err
	}
	return r.reviewByID(ctx, rv.WorkspaceID, id)
}

func (r *performanceRepository) RateableTasks(ctx context.Context, workspaceID, reviewerID int, skip []int, since time.Time, limit int) ([]domain.Task, error) {
	if skip == nil {
		skip = []int{}
	}
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		JOIN staff s ON s.id = t.staff_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1 AND t.status = 'done'
		  AND t.completed_at >= $4
		  AND NOT (t.staff_id = ANY($3::bigint[]))
		  AND NOT EXISTS (SELECT 1 FROM task_reviews rv WHERE rv.task_id = t.id AND rv.reviewer_id = $2)
		ORDER BY t.completed_at DESC, t.id DESC
		LIMIT $5
	`, workspaceID, reviewerID, skip, since, limit)
	if err != nil {
		return nil, fmt.Errorf("rateable tasks: %w", err)
	}
	defer rows.Close()
	var out []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *performanceRepository) Unreviewed(ctx context.Context, workspaceID, staffID, limit int) ([]domain.Task, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		JOIN staff s ON s.id = t.staff_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1 AND t.status = 'done'
		  AND ($2 = 0 OR t.staff_id = $2)
		  AND NOT EXISTS (SELECT 1 FROM task_reviews rv WHERE rv.task_id = t.id AND rv.by_manager)
		ORDER BY t.completed_at DESC NULLS LAST, t.id DESC
		LIMIT $3
	`, workspaceID, staffID, limit)
	if err != nil {
		return nil, fmt.Errorf("unreviewed tasks: %w", err)
	}
	defer rows.Close()
	var out []domain.Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *performanceRepository) AwaitingReview(ctx context.Context, workspaceID int) (int, error) {
	var n int
	err := r.repos.DB.QueryRow(ctx, `
		SELECT count(*)
		FROM tasks t
		JOIN staff s ON s.id = t.staff_id AND s.workspace_id = t.workspace_id
		WHERE t.workspace_id = $1 AND t.status = 'done'
		  AND NOT EXISTS (SELECT 1 FROM task_reviews rv WHERE rv.task_id = t.id AND rv.by_manager)
	`, workspaceID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("awaiting review: %w", err)
	}
	return n, nil
}

func (r *performanceRepository) AddFeedback(ctx context.Context, workspaceID, authorID int, f domain.StaffFeedback) (domain.StaffFeedback, error) {
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO staff_feedback (workspace_id, staff_id, author_id, author_name, body)
		SELECT $1, s.id, $3, $4, $5 FROM staff s WHERE s.id = $2 AND s.workspace_id = $1
		RETURNING id, created_at
	`, workspaceID, f.StaffID, nullIfZero(authorID), f.AuthorName, f.Body).Scan(&f.ID, &f.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.StaffFeedback{}, ErrNotFound
	}
	if err != nil {
		return domain.StaffFeedback{}, fmt.Errorf("add feedback: %w", err)
	}
	return f, nil
}

func (r *performanceRepository) Feedback(ctx context.Context, workspaceID, staffID, limit int) ([]domain.StaffFeedback, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, staff_id, author_name, body, created_at
		FROM staff_feedback
		WHERE workspace_id = $1 AND staff_id = $2
		ORDER BY created_at DESC, id DESC
		LIMIT $3
	`, workspaceID, staffID, limit)
	if err != nil {
		return nil, fmt.Errorf("list feedback: %w", err)
	}
	defer rows.Close()
	var out []domain.StaffFeedback
	for rows.Next() {
		var f domain.StaffFeedback
		if err := rows.Scan(&f.ID, &f.StaffID, &f.AuthorName, &f.Body, &f.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan feedback: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (r *performanceRepository) CreatePlan(ctx context.Context, workspaceID, authorID int, p domain.ImprovementPlan) (domain.ImprovementPlan, error) {
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO improvement_plans (workspace_id, staff_id, notes, created_by, created_by_name,
		                               baseline_rating, baseline_reviews)
		SELECT $1, s.id, $3, $4, $5, round(b.avg, 2), b.n
		FROM staff s
		CROSS JOIN LATERAL (
			SELECT avg(rv.overall) AS avg, count(*) AS n
			FROM task_reviews rv
			WHERE rv.staff_id = s.id
			  AND COALESCE(rv.completed_at, rv.reviewed_at) >= NOW() - INTERVAL '90 days'
		) b
		WHERE s.id = $2 AND s.workspace_id = $1
		RETURNING id, status, baseline_rating::float8, baseline_reviews, created_at
	`, workspaceID, p.StaffID, p.Notes, nullIfZero(authorID), p.CreatedByName,
	).Scan(&p.ID, &p.Status, &p.Baseline, &p.BaselineReviews, &p.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ImprovementPlan{}, ErrNotFound
	}
	if err != nil {
		return domain.ImprovementPlan{}, fmt.Errorf("create plan: %w", err)
	}
	p.WorkspaceID = workspaceID
	return p, nil
}

func (r *performanceRepository) Plans(ctx context.Context, workspaceID, staffID, planID int) ([]domain.ImprovementPlan, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT p.id, p.workspace_id, p.staff_id, p.notes, p.status, p.outcome,
		       p.baseline_rating::float8, p.baseline_reviews, p.created_by_name,
		       p.created_at, p.closed_at, a.avg::float8, a.n
		FROM improvement_plans p
		CROSS JOIN LATERAL (
			SELECT avg(rv.overall) AS avg, count(*) AS n
			FROM task_reviews rv
			WHERE rv.staff_id = p.staff_id
			  AND COALESCE(rv.completed_at, rv.reviewed_at) > p.created_at
			  AND (p.closed_at IS NULL OR COALESCE(rv.completed_at, rv.reviewed_at) <= p.closed_at)
		) a
		WHERE p.workspace_id = $1
		  AND ($2 = 0 OR p.staff_id = $2)
		  AND ($3 = 0 OR p.id = $3)
		ORDER BY p.status = 'closed', p.created_at DESC, p.id DESC
	`, workspaceID, staffID, planID)
	if err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	var plans []domain.ImprovementPlan
	index := map[int]int{}
	var ids []int
	for rows.Next() {
		var p domain.ImprovementPlan
		if err := rows.Scan(&p.ID, &p.WorkspaceID, &p.StaffID, &p.Notes, &p.Status, &p.Outcome,
			&p.Baseline, &p.BaselineReviews, &p.CreatedByName,
			&p.CreatedAt, &p.ClosedAt, &p.After, &p.AfterReviews); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan plan: %w", err)
		}
		index[p.ID] = len(plans)
		ids = append(ids, p.ID)
		plans = append(plans, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list plans: %w", err)
	}
	if len(plans) == 0 {
		return nil, nil
	}

	rows, err = r.repos.DB.Query(ctx, `
		SELECT `+taskColumns+`
		FROM tasks t
		LEFT JOIN staff s ON s.id = t.staff_id
		WHERE t.workspace_id = $1 AND t.plan_id = ANY($2)
		ORDER BY t.created_at, t.id
	`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("plan training: %w", err)
	}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if i, ok := index[t.PlanID]; ok {
			plans[i].Training = append(plans[i].Training, t)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("plan training: %w", err)
	}

	rows, err = r.repos.DB.Query(ctx, `
		SELECT id, plan_id, kind, title, url, image IS NOT NULL, created_at
		FROM plan_resources
		WHERE workspace_id = $1 AND plan_id = ANY($2)
		ORDER BY created_at, id
	`, workspaceID, ids)
	if err != nil {
		return nil, fmt.Errorf("plan resources: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var res domain.PlanResource
		if err := rows.Scan(&res.ID, &res.PlanID, &res.Kind, &res.Title, &res.URL, &res.HasImage, &res.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan plan resource: %w", err)
		}
		if i, ok := index[res.PlanID]; ok {
			plans[i].Resources = append(plans[i].Resources, res)
		}
	}
	return plans, rows.Err()
}

func (r *performanceRepository) OpenPlans(ctx context.Context, workspaceID int) (map[int]int, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT staff_id, count(*) FROM improvement_plans
		WHERE workspace_id = $1 AND status = 'open'
		GROUP BY staff_id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("open plans: %w", err)
	}
	defer rows.Close()
	out := map[int]int{}
	for rows.Next() {
		var id, n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("scan open plans: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}

func (r *performanceRepository) ClosePlan(ctx context.Context, workspaceID, planID int, outcome string, at time.Time) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE improvement_plans SET status = 'closed', outcome = $3, closed_at = $4
		WHERE workspace_id = $1 AND id = $2 AND status = 'open'
	`, workspaceID, planID, outcome, at)
	if err != nil {
		return fmt.Errorf("close plan: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *performanceRepository) AddResource(ctx context.Context, workspaceID int, res domain.PlanResource, image []byte) (domain.PlanResource, error) {
	var img any
	if len(image) > 0 {
		img = image
	}
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO plan_resources (workspace_id, plan_id, kind, title, url, image)
		SELECT $1, p.id, $3, $4, $5, $6 FROM improvement_plans p
		WHERE p.id = $2 AND p.workspace_id = $1
		RETURNING id, created_at
	`, workspaceID, res.PlanID, res.Kind, res.Title, res.URL, img).Scan(&res.ID, &res.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.PlanResource{}, ErrNotFound
	}
	if err != nil {
		return domain.PlanResource{}, fmt.Errorf("add plan resource: %w", err)
	}
	res.HasImage = len(image) > 0
	return res, nil
}

func (r *performanceRepository) ResourceImage(ctx context.Context, workspaceID, resourceID int) ([]byte, time.Time, error) {
	var data []byte
	var at time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT image, created_at FROM plan_resources
		WHERE workspace_id = $1 AND id = $2 AND image IS NOT NULL
	`, workspaceID, resourceID).Scan(&data, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, ErrNotFound
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("resource image: %w", err)
	}
	return data, at, nil
}

func (r *performanceRepository) SetPhoto(ctx context.Context, workspaceID, staffID int, data []byte) (time.Time, error) {
	var at time.Time
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO staff_photos (staff_id, workspace_id, data)
		SELECT s.id, s.workspace_id, $3 FROM staff s WHERE s.id = $2 AND s.workspace_id = $1
		ON CONFLICT (staff_id) DO UPDATE SET data = EXCLUDED.data, updated_at = NOW()
		RETURNING updated_at
	`, workspaceID, staffID, data).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("set staff photo: %w", err)
	}
	return at, nil
}

func (r *performanceRepository) Photo(ctx context.Context, workspaceID, staffID int) ([]byte, time.Time, error) {
	var data []byte
	var at time.Time
	err := r.repos.DB.QueryRow(ctx, `
		SELECT data, updated_at FROM staff_photos WHERE workspace_id = $1 AND staff_id = $2
	`, workspaceID, staffID).Scan(&data, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, ErrNotFound
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("staff photo: %w", err)
	}
	return data, at, nil
}

func (r *performanceRepository) PhotoVersions(ctx context.Context, workspaceID int) (map[int]time.Time, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT staff_id, updated_at FROM staff_photos WHERE workspace_id = $1
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("photo versions: %w", err)
	}
	defer rows.Close()
	out := map[int]time.Time{}
	for rows.Next() {
		var id int
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("scan photo versions: %w", err)
		}
		out[id] = at
	}
	return out, rows.Err()
}
