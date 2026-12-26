package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/services"
)

// Every form here checks its origin again after the site-wide check. Each
// must use the same rule (httpsec.IsSameOrigin; the claim link, which needs no
// session, also refuses a post with neither header): requiring Sec-Fetch-Site
// refused every owner on Safari before 16.4 (#1357).
//
// No database: each form is one its handler answers before any query, with a
// status that is not 403, so 403 can only come from the origin check.
func TestFormsFollowTheSharedOriginRule(t *testing.T) {
	const admin = "platform-1357@example.test"
	isAdmin := func(e string) bool { return e == admin }
	pool := new(pgxpool.Pool) // never queried
	owner := domain.Account{User: domain.User{ID: 5, Email: "owner@example.test"}, Workspace: &domain.Workspace{ID: 7}, Role: domain.RoleOwner}
	person := domain.Account{User: domain.User{ID: 5, Email: "person@example.test"}}
	staff := domain.Account{User: domain.User{ID: 6, Email: admin}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}

	forms := []struct {
		name    string
		handler func() http.Handler
		acct    domain.Account
		path    string
		values  map[string]string // path values
		form    url.Values
		passed  int // the answer once the origin is accepted
	}{
		{"owner claim, bad token", func() http.Handler {
			return NewOwnerClaimHandler(services.NewOwnerClaimService(pool, nil, nil), "https://example.com", false)
		}, domain.Account{}, "/claim/short", map[string]string{"token": "short"}, nil, http.StatusNotFound},
		// Prices and activation share one check ahead of both. Their own
		// refusals load the page again (#1363), so an unknown action stands
		// in for them here: it is answered without a query.
		{"owner review, unknown action", func() http.Handler { return NewOwnerActivationHandler(pool) },
			owner, "/review-business/unknown", nil, nil, http.StatusNotFound},
		{"support access, not confirmed", func() http.Handler { return NewSupportAccessHandler(pool) },
			owner, "/support-access/grant", nil, nil, http.StatusBadRequest},
		{"influencer credential, bad date", func() http.Handler { return NewInfluencerHandler(pool, nil) },
			person, "/influencer/credentials", nil, url.Values{"expires_on": {"soon"}}, http.StatusSeeOther},
		{"assignment, unknown action", func() http.Handler { return NewAssignmentsHandler(nil, nil) },
			owner, "/assignments/1/unknown", map[string]string{"id": "1", "action": "unknown"}, nil, http.StatusNotFound},
		{"influencer's assignment, unknown action", func() http.Handler { return &InfluencerAssignmentsHandler{} },
			person, "/influencer/assignments/1/unknown", map[string]string{"id": "1", "action": "unknown"}, nil, http.StatusNotFound},
		{"staff credential check, bad id", func() http.Handler { return NewAdminInfluencersHandler(pool, isAdmin) },
			staff, "/admin/influencers/credentials/x/verify", map[string]string{"id": "x"}, nil, http.StatusNotFound},
		{"custom domain, added", func() http.Handler {
			return NewDomainSettingsHandler(domainTestConfig(&fakeDomains{}, domain.TierIntelligent))
		}, owner, DomainSettingsPath, nil, url.Values{"action": {"add"}, "hostname": {"corner.org"}}, http.StatusSeeOther},
		{"staff prospect item, bad price", func() http.Handler { return NewAdminProspectsHandler(pool, isAdmin) },
			staff, "/admin/prospects/1/items/2/edit", map[string]string{"id": "1", "item": "2"}, url.Values{"price": {"abc"}}, http.StatusBadRequest},
	}
	// The request host is example.com.
	origins := []struct {
		name, site, origin string
		allowed            bool
	}{
		{"current browser", "same-origin", "https://example.com", true},
		{"Safari before 16.4", "", "https://example.com", true},
		{"neither header: not a browser page", "", "", true},
		{"opened by the person, not a page", "none", "", true},
		{"cross-site", "cross-site", "https://evil.test", false},
		{"cross-site, no Origin", "cross-site", "", false},
		{"same-site subdomain", "same-site", "https://shop.example.com", false},
		{"Sec-Fetch-Site wins over a matching Origin", "cross-site", "https://example.com", false},
		{"old browser, other site", "", "https://evil.test", false},
		{"old browser, subdomain", "", "https://shop.example.com", false},
		{"old browser, other port", "", "https://example.com:8443", false},
		{"old browser, Origin null", "", "null", false},
	}
	for _, f := range forms {
		for _, o := range origins {
			t.Run(f.name+"/"+o.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, f.path, strings.NewReader(f.form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if o.site != "" {
					req.Header.Set("Sec-Fetch-Site", o.site)
				}
				if o.origin != "" {
					req.Header.Set("Origin", o.origin)
				}
				for k, v := range f.values {
					req.SetPathValue(k, v)
				}
				rec := httptest.NewRecorder()
				f.handler().ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), f.acct)))
				want := http.StatusForbidden
				// The claim link needs no session, so it accepts only a post
				// that says it came from its own page.
				strict := f.path == "/claim/short" && o.origin == "" && o.site != "same-origin"
				if o.allowed && !strict {
					want = f.passed
				}
				if rec.Code != want {
					t.Errorf("status %d %q, want %d", rec.Code, rec.Body.String(), want)
				}
			})
		}
	}
}
