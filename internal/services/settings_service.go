package services

import (
	"context"
	"errors"
	"net/mail"
	"strconv"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// MaxInvoiceTermsDays is the longest payment term a workspace can set.
const MaxInvoiceTermsDays = 365

// ErrSettingsForbidden: only owners and admins can change settings.
var ErrSettingsForbidden = errors.New("only owners and admins can change settings")

type SettingsService struct {
	repo repository.SettingsRepository
}

func NewSettingsService(repo repository.SettingsRepository) *SettingsService {
	return &SettingsService{repo: repo}
}

// SettingsInput is the settings form as submitted.
type SettingsInput struct {
	Name, Industry, TeamSize             string
	Street, City, State, ZipCode         string
	PhoneNumber, Email, InvoiceTermsDays string
}

// Settings returns a workspace's settings.
func (s *SettingsService) Settings(ctx context.Context, workspaceID int) (domain.WorkspaceSettings, error) {
	if workspaceID <= 0 {
		return domain.WorkspaceSettings{}, ErrNoWorkspace
	}
	return s.repo.Get(ctx, workspaceID)
}

// InvoiceTermsDays is how many days after issue a workspace's invoices are
// due. Used by InvoiceService.
func (s *SettingsService) InvoiceTermsDays(ctx context.Context, workspaceID int) (int, error) {
	ws, err := s.Settings(ctx, workspaceID)
	if err != nil {
		return 0, err
	}
	return ws.InvoiceTermsDays, nil
}

// Save validates and stores the settings for the account's workspace.
// Field errors are keyed by form field name; ErrSettingsForbidden unless
// the account is an owner or admin.
func (s *SettingsService) Save(ctx context.Context, acct domain.Account, in SettingsInput) (domain.WorkspaceSettings, map[string]string, error) {
	if acct.Workspace == nil {
		return domain.WorkspaceSettings{}, nil, ErrNoWorkspace
	}
	if !acct.CanManageTeam() {
		return domain.WorkspaceSettings{}, nil, ErrSettingsForbidden
	}
	ws, errs := ValidateSettings(in)
	if len(errs) > 0 {
		return ws, errs, nil
	}
	ws.WorkspaceID = acct.Workspace.ID
	return ws, nil, s.repo.Update(ctx, ws)
}

// ValidateSettings trims and checks the settings form.
func ValidateSettings(in SettingsInput) (domain.WorkspaceSettings, map[string]string) {
	t := strings.TrimSpace
	ws := domain.WorkspaceSettings{
		Name: t(in.Name), Industry: t(in.Industry), TeamSize: t(in.TeamSize),
		Street: t(in.Street), City: t(in.City), State: t(in.State), ZipCode: t(in.ZipCode),
		PhoneNumber: t(in.PhoneNumber), Email: strings.ToLower(t(in.Email)),
	}
	errs := map[string]string{}

	switch n := utf8.RuneCountInString(ws.Name); {
	case n == 0:
		errs["name"] = "Enter your business name."
	case n > 120:
		errs["name"] = "Keep the business name under 120 characters."
	}
	if !contains(Industries, ws.Industry) {
		errs["industry"] = "Choose an industry."
	}
	if !contains(TeamSizes, ws.TeamSize) {
		errs["teamSize"] = "Choose a team size."
	}
	if !contains(USStates, ws.State) {
		errs["state"] = "Choose a state."
	}
	for field, v := range map[string]string{"street": ws.Street, "city": ws.City} {
		if utf8.RuneCountInString(v) > 200 {
			errs[field] = "Keep this under 200 characters."
		}
	}
	if utf8.RuneCountInString(ws.ZipCode) > 20 {
		errs["zipCode"] = "Keep the ZIP code under 20 characters."
	}
	if utf8.RuneCountInString(ws.PhoneNumber) > 40 {
		errs["phoneNumber"] = "Keep the phone number under 40 characters."
	}
	if ws.Email != "" {
		if a, err := mail.ParseAddress(ws.Email); err != nil || a.Address != ws.Email || len(ws.Email) > 254 {
			errs["email"] = "Enter a valid email address, or leave it blank."
		}
	}
	if n, err := strconv.Atoi(t(in.InvoiceTermsDays)); err != nil || n < 0 || n > MaxInvoiceTermsDays {
		errs["invoiceTermsDays"] = "Enter a whole number of days from 0 to 365."
	} else {
		ws.InvoiceTermsDays = n
	}
	return ws, errs
}
