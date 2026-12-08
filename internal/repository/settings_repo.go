package repository

import (
	"context"
	"errors"
	"fmt"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

type SettingsRepository interface {
	// Get returns a workspace's settings; ErrNotFound if it doesn't exist.
	Get(ctx context.Context, workspaceID int) (domain.WorkspaceSettings, error)
	// Update saves a workspace's settings; ErrNotFound if it doesn't exist.
	Update(ctx context.Context, s domain.WorkspaceSettings) error
}

type settingsRepository struct {
	repos *Repositories
}

func NewSettingsRepository(r *Repositories) SettingsRepository {
	return &settingsRepository{repos: r}
}

func (r *settingsRepository) Get(ctx context.Context, workspaceID int) (domain.WorkspaceSettings, error) {
	s := domain.WorkspaceSettings{WorkspaceID: workspaceID}
	err := r.repos.DB.QueryRow(ctx, `
		SELECT name, industry, team_size, street_address, city, state, zip_code,
		       phone_number, email, invoice_terms_days
		FROM workspaces WHERE id = $1
	`, workspaceID).Scan(&s.Name, &s.Industry, &s.TeamSize, &s.Street, &s.City, &s.State,
		&s.ZipCode, &s.PhoneNumber, &s.Email, &s.InvoiceTermsDays)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.WorkspaceSettings{}, ErrNotFound
	}
	if err != nil {
		return domain.WorkspaceSettings{}, fmt.Errorf("get settings: %w", err)
	}
	return s, nil
}

func (r *settingsRepository) Update(ctx context.Context, s domain.WorkspaceSettings) error {
	tag, err := r.repos.DB.Exec(ctx, `
		UPDATE workspaces SET
			name = $2, industry = $3, team_size = $4, street_address = $5, city = $6,
			state = $7, zip_code = $8, phone_number = $9, email = $10,
			invoice_terms_days = $11, updated_at = NOW()
		WHERE id = $1
	`, s.WorkspaceID, s.Name, s.Industry, s.TeamSize, s.Street, s.City, s.State,
		s.ZipCode, s.PhoneNumber, s.Email, s.InvoiceTermsDays)
	if err != nil {
		return fmt.Errorf("update settings: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
