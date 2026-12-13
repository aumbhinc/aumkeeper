package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakeChecklists struct {
	count     int
	savedName string
	saved     []string
	tickDay   time.Time
	tickName  string
	missing   bool
}

func (f *fakeChecklists) ForDay(context.Context, int, time.Time) ([]domain.Checklist, error) {
	return nil, nil
}
func (f *fakeChecklists) Count(context.Context, int) (int, error) { return f.count, nil }
func (f *fakeChecklists) Save(_ context.Context, _, id int, name string, titles []string) (int, error) {
	if f.missing {
		return 0, repository.ErrNotFound
	}
	f.savedName, f.saved = name, titles
	return 7, nil
}
func (f *fakeChecklists) Archive(context.Context, int, int) error { return nil }
func (f *fakeChecklists) Handoff(context.Context, int, int, time.Time, string, int, string) (bool, error) {
	return true, nil
}
func (f *fakeChecklists) OpenHandoffs(context.Context, int) ([]domain.Handoff, error) {
	return nil, nil
}
func (f *fakeChecklists) ResolveHandoff(context.Context, int, int, int, string) error { return nil }
func (f *fakeChecklists) SetTick(_ context.Context, _, _ int, day time.Time, _ bool, _ int, name string) error {
	if f.missing {
		return repository.ErrNotFound
	}
	f.tickDay, f.tickName = day, name
	return nil
}

func TestChecklistLines(t *testing.T) {
	got := ChecklistLines("  Count the  drawer \n\n- Wipe counter\n• lights on\ncount the drawer\n[x] Lock up\r\n2. Xerox the price list\n")
	want := []string{"Count the drawer", "Wipe counter", "lights on", "Lock up", "Xerox the price list"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
}

func TestChecklistSaveRules(t *testing.T) {
	ctx := context.Background()
	ws := &domain.Workspace{ID: 1}
	owner := domain.Account{Workspace: ws, Role: domain.RoleOwner}
	member := domain.Account{Workspace: ws, Role: domain.RoleMember}
	f := &fakeChecklists{}
	s := NewChecklistService(f, nil)

	if _, err := s.Save(ctx, member, 0, "Opening", "Lights on"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("member save: %v", err)
	}
	if _, err := s.Save(ctx, owner, 0, "  ", "Lights on"); !errors.Is(err, ErrChecklistName) {
		t.Fatalf("blank name: %v", err)
	}
	if _, err := s.Save(ctx, owner, 0, "Opening", "\n \n"); !errors.Is(err, ErrChecklistItems) {
		t.Fatalf("no items: %v", err)
	}
	if _, err := s.Save(ctx, owner, 0, "Opening", strings.Repeat("x", 201)); !errors.Is(err, ErrChecklistItems) {
		t.Fatalf("long item: %v", err)
	}
	f.count = domain.ChecklistsMax
	if _, err := s.Save(ctx, owner, 0, "Opening", "Lights on"); !errors.Is(err, ErrTooManyLists) {
		t.Fatalf("too many lists: %v", err)
	}
	// Editing an existing list is allowed at the limit.
	if id, err := s.Save(ctx, owner, 3, " Opening  shift ", "Lights on\nCount drawer"); err != nil || id != 7 || f.savedName != "Opening shift" || len(f.saved) != 2 {
		t.Fatalf("edit: %d %v %q %q", id, err, f.savedName, f.saved)
	}
	f.missing = true
	if _, err := s.Save(ctx, owner, 99, "Opening", "Lights on"); !errors.Is(err, ErrChecklistMissing) {
		t.Fatalf("other workspace's list: %v", err)
	}
}

func TestChecklistTickRecordsWhoAndBusinessDay(t *testing.T) {
	ctx := context.Background()
	f := &fakeChecklists{}
	la, _ := time.LoadLocation("America/Los_Angeles")
	s := NewChecklistService(f, la)
	// 7:30 UTC on Dec 11 is still Dec 10 in Los Angeles.
	s.now = func() time.Time { return time.Date(2026, 12, 11, 7, 30, 0, 0, time.UTC) }
	member := domain.Account{User: domain.User{ID: 4, Email: "sam@example.com"}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleMember}
	if err := s.Tick(ctx, member, 9, true); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC); !f.tickDay.Equal(want) || f.tickName != "sam@example.com" {
		t.Fatalf("tick day %v by %q", f.tickDay, f.tickName)
	}
	f.missing = true
	if err := s.Tick(ctx, member, 9, true); !errors.Is(err, ErrChecklistMissing) {
		t.Fatalf("missing item: %v", err)
	}
}
