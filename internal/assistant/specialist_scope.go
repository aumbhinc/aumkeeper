package assistant

import (
	"errors"
	"time"
)

// SpecialistScope is a preflight restriction, not a credential.
// The server must load current grants and revocation state on every request.
type SpecialistScope struct {
	WorkspaceID    int
	SpecialistID   int
	ExpiresAt      time.Time
	Revoked        bool
	AllowedActions map[string]bool
}

func (s SpecialistScope) Check(workspaceID, specialistID int, action string, now time.Time) error {
	if workspaceID <= 0 || specialistID <= 0 || s.WorkspaceID != workspaceID || s.SpecialistID != specialistID || s.Revoked || now.IsZero() || !now.Before(s.ExpiresAt) || action == "" || !s.AllowedActions[action] {
		return errors.New("assistant: specialist scope denied")
	}
	return nil
}
