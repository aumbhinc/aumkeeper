package repository

// Job applications (#467): one shareable link per business, applications
// from people with no account, and the decision made on each. Everything a
// manager reads or changes is limited to the workspace passed in; the
// caller checks that the person may manage the team.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// HiringPage is a business's application link and what it offers.
type HiringPage struct {
	WorkspaceID  int
	BusinessName string
	Code         string
	Open         bool
	Positions    string // one per line; empty for any job
	Intro        string
}

const hiringPageColumns = `h.workspace_id, w.name, h.code, h.open, h.positions, h.intro
	FROM hiring_pages h JOIN workspaces w ON w.id = h.workspace_id`

func scanHiringPage(row pgx.Row) (HiringPage, error) {
	var p HiringPage
	err := row.Scan(&p.WorkspaceID, &p.BusinessName, &p.Code, &p.Open, &p.Positions, &p.Intro)
	return p, err
}

// PublicHiringPage finds the page behind a link, open or closed.
// pgx.ErrNoRows means there is none.
func PublicHiringPage(ctx context.Context, db CommerceDB, code string) (HiringPage, error) {
	return scanHiringPage(db.QueryRow(ctx, `SELECT `+hiringPageColumns+` WHERE h.code = $1`, code))
}

// WorkspaceHiringPage returns the business's own page; pgx.ErrNoRows means
// it hasn't made one.
func WorkspaceHiringPage(ctx context.Context, db CommerceDB, workspaceID int) (HiringPage, error) {
	return scanHiringPage(db.QueryRow(ctx, `SELECT `+hiringPageColumns+` WHERE h.workspace_id = $1`, workspaceID))
}

// SaveHiringPage creates or changes a business's page. p.Code is used only
// the first time, so a link that was already shared keeps working.
func SaveHiringPage(ctx context.Context, db CommerceDB, p HiringPage) error {
	if p.WorkspaceID <= 0 {
		return errors.New("invalid hiring page")
	}
	_, err := db.Exec(ctx, `
		INSERT INTO hiring_pages (workspace_id, code, open, positions, intro) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (workspace_id) DO UPDATE
		SET open = EXCLUDED.open, positions = EXCLUDED.positions, intro = EXCLUDED.intro, updated_at = now()`,
		p.WorkspaceID, p.Code, p.Open, p.Positions, p.Intro)
	return err
}

// JobApplication is one person's application.
type JobApplication struct {
	ID           int64
	WorkspaceID  int
	FirstName    string
	LastName     string
	Email        string
	Phone        string
	Position     string
	Availability string
	Experience   string
	Token        string // from the form; the same token is stored once
	Status       string
	Note         string
	StaffID      int // the staff record made by Hire, 0 for none
	CreatedAt    time.Time
}

// ApplicationCaps limit applications in the last hour: per business and per
// email or phone number. 0 is no limit.
type ApplicationCaps struct {
	PerBusinessPerHour int
	PerContactPerHour  int
}

// ErrApplicationLimit means too many applications came in the last hour.
var ErrApplicationLimit = errors.New("too many job applications")

// ErrHiringClosed means the business stopped taking applications.
var ErrHiringClosed = errors.New("not taking applications")

// CreateJobApplication stores an application, already validated. repeat is
// true when this form was already sent; nothing new is stored then.
func CreateJobApplication(ctx context.Context, db CommerceDB, in JobApplication, caps ApplicationCaps) (id int64, repeat bool, err error) {
	if in.WorkspaceID <= 0 || in.Token == "" {
		return 0, false, errors.New("invalid job application")
	}
	existing := func() error {
		return db.QueryRow(ctx, `SELECT id FROM job_applications WHERE workspace_id = $1 AND token = $2`, in.WorkspaceID, in.Token).Scan(&id)
	}
	if err = existing(); err == nil {
		return id, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, false, err
	}
	var business, contact int
	if err = db.QueryRow(ctx, `
		SELECT count(*), count(*) FILTER (WHERE ($2::text <> '' AND lower(email) = lower($2::text)) OR ($3::text <> '' AND phone = $3::text))
		FROM job_applications WHERE workspace_id = $1 AND created_at > now() - interval '1 hour'`,
		in.WorkspaceID, in.Email, in.Phone).Scan(&business, &contact); err != nil {
		return 0, false, err
	}
	if (caps.PerBusinessPerHour > 0 && business >= caps.PerBusinessPerHour) || (caps.PerContactPerHour > 0 && contact >= caps.PerContactPerHour) {
		return 0, false, ErrApplicationLimit
	}
	// Reading the page again here refuses an application sent just after
	// the owner closed it. ON CONFLICT covers two sends racing.
	err = db.QueryRow(ctx, `
		INSERT INTO job_applications (workspace_id, first_name, last_name, email, phone, position, availability, experience, token)
		SELECT h.workspace_id, $2, $3, $4, $5, $6, $7, $8, $9 FROM hiring_pages h WHERE h.workspace_id = $1 AND h.open
		ON CONFLICT ON CONSTRAINT job_applications_once DO NOTHING
		RETURNING id`, in.WorkspaceID, in.FirstName, in.LastName, in.Email, in.Phone, in.Position,
		in.Availability, in.Experience, in.Token).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, false, err
	}
	if err = existing(); errors.Is(err, pgx.ErrNoRows) {
		return 0, false, ErrHiringClosed
	}
	return id, err == nil, err
}

const jobApplicationColumns = `id, workspace_id, first_name, last_name, email, phone, position, availability, experience,
	status, note, COALESCE(staff_id, 0), created_at FROM job_applications`

func scanJobApplication(row pgx.Row) (JobApplication, error) {
	var a JobApplication
	err := row.Scan(&a.ID, &a.WorkspaceID, &a.FirstName, &a.LastName, &a.Email, &a.Phone, &a.Position, &a.Availability,
		&a.Experience, &a.Status, &a.Note, &a.StaffID, &a.CreatedAt)
	return a, err
}

// JobApplicationsPage is the most applications one list shows.
const JobApplicationsPage = 200

// ListJobApplications returns a workspace's applications with one of these
// statuses, new ones first, then newest first. At most JobApplicationsPage.
func ListJobApplications(ctx context.Context, db CommerceDB, workspaceID int, statuses []string) ([]JobApplication, error) {
	rows, err := db.Query(ctx, `SELECT `+jobApplicationColumns+`
		WHERE workspace_id = $1 AND status = ANY($2::text[])
		ORDER BY (status = 'new') DESC, created_at DESC, id DESC LIMIT $3`, workspaceID, statuses, JobApplicationsPage)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []JobApplication
	for rows.Next() {
		a, err := scanJobApplication(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetJobApplication returns one application; pgx.ErrNoRows when it isn't in
// the workspace.
func GetJobApplication(ctx context.Context, db CommerceDB, workspaceID int, id int64) (JobApplication, error) {
	return scanJobApplication(db.QueryRow(ctx, `SELECT `+jobApplicationColumns+` WHERE workspace_id = $1 AND id = $2`, workspaceID, id))
}

// CountJobApplications counts a workspace's applications by status.
func CountJobApplications(ctx context.Context, db CommerceDB, workspaceID int) (map[string]int, error) {
	rows, err := db.Query(ctx, `SELECT status, count(*) FROM job_applications WHERE workspace_id = $1 GROUP BY status`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, err
		}
		out[status] = n
	}
	return out, rows.Err()
}

// SetJobApplicationStatus moves an application to new, interview or
// declined. Someone already hired stays hired: pgx.ErrNoRows.
func SetJobApplicationStatus(ctx context.Context, db CommerceDB, workspaceID int, id int64, status string) error {
	if status != "new" && status != "interview" && status != "declined" {
		return fmt.Errorf("invalid application status %q", status)
	}
	return oneApplication(db.Exec(ctx, `UPDATE job_applications SET status = $3, updated_at = now()
		WHERE workspace_id = $1 AND id = $2 AND status <> 'hired'`, workspaceID, id, status))
}

// SetJobApplicationNote saves the manager's note.
func SetJobApplicationNote(ctx context.Context, db CommerceDB, workspaceID int, id int64, note string) error {
	return oneApplication(db.Exec(ctx, `UPDATE job_applications SET note = $3, updated_at = now()
		WHERE workspace_id = $1 AND id = $2`, workspaceID, id, note))
}

// MarkJobApplicationHired links the application to the staff record made
// for it. Both must be in the workspace.
func MarkJobApplicationHired(ctx context.Context, db CommerceDB, workspaceID int, id int64, staffID int) error {
	return oneApplication(db.Exec(ctx, `UPDATE job_applications a SET status = 'hired', staff_id = s.id, updated_at = now()
		FROM staff s WHERE a.workspace_id = $1 AND a.id = $2 AND s.id = $3 AND s.workspace_id = a.workspace_id`, workspaceID, id, staffID))
}

// DeleteJobApplication removes an application for good. The staff record of
// someone hired stays.
func DeleteJobApplication(ctx context.Context, db CommerceDB, workspaceID int, id int64) error {
	return oneApplication(db.Exec(ctx, `DELETE FROM job_applications WHERE workspace_id = $1 AND id = $2`, workspaceID, id))
}

func oneApplication(tag interface{ RowsAffected() int64 }, err error) error {
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}
