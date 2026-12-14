package assistant

import (
	"testing"
	"time"
)

func TestSpecialistScope(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	s := SpecialistScope{WorkspaceID: 7, SpecialistID: 2, ExpiresAt: now.Add(time.Hour), AllowedActions: map[string]bool{"review": true}}
	if err := s.Check(7, 2, "review", now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		w, u   int
		action string
		at     time.Time
	}{
		{8, 2, "review", now},
		{7, 3, "review", now},
		{7, 2, "purchase", now},
		{7, 2, "review", s.ExpiresAt},
		{7, 2, "review", time.Time{}},
	} {
		if err := s.Check(tc.w, tc.u, tc.action, tc.at); err == nil {
			t.Fatal("expected denial")
		}
	}
	s.Revoked = true
	if err := s.Check(7, 2, "review", now); err == nil {
		t.Fatal("revoked scope accepted")
	}
}
