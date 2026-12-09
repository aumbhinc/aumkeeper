package domain

import (
	"errors"
	"strings"
	"time"
)

const LongShift = 12 * time.Hour

// OwnerDecision is a recommendation, never an instruction to execute.
type OwnerDecision struct {
	WorkspaceID int
	ID          string
	Kind        string
	Summary     string
	Status      string
}

// OwnerDecisionAudit records a successful decision transition.
type OwnerDecisionAudit struct {
	WorkspaceID int
	DecisionID  string
	ActorID     int
	From        string
	To          string
	Reason      string
	At          time.Time
}

// Decide validates a transition. Callers must derive owner authorization and
// workspace from authenticated membership, and persist state and audit atomically.
func (d OwnerDecision) Decide(workspaceID, actorID int, isOwner bool, status, reason string, at time.Time) (OwnerDecision, OwnerDecisionAudit, error) {
	if workspaceID <= 0 || d.WorkspaceID != workspaceID || actorID <= 0 || !isOwner {
		return d, OwnerDecisionAudit{}, errors.New("decision access denied")
	}
	if d.ID == "" || d.Status != "pending" || (status != "approved" && status != "rejected") || at.IsZero() || strings.TrimSpace(reason) == "" {
		return d, OwnerDecisionAudit{}, errors.New("invalid decision transition")
	}
	audit := OwnerDecisionAudit{
		WorkspaceID: workspaceID,
		DecisionID:  d.ID,
		ActorID:     actorID,
		From:        d.Status,
		To:          status,
		Reason:      strings.TrimSpace(reason),
		At:          at.UTC(),
	}
	d.Status = status
	return d, audit, nil
}
