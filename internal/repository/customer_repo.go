package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgconn"
)

type CustomerRepository interface {
	Create(ctx context.Context, c domain.Customer) (domain.Customer, error)
	// List returns a workspace's customers ordered by name.
	List(ctx context.Context, workspaceID int) ([]domain.Customer, error)
}

type customerRepository struct {
	repos *Repositories
}

func NewCustomerRepository(r *Repositories) CustomerRepository {
	return &customerRepository{repos: r}
}

func (r *customerRepository) Create(ctx context.Context, c domain.Customer) (domain.Customer, error) {
	err := r.repos.DB.QueryRow(ctx, `
		INSERT INTO customers (
			workspace_id, first_name, last_name, company, email, phone_number,
			street_address, city, state, zip_code, notes, status
		)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
		RETURNING id, created_at, updated_at
	`,
		c.WorkspaceID, c.FirstName, c.LastName, c.Company, c.Email, c.PhoneNumber,
		c.Street, c.City, c.State, c.ZipCode, c.Notes, c.Status,
	).Scan(&c.ID, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return domain.Customer{}, ErrDuplicate
		}
		return domain.Customer{}, fmt.Errorf("create customer: %w", err)
	}
	return c, nil
}

func (r *customerRepository) List(ctx context.Context, workspaceID int) ([]domain.Customer, error) {
	rows, err := r.repos.DB.Query(ctx, `
		SELECT id, workspace_id, first_name, last_name, company, email,
		       phone_number, street_address, city, state, zip_code, notes,
		       status, created_at, updated_at
		FROM customers
		WHERE workspace_id = $1
		ORDER BY lower(COALESCE(NULLIF(last_name, ''), company)), lower(first_name), id
	`, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list customers: %w", err)
	}
	defer rows.Close()

	var out []domain.Customer
	for rows.Next() {
		var c domain.Customer
		if err := rows.Scan(
			&c.ID, &c.WorkspaceID, &c.FirstName, &c.LastName, &c.Company, &c.Email,
			&c.PhoneNumber, &c.Street, &c.City, &c.State, &c.ZipCode, &c.Notes,
			&c.Status, &c.CreatedAt, &c.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan customer: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
