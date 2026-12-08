package services

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeSettingsRepo struct {
	saved domain.WorkspaceSettings
	get   domain.WorkspaceSettings
	err   error
}

func (f *fakeSettingsRepo) Get(_ context.Context, ws int) (domain.WorkspaceSettings, error) {
	f.get.WorkspaceID = ws
	return f.get, f.err
}

func (f *fakeSettingsRepo) Update(_ context.Context, s domain.WorkspaceSettings) error {
	f.saved = s
	return f.err
}

func validSettings() SettingsInput {
	return SettingsInput{
		Name: "  Lone Star Bakery ", Industry: "Retail", TeamSize: "2–10",
		Street: "1 Main St", City: "Austin", State: "Texas", ZipCode: "78701",
		PhoneNumber: "555-0100", Email: " Hi@Bakery.CO ", InvoiceTermsDays: " 14 ",
	}
}

func TestSaveSettings(t *testing.T) {
	repo := &fakeSettingsRepo{}
	owner := domain.Account{Workspace: &domain.Workspace{ID: 7}, Role: domain.RoleOwner}
	ws, errs, err := NewSettingsService(repo).Save(context.Background(), owner, validSettings())
	if err != nil || len(errs) > 0 {
		t.Fatalf("err=%v errs=%v", err, errs)
	}
	want := domain.WorkspaceSettings{
		WorkspaceID: 7, Name: "Lone Star Bakery", Industry: "Retail", TeamSize: "2–10",
		Street: "1 Main St", City: "Austin", State: "Texas", ZipCode: "78701",
		PhoneNumber: "555-0100", Email: "hi@bakery.co", InvoiceTermsDays: 14,
	}
	if !reflect.DeepEqual(repo.saved, want) || !reflect.DeepEqual(ws, want) {
		t.Fatalf("saved %+v\nwant  %+v", repo.saved, want)
	}
}

func TestSaveSettingsPermissions(t *testing.T) {
	svc := NewSettingsService(&fakeSettingsRepo{})
	member := domain.Account{Workspace: &domain.Workspace{ID: 7}, Role: domain.RoleMember}
	if _, _, err := svc.Save(context.Background(), member, validSettings()); !errors.Is(err, ErrSettingsForbidden) {
		t.Fatalf("member: got %v", err)
	}
	if _, _, err := svc.Save(context.Background(), domain.Account{}, validSettings()); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("no workspace: got %v", err)
	}
	admin := domain.Account{Workspace: &domain.Workspace{ID: 7}, Role: domain.RoleAdmin}
	if _, _, err := svc.Save(context.Background(), admin, validSettings()); err != nil {
		t.Fatalf("admin: got %v", err)
	}
}

func TestValidateSettings(t *testing.T) {
	cases := map[string]func(*SettingsInput){
		"name":             func(in *SettingsInput) { in.Name = " " },
		"industry":         func(in *SettingsInput) { in.Industry = "Piracy" },
		"teamSize":         func(in *SettingsInput) { in.TeamSize = "" },
		"state":            func(in *SettingsInput) { in.State = "Ontario" },
		"email":            func(in *SettingsInput) { in.Email = "not an email" },
		"invoiceTermsDays": func(in *SettingsInput) { in.InvoiceTermsDays = "366" },
	}
	for field, mutate := range cases {
		in := validSettings()
		mutate(&in)
		if _, errs := ValidateSettings(in); errs[field] == "" || len(errs) != 1 {
			t.Errorf("%s: errs = %v", field, errs)
		}
	}
	for _, terms := range []string{"-1", "2.5", "", "net 30"} {
		in := validSettings()
		in.InvoiceTermsDays = terms
		if _, errs := ValidateSettings(in); errs["invoiceTermsDays"] == "" {
			t.Errorf("terms %q accepted", terms)
		}
	}
	in := validSettings()
	in.Email, in.InvoiceTermsDays = "", "0"
	if ws, errs := ValidateSettings(in); len(errs) > 0 || ws.InvoiceTermsDays != 0 {
		t.Errorf("blank email and 0 days should be fine: %v", errs)
	}
}

func TestInvoiceTermsDays(t *testing.T) {
	svc := NewSettingsService(&fakeSettingsRepo{get: domain.WorkspaceSettings{InvoiceTermsDays: 45}})
	if n, err := svc.InvoiceTermsDays(context.Background(), 3); err != nil || n != 45 {
		t.Fatalf("got %d, %v", n, err)
	}
	if _, err := svc.InvoiceTermsDays(context.Background(), 0); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("got %v", err)
	}
	svc = NewSettingsService(&fakeSettingsRepo{err: repository.ErrNotFound})
	if _, err := svc.InvoiceTermsDays(context.Background(), 3); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestContactLines(t *testing.T) {
	got := domain.WorkspaceSettings{Street: "1 Main St", City: "Austin", State: "Texas", ZipCode: "78701", Email: "hi@b.co"}.ContactLines()
	want := []string{"1 Main St", "Austin, Texas 78701", "hi@b.co"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := (domain.WorkspaceSettings{State: "Texas"}).ContactLines(); !reflect.DeepEqual(got, []string{"Texas"}) {
		t.Fatalf("state only: %q", got)
	}
}
