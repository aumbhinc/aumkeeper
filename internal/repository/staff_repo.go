package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type StaffRepository interface {
	Create(
		ctx context.Context,
		staff domain.Staff,
	) (domain.Staff, error)

	// List returns a workspace's staff for directory views. It
	// deliberately does not select SSN or other payroll fields.
	List(ctx context.Context, workspaceID int) ([]domain.Staff, error)

	// Get returns one staff member of a workspace, with payroll fields
	// but without the encrypted SSN (SSNLast4 is set instead). It returns
	// ErrNotFound if the ID is not in that workspace.
	Get(ctx context.Context, workspaceID, id int) (domain.Staff, error)

	// Update saves staff's editable fields. The SSN is replaced only when
	// staff.SSN is set; otherwise the stored one is kept.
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
			ssn,
			ssn_last4,
			tax_file_status,
			dependents_claimed,
			wage,
			payment_frequency,
			notes,
			status
		)
		VALUES (
			$1,$2,$3,$4,$5,$6,$7,$8,$9,
			$10,$11,$12,$13,$14,$15,$16,
			$17,$18,$19,$20
		)
		RETURNING id, created_at, updated_at;
	`

	err := r.repos.DB.QueryRow(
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

		nullIfEmpty(staff.SSN),
		nullIfEmpty(staff.SSNLast4),
		staff.TaxFileStatus,
		staff.DependentClaims,

		staff.Wage,
		staff.PaymentFrequency,

		staff.Comments,

		staff.Status,
	).Scan(
		&staff.ID,
		&staff.CreatedAt,
		&staff.UpdatedAt,
	)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Staff{}, ErrDuplicate
		}
		return domain.Staff{}, fmt.Errorf("create staff: %w", err)
	}

	return staff, nil
}

// ErrDuplicate is returned when a unique field (such as email) already exists.
var ErrDuplicate = errors.New("duplicate record")

func (r *staffRepository) List(ctx context.Context, workspaceID int) ([]domain.Staff, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, COALESCE(employee_code, ''), first_name,
		       COALESCE(middle_name, ''), last_name, job_role, email,
		       COALESCE(phone_number, ''), status, created_at, updated_at
		FROM staff
		WHERE workspace_id = $1
		ORDER BY last_name, first_name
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
			&s.Status, &s.CreatedAt, &s.UpdatedAt,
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
	COALESCE(ssn_last4, ''), tax_file_status, COALESCE(dependents_claimed, 0),
	COALESCE(wage, 0)::float8, COALESCE(payment_frequency, ''),
	COALESCE(notes, ''), status, created_at, updated_at`

func scanStaff(row interface{ Scan(...any) error }) (domain.Staff, error) {
	var s domain.Staff
	err := row.Scan(
		&s.ID, &s.WorkspaceID, &s.EmployeeCode, &s.FirstName,
		&s.MiddleName, &s.LastName, &s.Role, &s.Email,
		&s.PhoneNumber, &s.Street,
		&s.City, &s.State, &s.ZipCode,
		&s.SSNLast4, &s.TaxFileStatus, &s.DependentClaims,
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
	// $19 = false keeps the stored SSN and last four digits.
	row := r.repos.DB.QueryRow(ctx, `
		UPDATE staff SET
			first_name = $3, middle_name = $4, last_name = $5, job_role = $6,
			email = $7, phone_number = $8, street_address = $9, city = $10,
			state = $11, zip_code = $12, dependents_claimed = $13, wage = $14,
			payment_frequency = $15, notes = $16, status = $17,
			ssn = CASE WHEN $19 THEN $18 ELSE ssn END,
			ssn_last4 = CASE WHEN $19 THEN $20 ELSE ssn_last4 END,
			updated_at = NOW()
		WHERE workspace_id = $1 AND id = $2
		RETURNING `+staffColumns,
		s.WorkspaceID, s.ID,
		s.FirstName, nullIfEmpty(s.MiddleName), s.LastName, s.Role,
		s.Email, nullIfEmpty(s.PhoneNumber), nullIfEmpty(s.Street), nullIfEmpty(s.City),
		nullIfEmpty(s.State), nullIfEmpty(s.ZipCode), s.DependentClaims, s.Wage,
		nullIfEmpty(s.PaymentFrequency), nullIfEmpty(s.Comments), s.Status,
		nullIfEmpty(s.SSN), s.SSN != "", nullIfEmpty(s.SSNLast4),
	)
	updated, err := scanStaff(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Staff{}, ErrNotFound
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Staff{}, ErrDuplicate
		}
		return domain.Staff{}, fmt.Errorf("update staff: %w", err)
	}
	return updated, nil
}

func (r *staffRepository) Delete(ctx context.Context, workspaceID, id int) error {
	// One statement, so a shift clocked in at the same moment cannot slip
	// between the check and the delete and be removed by the cascade.
	tag, err := r.repos.DB.Exec(ctx, `
		DELETE FROM staff
		WHERE workspace_id = $1 AND id = $2
		  AND NOT EXISTS (SELECT 1 FROM time_entries WHERE staff_id = $2)`,
		workspaceID, id)
	if err != nil {
		return fmt.Errorf("delete staff: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := r.repos.DB.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM staff WHERE workspace_id = $1 AND id = $2)`,
		workspaceID, id).Scan(&exists); err != nil {
		return fmt.Errorf("delete staff: %w", err)
	}
	if exists {
		return ErrHasTimeEntries
	}
	return ErrNotFound
}

// EncryptPlainSSNs encrypts SSNs saved before encryption existed, using
// seal, and fills in their last four digits. It returns how many rows it
// changed. Safe to run on every start: encrypted rows are skipped.
func EncryptPlainSSNs(
	ctx context.Context,
	r *Repositories,
	isSealed func(string) bool,
	seal func(string) (string, error),
	last4 func(string) string,
) (int, error) {
	rows, err := r.DB.Query(ctx, `SELECT id, ssn FROM staff WHERE ssn IS NOT NULL`)
	if err != nil {
		return 0, fmt.Errorf("find plain SSNs: %w", err)
	}
	type plain struct {
		id  int
		ssn string
	}
	var todo []plain
	for rows.Next() {
		var p plain
		if err := rows.Scan(&p.id, &p.ssn); err != nil {
			rows.Close()
			return 0, err
		}
		if !isSealed(p.ssn) {
			todo = append(todo, p)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	for _, p := range todo {
		var sealed, l4 any // NULL for a blank SSN
		if strings.TrimSpace(p.ssn) != "" {
			s, err := seal(p.ssn)
			if err != nil {
				return 0, err
			}
			sealed, l4 = s, last4(p.ssn)
		}
		// "AND ssn = $4" skips a row changed since it was read.
		if _, err := r.DB.Exec(ctx,
			`UPDATE staff SET ssn = $2, ssn_last4 = $3 WHERE id = $1 AND ssn = $4`,
			p.id, sealed, l4, p.ssn); err != nil {
			return 0, fmt.Errorf("encrypt SSN of staff %d: %w", p.id, err)
		}
	}
	return len(todo), nil
}

// nullIfEmpty stores "" as NULL.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}
