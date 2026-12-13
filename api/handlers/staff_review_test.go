package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/domain"
)

// The weekly review shows labor cost from wages, so members are refused
// before anything is read (#430).
func TestStaffReviewOwnersAndAdminsOnly(t *testing.T) {
	h := NewStaffReviewHandler(nil, nil, nil, nil, nil, nil)
	ws := &domain.Workspace{ID: 1}
	for _, tc := range []struct {
		name   string
		acct   *domain.Account
		method string
		want   int
	}{
		{"signed out", nil, http.MethodGet, http.StatusForbidden},
		{"member", &domain.Account{Workspace: ws, Role: domain.RoleMember}, http.MethodGet, http.StatusForbidden},
		{"store PIN", &domain.Account{Workspace: ws, Role: domain.RoleMember, StoreStaffID: 3}, http.MethodGet, http.StatusForbidden},
		{"post", &domain.Account{Workspace: ws, Role: domain.RoleOwner}, http.MethodPost, http.StatusMethodNotAllowed},
		{"bad week", &domain.Account{Workspace: ws, Role: domain.RoleAdmin}, http.MethodGet, http.StatusBadRequest},
	} {
		target := "/staff/review"
		if tc.name == "bad week" {
			target += "?week=soon"
		}
		r := httptest.NewRequest(tc.method, target, nil)
		if tc.acct != nil {
			r = r.WithContext(WithAccount(r.Context(), *tc.acct))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, w.Code, tc.want)
		}
	}
}
