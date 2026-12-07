package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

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

	// PayRates returns each staff member's wage and pay frequency, keyed
	// by staff ID, for labor cost figures. It selects no other payroll
	// or identity fields.
	PayRates(ctx context.Context, workspaceID int) (map[int]domain.PayRate, error)
}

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
			$17,$18,$19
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

		staff.SSN,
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

func (r *staffRepository) PayRates(ctx context.Context, workspaceID int) (map[int]domain.PayRate, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, COALESCE(wage, 0)::float8, COALESCE(payment_frequency, ''), status
		FROM staff
		WHERE workspace_id = $1
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list pay rates: %w", err)
	}
	defer rows.Close()

	out := map[int]domain.PayRate{}
	for rows.Next() {
		var p domain.PayRate
		if err := rows.Scan(&p.StaffID, &p.Wage, &p.Frequency, &p.Status); err != nil {
			return nil, fmt.Errorf("scan pay rate: %w", err)
		}
		out[p.StaffID] = p
	}
	return out, rows.Err()
}
