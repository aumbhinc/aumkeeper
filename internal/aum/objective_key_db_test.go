package aum

import (
	"context"
	"testing"
)

// KeyUsed sees only the business's own objectives (#1473).
func TestKeyUsedIsPerBusiness(t *testing.T) {
	f := newFixture(t, "aum_key_used")
	ctx := context.Background()
	eng := f.engine(t, nil)
	createOnly(t, eng, Actor{WorkspaceID: f.a.ws, UserID: f.a.owner.ID, Role: "owner"}, "key-used-0001",
		Plan{Title: "t", Steps: []Step{{Ref: "ok", Approval: true}}})
	for _, tc := range []struct {
		ws   int
		key  string
		want bool
	}{{f.a.ws, "key-used-0001", true}, {f.b.ws, "key-used-0001", false}, {f.a.ws, "key-used-0002", false}} {
		if used, err := eng.Store.KeyUsed(ctx, tc.ws, tc.key); err != nil || used != tc.want {
			t.Errorf("business %d key %s: %v %v", tc.ws, tc.key, used, err)
		}
	}
}
