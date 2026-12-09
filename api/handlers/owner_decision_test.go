package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
)

type decisionTestStore struct {
	calls int
	ws    int
	actor int
}

func (s *decisionTestStore) Decide(_ context.Context, ws, actor int, _, _, _ string) error {
	s.calls++
	s.ws, s.actor = ws, actor
	return nil
}

func TestOwnerDecisionHTTPAuthorization(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   string
		origin string
		want   int
	}{
		{"anonymous", "", "same-origin", 403},
		{"member", domain.RoleMember, "same-origin", 403},
		{"admin", domain.RoleAdmin, "same-origin", 403},
		{"cross-site owner", domain.RoleOwner, "cross-site", 403},
		{"owner", domain.RoleOwner, "same-origin", 303},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &decisionTestStore{}
			h := httpsec.SameOrigin(NewOwnerDecisionHandler(store), nil)
			req := httptest.NewRequest(http.MethodPost, "/owner-decisions/risk", strings.NewReader("status=approved&reason=reviewed&workspace_id=999&actor_id=999"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Sec-Fetch-Site", tc.origin)
			req.SetPathValue("id", "risk")
			if tc.role != "" {
				req = req.WithContext(WithAccount(req.Context(), domain.Account{
					User: domain.User{ID: 7}, Workspace: &domain.Workspace{ID: 3}, Role: tc.role,
				}))
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d", w.Code, tc.want)
			}
			if tc.want == 303 {
				if store.calls != 1 || store.ws != 3 || store.actor != 7 {
					t.Fatal("decision did not use session identity")
				}
			} else if store.calls != 0 {
				t.Fatal("unauthorized request reached storage")
			}
		})
	}
}
