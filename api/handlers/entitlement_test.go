package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

type stubEntitlements struct {
	ent   domain.Entitlement
	err   error
	asked []int
}

func (s *stubEntitlements) For(_ context.Context, ws domain.Workspace) (domain.Entitlement, error) {
	s.asked = append(s.asked, ws.ID)
	return s.ent, s.err
}

// RequireFeature is the server-side gate for paid features (#730). It fails
// closed and always asks about the signed-in workspace, never another.
func TestRequireFeature(t *testing.T) {
	owner := domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	store := owner
	store.StoreStaffID = 3
	intelligent := domain.Entitlement{Tier: domain.TierIntelligent, Source: domain.SourceIntro}
	for _, c := range []struct {
		name   string
		acct   *domain.Account
		ents   *stubEntitlements
		status int
		kind   assistant.Kind
	}{
		{"Intelligent passes", &owner, &stubEntitlements{ent: intelligent}, http.StatusTeapot, ""},
		{"Free is refused", &owner, &stubEntitlements{ent: domain.Entitlement{Tier: domain.TierFree}}, http.StatusPaymentRequired, assistant.KindDenied},
		{"unknown tier is refused", &owner, &stubEntitlements{ent: domain.Entitlement{Tier: "gold"}}, http.StatusPaymentRequired, assistant.KindDenied},
		{"lookup error fails closed", &owner, &stubEntitlements{ent: intelligent, err: errors.New("db down")}, http.StatusServiceUnavailable, assistant.KindError},
		{"no account", nil, &stubEntitlements{ent: intelligent}, http.StatusForbidden, assistant.KindDenied},
		{"store device", &store, &stubEntitlements{ent: intelligent}, http.StatusForbidden, assistant.KindDenied},
	} {
		h := RequireFeature(c.ents, domain.FeatureAum, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusTeapot)
		}))
		req := httptest.NewRequest(http.MethodPost, "/assistant/command", nil)
		if c.acct != nil {
			req = req.WithContext(WithAccount(req.Context(), *c.acct))
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.name, rec.Code, c.status)
			continue
		}
		if c.kind != "" {
			var res assistant.Result
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Kind != c.kind || res.Message == "" {
				t.Errorf("%s: body %q", c.name, rec.Body.String())
			}
		}
		if c.acct != nil && !c.acct.IsStore() && (len(c.ents.asked) != 1 || c.ents.asked[0] != 7) {
			t.Errorf("%s: asked about %v, want the signed-in workspace 7", c.name, c.ents.asked)
		}
	}
}
