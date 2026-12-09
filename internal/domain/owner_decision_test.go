package domain

import (
	"testing"
	"time"
)

func TestOwnerDecisionTransitions(t *testing.T) {
	d := OwnerDecision{WorkspaceID: 1, ID: "risk-1", Status: "pending"}
	at := time.Now()
	for _, tc := range []struct {
		name   string
		ws     int
		actor  int
		owner  bool
		status string
		reason string
		ok     bool
	}{
		{"approve", 1, 2, true, "approved", "reviewed", true},
		{"reject", 1, 2, true, "rejected", "not needed", true},
		{"other tenant", 2, 2, true, "approved", "reviewed", false},
		{"staff", 1, 2, false, "approved", "reviewed", false},
		{"anonymous", 1, 0, true, "approved", "reviewed", false},
		{"execute", 1, 2, true, "executed", "reviewed", false},
		{"no reason", 1, 2, true, "approved", " ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, audit, err := d.Decide(tc.ws, tc.actor, tc.owner, tc.status, tc.reason, at)
			if (err == nil) != tc.ok {
				t.Fatalf("unexpected error: %v", err)
			}
			if !tc.ok {
				if next != d || audit != (OwnerDecisionAudit{}) {
					t.Fatal("denied transition changed state or audit")
				}
				return
			}
			if next.Status != tc.status || audit.WorkspaceID != 1 || audit.ActorID != 2 || audit.DecisionID != d.ID || audit.From != "pending" || audit.To != tc.status || audit.Reason != tc.reason || !audit.At.Equal(at) {
				t.Fatal("incorrect decision or audit")
			}
			if _, _, err := next.Decide(1, 2, true, "approved", "again", at); err == nil {
				t.Fatal("terminal decision accepted a second transition")
			}
		})
	}
}
