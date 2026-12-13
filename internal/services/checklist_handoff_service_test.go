package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

func TestHandoffNoteRules(t *testing.T) {
	ctx := context.Background()
	ws := &domain.Workspace{ID: 1}
	member := domain.Account{Workspace: ws, Role: domain.RoleMember}
	s := NewChecklistService(&fakeChecklists{}, nil)

	for _, note := range []string{"", "   \n ", strings.Repeat("x", domain.HandoffNoteMax+1)} {
		if _, err := s.Hand(ctx, member, 3, note); !errors.Is(err, ErrHandoffNote) {
			t.Fatalf("note %q: %v", note, err)
		}
	}
	if created, err := s.Hand(ctx, member, 3, "  Drawer   was short \n"); err != nil || !created {
		t.Fatalf("valid note: %v %v", created, err)
	}
	if _, err := s.Hand(ctx, domain.Account{Role: domain.RoleMember}, 3, "x"); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("no workspace: %v", err)
	}
}
