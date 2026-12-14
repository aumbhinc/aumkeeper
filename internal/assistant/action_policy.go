package assistant

import "errors"

// ActionPolicy is a server-side preflight restriction, not an execution
// authorization or approval token. All writes still require existing approval.
type ActionPolicy struct {
	WorkspaceID    int
	MaxSpendCents  int64
	AllowedActions map[string]bool
}

// Check rejects actions outside the configured workspace, allowlist or
// per-action spending limit. The caller must derive cost and actor from
// trusted server records, not model output. Cumulative budgets are separate.
func (p ActionPolicy) Check(actor Actor, action string, spendCents int64) error {
	if p.WorkspaceID <= 0 || actor.WorkspaceID != p.WorkspaceID || actor.UserID <= 0 || !actor.seesCost() {
		return errors.New("assistant: action identity denied")
	}
	if action == "" || !p.AllowedActions[action] {
		return errors.New("assistant: action not allowed")
	}
	if spendCents < 0 || p.MaxSpendCents < 0 || spendCents > p.MaxSpendCents {
		return errors.New("assistant: action spending limit exceeded")
	}
	return nil
}
