package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

func TestAskPractice(t *testing.T) {
	owner := assistantAccount(7, domain.RoleOwner)
	admin := assistantAccount(7, domain.RoleAdmin)
	store := owner
	store.StoreStaffID = 3
	member := assistantAccount(7, domain.RoleMember)
	for _, tc := range []struct {
		account      domain.Account
		method, path string
		want         int
	}{
		{owner, "GET", "", 200}, {admin, "GET", "invoice.js", 200}, {owner, "GET", "app.js", 200},
		{owner, "GET", "server.py", 404}, {member, "GET", "", 403}, {store, "GET", "", 403},
		{domain.Account{}, "GET", "", 403}, {store, "POST", "scan", 403}, {owner, "POST", "scan", 400},
	} {
		req := httptest.NewRequest(tc.method, "/assistant/practice/"+tc.path, bytes.NewBufferString("invalid"))
		req.Header.Set("Content-Type", "image/jpeg")
		rec := httptest.NewRecorder()
		AskPractice(rec, req.WithContext(WithAccount(req.Context(), tc.account)))
		if rec.Code != tc.want || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, rec.Code, tc.want)
		}
		if tc.path == "" && rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), "Ask Aum") {
			t.Error("missing practice page")
		}
	}
}
