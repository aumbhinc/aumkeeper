package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReadRegistryAuthorization(t *testing.T) {
	calls := 0
	r, err := NewReadRegistry(map[string]ReadTool{"profit": {
		Authorize: func(_ context.Context, a Actor) error {
			if a.WorkspaceID != 7 || a.Role != "owner" {
				return errors.New("denied")
			}
			return nil
		},
		Run: func(_ context.Context, a Actor, _ json.RawMessage) (json.RawMessage, error) {
			calls++
			if a.WorkspaceID != 7 {
				t.Fatal("wrong workspace")
			}
			return json.RawMessage("{}"), nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	owner := Actor{WorkspaceID: 7, UserID: 1, Role: "owner"}
	for _, tc := range []struct {
		actor Actor
		name  string
		input string
	}{
		{Actor{}, "profit", "{}"},
		{Actor{WorkspaceID: 8, UserID: 1, Role: "owner"}, "profit", "{}"},
		{Actor{WorkspaceID: 7, UserID: 2, Role: "member"}, "profit", "{}"},
		{owner, "unknown", "{}"},
		{owner, "profit", "invalid"},
	} {
		if _, err := r.Execute(context.Background(), tc.actor, tc.name, json.RawMessage(tc.input)); err == nil {
			t.Fatal("expected rejection")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Execute(ctx, owner, "profit", json.RawMessage("{}")); err == nil {
		t.Fatal("expected cancellation")
	}
	if calls != 0 {
		t.Fatal("rejected request executed")
	}
	if _, err := r.Execute(context.Background(), owner, "profit", json.RawMessage("{}")); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("expected one execution")
	}
}

func TestReadRegistryRejectsIncompleteRegistration(t *testing.T) {
	if _, err := NewReadRegistry(map[string]ReadTool{"bad": {}}); err == nil {
		t.Fatal("expected invalid registration to fail")
	}
}
