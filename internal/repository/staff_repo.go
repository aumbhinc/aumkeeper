package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type StaffRepository interface {
	// Create saves a new staff member. With staff.RequestKey set, a repeat
	// of the same key returns the first record and adds nothing.
	Create(
		ctx context.Context,
		staff domain.Staff,
	) (domain.Staff, error)

	// List returns a workspace's staff for directory views. It
	// deliberately does not select payroll fields, only whether pay is
	// still to be set.
	List(ctx context.Context, workspaceID int) ([]domain.Staff, error)

	// Get returns a staff member with payroll fields. The ID must belong
	// to the supplied workspace.
	Get(ctx context.Context, workspaceID, id int) (domain.Staff, error)

	// Update saves staff's editable fields.
	Update(ctx context.Context, staff domain.Staff) (domain.Staff, error)

	// Delete removes a staff member. It returns ErrHasTimeEntries rather
	// than delete time clock history, which payroll depends on.
	Delete(ctx context.Context, workspaceID, id int) error
}

// ErrHasTimeEntries is returned by Delete for staff with time clock history.
var ErrHasTimeEntries = errors.New("staff member has time entries")

type staffRepository struct {
	repos *Repositories
}

func NewStaffRepository(r *Repositories) StaffRepository {
	return &staffRepository{
		repos: r,
	}
}

func (r *staffRepository) Create(
	ctx context.Context,
	staff domain.Staff,
) (domain.Staff, error) {

	query := `
		INSERT INTO staff (
			workspace_id,
			employee_code,
			first_name,
			middle_name,
			last_name,
			job_role,
			email,
			phone_number,
			street_address,
			city,
			state,
			zip_code,
			tax_file_status,
			dependents_claimed,
			wage,
			payment_frequency,
			notes,
			status,
			request_key
		)
		VALUES (
			$1,$2,$3,$4,$5,$6,$7,$8,$9,
			$10,$11,$12,$13,$14,$15,$16,
			$17,$18,$19
		)
		RETURNING id, created_at, updated_at;
	`

	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Staff{}, err
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(
		ctx,
		query,

		staff.WorkspaceID,
		staff.EmployeeCode,

		staff.FirstName,
		staff.MiddleName,
		staff.LastName,

		staff.Role,

		staff.Email,
		staff.PhoneNumber,

		staff.Street,
		staff.City,
		staff.State,
		staff.ZipCode,

		staff.TaxFileStatus,
		staff.DependentClaims,

		staff.Wage,
		staff.PaymentFrequency,

		staff.Comments,

		staff.Status,
		nullIfEmpty(staff.RequestKey),
	).Scan(
		&staff.ID,
		&staff.CreatedAt,
		&staff.UpdatedAt,
	)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			// A repeat trips over its own key or its own email, so look
			// for the first record before calling it a duplicate. Roll
			// back first: the failed transaction can't be read from.
			_ = tx.Rollback(ctx)
			return r.byRequestKey(ctx, staff.WorkspaceID, staff.RequestKey)
		}
		return domain.Staff{}, fmt.Errorf("create staff: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return domain.Staff{}, err
	}
	return staff, nil
}

// byRequestKey returns the staff member the form key already added, or
// ErrDuplicate when it added none.
func (r *staffRepository) byRequestKey(ctx context.Context, workspaceID int, key string) (domain.Staff, error) {
	if key == "" {
		return domain.Staff{}, ErrDuplicate
	}
	s, err := scanStaff(r.repos.DB.QueryRow(ctx,
		`SELECT `+staffColumns+` FROM staff WHERE workspace_id = $1 AND request_key = $2`,
		workspaceID, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Staff{}, ErrDuplicate
	}
	if err != nil {
		return domain.Staff{}, fmt.Errorf("staff by form key: %w", err)
	}
	return s, nil
}

// ErrDuplicate is returned when a unique field (such as email) already exists.
var ErrDuplicate = errors.New("duplicate record")

func (r *staffRepository) List(ctx context.Context, workspaceID int) ([]domain.Staff, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, COALESCE(employee_code, ''), first_name,
		       COALESCE(middle_name, ''), last_name, job_role, email,
		       COALESCE(phone_number, ''), status, created_at, updated_at,
		       COALESCE(wage, 0) <= 0 OR COALESCE(payment_frequency, '') = '', COALESCE(user_id, 0),
		       EXISTS (SELECT 1 FROM workspace_members m JOIN users u ON u.id = m.user_id
		               WHERE m.workspace_id = staff.workspace_id
		                 AND (m.user_id = staff.user_id OR staff.email <> '' AND lower(u.email) = lower(staff.email))),
		       staff.email <> '' AND EXISTS (SELECT 1 FROM invitations i
		               WHERE i.workspace_id = staff.workspace_id AND lower(i.email) = lower(staff.email)
		                 AND i.accepted_at IS NULL AND i.expires_at > NOW())
		FROM staff
		WHERE workspace_id = $1
		ORDER BY COALESCE(NULLIF(last_name, ''), first_name), first_name, id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list staff: %w", err)
	}
	defer rows.Close()

	var out []domain.Staff
	for rows.Next() {
		var s domain.Staff
		if err := rows.Scan(
			&s.ID, &s.WorkspaceID, &s.EmployeeCode, &s.FirstName, &s.MiddleName,
			&s.LastName, &s.Role, &s.Email, &s.PhoneNumber,
			&s.Status, &s.CreatedAt, &s.UpdatedAt, &s.PayMissing, &s.UserID,
			&s.CanSignIn, &s.Invited,
		); err != nil {
			return nil, fmt.Errorf("scan staff: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// staffColumns are the columns Get scans, in scanStaff's order.
const staffColumns = `
	id, workspace_id, COALESCE(employee_code, ''), first_name,
	COALESCE(middle_name, ''), last_name, job_role, email,
	COALESCE(phone_number, ''), COALESCE(street_address, ''),
	COALESCE(city, ''), COALESCE(state, ''), COALESCE(zip_code, ''),
	tax_file_status, COALESCE(dependents_claimed, 0),
	COALESCE(wage, 0)::float8, COALESCE(payment_frequency, ''),
	COALESCE(notes, ''), status, created_at, updated_at`

func scanStaff(row interface{ Scan(...any) error }) (domain.Staff, error) {
	var s domain.Staff
	err := row.Scan(
		&s.ID, &s.WorkspaceID, &s.EmployeeCode, &s.FirstName,
		&s.MiddleName, &s.LastName, &s.Role, &s.Email,
		&s.PhoneNumber, &s.Street,
		&s.City, &s.State, &s.ZipCode,
		&s.TaxFileStatus, &s.DependentClaims,
		&s.Wage, &s.PaymentFrequency,
		&s.Comments, &s.Status, &s.CreatedAt, &s.UpdatedAt,
	)
	return s, err
}

func (r *staffRepository) Get(ctx context.Context, workspaceID, id int) (domain.Staff, error) {
	s, err := scanStaff(r.repos.DB.QueryRow(ctx,
		`SELECT `+staffColumns+` FROM staff WHERE workspace_id = $1 AND id = $2`,
		workspaceID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Staff{}, ErrNotFound
	}
	if err != nil {
		return domain.Staff{}, fmt.Errorf("get staff: %w", err)
	}
	return s, nil
}

func (r *staffRepository) Update(ctx context.Context, s domain.Staff) (domain.Staff, error) {
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return domain.Staff{}, err
	}
	defer tx.Rollback(ctx)
	// The version the form was opened with: a save since then wins (#1545).
	var opened *time.Time
	if !s.OpenedVersion.IsZero() {
		opened = &s.OpenedVersion
	}
	row := tx.QueryRow(ctx, `
		UPDATE staff SET
			first_name = $3, middle_name = $4, last_name = $5, job_role = $6,
			email = $7, phone_number = $8, street_address = $9, city = $10,
			state = $11, zip_code = $12, dependents_claimed = $13, wage = $14,
			payment_frequency = $15, notes = $16, status = $17,
			updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2 AND ($18::timestamptz IS NULL OR updated_at = $18)
		RETURNING `+staffColumns,
		s.WorkspaceID, s.ID,
		s.FirstName, nullIfEmpty(s.MiddleName), s.LastName, s.Role,
		s.Email, nullIfEmpty(s.PhoneNumber), nullIfEmpty(s.Street), nullIfEmpty(s.City),
		nullIfEmpty(s.State), nullIfEmpty(s.ZipCode), s.DependentClaims, s.Wage,
		nullIfEmpty(s.PaymentFrequency), nullIfEmpty(s.Comments), s.Status, opened,
	)
	updated, err := scanStaff(row)
	if errors.Is(err, pgx.ErrNoRows) {
		if opened != nil {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM staff WHERE workspace_id = $1 AND id = $2)`,
				s.WorkspaceID, s.ID).Scan(&exists); err != nil {
				return domain.Staff{}, fmt.Errorf("update staff: %w", err)
			}
			if exists {
				return domain.Staff{}, ErrEditConflict
			}
		}
		return domain.Staff{}, ErrNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Staff{}, ErrDuplicate
		}
		return domain.Staff{}, fmt.Errorf("update staff: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Staff{}, err
	}
	return updated, nil
}

func (r *staffRepository) Delete(ctx context.Context, workspaceID, id int) error {
	// One statement, so a shift clocked in at the same moment cannot slip
	// between the check and the delete and be removed by the cascade.
	tx, err := r.repos.beginAudited(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		DELETE FROM staff
		WHERE workspace_id = $1 AND id = $2
		  AND NOT EXISTS (SELECT 1 FROM time_entries WHERE staff_id = $2)`,
		workspaceID, id)
	if err != nil {
		return fmt.Errorf("delete staff: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return tx.Commit(ctx)
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM staff WHERE workspace_id = $1 AND id = $2)`,
		workspaceID, id).Scan(&exists); err != nil {
		return fmt.Errorf("delete staff: %w", err)
	}
	if exists {
		return ErrHasTimeEntries
	}
	return ErrNotFound
}

// nullIfEmpty stores "" as NULL.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
