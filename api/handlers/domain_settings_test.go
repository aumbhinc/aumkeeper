package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/internal/customdomain"
	"aumkeeper/internal/domain"
)

// fakeDomains is an in-memory customdomain.Store. It deliberately ignores
// the workspace in ListForWorkspace when leaky is set, to prove the handler
// still shows only the signed-in workspace's domains.
type fakeDomains struct {
	all    []customdomain.Domain
	next   int64
	leaky  bool
	tokens []string
}

func (f *fakeDomains) Add(_ context.Context, ws int, host, token string) (customdomain.Domain, error) {
	for _, d := range f.all {
		if d.Hostname == host && d.Status != customdomain.StatusRemoved && d.WorkspaceID != ws {
			return customdomain.Domain{}, customdomain.ErrTaken
		}
	}
	f.next++
	f.tokens = append(f.tokens, token)
	d := customdomain.Domain{ID: f.next, WorkspaceID: ws, Hostname: host, VerifyToken: token, Status: customdomain.StatusPending}
	f.all = append(f.all, d)
	return d, nil
}

func (f *fakeDomains) ListForWorkspace(_ context.Context, ws int) ([]customdomain.Domain, error) {
	var out []customdomain.Domain
	for _, d := range f.all {
		if f.leaky || d.WorkspaceID == ws {
			out = append(out, d)
		}
	}
	return out, nil
}

func (f *fakeDomains) Remove(_ context.Context, ws int, id int64) error {
	for i, d := range f.all {
		if d.ID == id && d.WorkspaceID == ws {
			f.all[i].Status = customdomain.StatusRemoved
			return nil
		}
	}
	return customdomain.ErrNotFound
}

func (f *fakeDomains) DueForCheck(context.Context, int) ([]customdomain.Domain, error) {
	return nil, nil
}

func (f *fakeDomains) SetStatus(context.Context, int64, customdomain.Status, string, string) error {
	return nil
}

func (f *fakeDomains) ActiveSlug(context.Context, string) (string, bool, error) {
	return "", false, nil
}

const testShopLink = "https://corner.shops.example.com/shop/corner"

func domainTestConfig(store customdomain.Store, tier domain.Tier) DomainSettings {
	return DomainSettings{
		Enabled:  true,
		Store:    store,
		Ents:     &stubEntitlements{ent: domain.Entitlement{Tier: tier}},
		ShopLink: func(context.Context, int) (string, error) { return testShopLink, nil },
		Reserved: []string{"app.example.com", "shops.example.com"},
		IPv4:     "203.0.113.7", IPv6: "2001:db8::7", CNAMETarget: "aumkeeper.fly.dev",
		SupportEmail: "help@example.com",
	}
}

func domainReq(acct domain.Account, method string, form url.Values, site string) *http.Request {
	var req *http.Request
	if method == http.MethodPost {
		req = httptest.NewRequest(method, DomainSettingsPath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, DomainSettingsPath, nil)
	}
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	return req.WithContext(WithAccount(req.Context(), acct))
}

var (
	domainOwner  = domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	domainMember = domain.Account{Role: domain.RoleMember, Workspace: &domain.Workspace{ID: 7}}
)

func TestDomainSettingsFlagOff(t *testing.T) {
	for _, cfg := range []DomainSettings{
		{Enabled: false, Store: &fakeDomains{}},
		{Enabled: true, Store: nil}, // nil store counts as disabled
	} {
		cfg.ShopLink = func(context.Context, int) (string, error) { return testShopLink, nil }
		h := NewDomainSettingsHandler(cfg)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, "Custom domains are coming soon") || !strings.Contains(body, testShopLink) {
			t.Fatalf("flag off: status %d, body lacks notice or shop link:\n%s", rec.Code, body)
		}
		if strings.Contains(body, `name="hostname"`) {
			t.Error("flag off still shows the add form")
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"shop.com"}}, "same-origin"))
		if rec.Code != http.StatusNotFound {
			t.Errorf("flag off POST: status %d, want 404", rec.Code)
		}
	}
}

func TestDomainSettingsManagerOnly(t *testing.T) {
	store := &fakeDomains{}
	h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierIntelligent))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, domainReq(domainMember, method, url.Values{"action": {"add"}, "hostname": {"shop.com"}}, "same-origin"))
		if rec.Code != http.StatusForbidden {
			t.Errorf("staff %s: status %d, want 403", method, rec.Code)
		}
	}
	if len(store.all) != 0 {
		t.Fatal("staff added a domain")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `name="hostname"`) {
		t.Fatalf("owner GET: status %d, no add form", rec.Code)
	}
}

func TestDomainSettingsFreePlanRefused(t *testing.T) {
	store := &fakeDomains{}
	h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierFree))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
	if body := rec.Body.String(); !strings.Contains(body, "part of Intelligent") || strings.Contains(body, `name="hostname"`) {
		t.Errorf("Free GET should show the upgrade prompt and no form:\n%s", body)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"shop.com"}}, "same-origin"))
	if rec.Code != http.StatusPaymentRequired || len(store.all) != 0 {
		t.Errorf("Free POST: status %d, %d domains; want 402 and none", rec.Code, len(store.all))
	}
	// A failed plan lookup fails closed.
	cfg := domainTestConfig(store, domain.TierSpecialist)
	cfg.Ents = nil
	rec = httptest.NewRecorder()
	NewDomainSettingsHandler(cfg).ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"shop.com"}}, "same-origin"))
	if rec.Code != http.StatusServiceUnavailable || len(store.all) != 0 {
		t.Errorf("unknown plan POST: status %d; want 503 and no domain", rec.Code)
	}
}

// A post from another site is refused. A missing Sec-Fetch-Site alone no
// longer counts as one: Safari before 16.4 never sends it, so Origin decides
// (#1357). TestFormsFollowTheSharedOriginRule has the accepted cases.
func TestDomainSettingsCrossOrigin(t *testing.T) {
	store := &fakeDomains{}
	h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierIntelligent))
	for _, tc := range []struct{ site, origin string }{
		{"cross-site", ""},
		{"same-site", ""},
		{"", "https://evil.test"},
		{"", "https://shop.example.com"},
		{"", "null"},
	} {
		req := domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"shop.com"}}, tc.site)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("Sec-Fetch-Site %q, Origin %q: status %d, want 403", tc.site, tc.origin, rec.Code)
		}
	}
	if len(store.all) != 0 {
		t.Fatal("cross-origin POST added a domain")
	}
}

func TestDomainSettingsAddAndLimit(t *testing.T) {
	store := &fakeDomains{}
	h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierIntelligent))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"https://Corner.ORG/"}}, "same-origin"))
	if rec.Code != http.StatusSeeOther || len(store.all) != 1 || store.all[0].Hostname != "corner.org" || store.all[0].WorkspaceID != 7 {
		t.Fatalf("add: status %d, domains %+v", rec.Code, store.all)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(store.tokens[0]) {
		t.Errorf("token %q is not 32 hex characters", store.tokens[0])
	}
	// The page shows the TXT proof and A/AAAA for an apex.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
	body := rec.Body.String()
	for _, want := range []string{"_aumkeeper.corner.org", store.tokens[0], "203.0.113.7", "2001:db8::7", "Pending", "GoDaddy", "Namecheap", `value="remove"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `name="hostname"`) {
		t.Error("add form still shown with one domain on Intelligent")
	}
	// A second domain is refused on the server.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"www.corner.org"}}, "same-origin"))
	if rec.Code != http.StatusConflict || len(store.all) != 1 || !strings.Contains(rec.Body.String(), "one domain per shop") {
		t.Errorf("second domain: status %d, %d domains", rec.Code, len(store.all))
	}
	// After removing, a new one may be added; a subdomain gets a CNAME.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"remove"}, "id": {"1"}}, "same-origin"))
	if rec.Code != http.StatusSeeOther || store.all[0].Status != customdomain.StatusRemoved {
		t.Fatalf("remove: status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"shop.corner.org"}}, "same-origin"))
	if rec.Code != http.StatusSeeOther || len(store.all) != 2 {
		t.Fatalf("add after remove: status %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
	if body := rec.Body.String(); !strings.Contains(body, "aumkeeper.fly.dev") || !strings.Contains(body, "Removed") {
		t.Errorf("subdomain page lacks CNAME target or Removed chip")
	}
}

func TestDomainSettingsMessages(t *testing.T) {
	for _, c := range []struct {
		name, host, want string
		status           int
	}{
		{"invalid", "not a domain", "Enter a domain like", http.StatusBadRequest},
		{"ip address", "203.0.113.7", "Enter a domain like", http.StatusBadRequest},
		{"reserved app host", "app.example.com", "belongs to AumKeeper", http.StatusBadRequest},
		{"reserved shop subdomain", "corner.shops.example.com", "belongs to AumKeeper", http.StatusBadRequest},
		{"taken", "taken.example.net", "already connected to another shop", http.StatusConflict},
	} {
		store := &fakeDomains{all: []customdomain.Domain{{ID: 50, WorkspaceID: 99, Hostname: "taken.example.net", Status: customdomain.StatusActive}}, next: 50}
		h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierSpecialist))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {c.host}}, "same-origin"))
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: status %d, want %d with %q", c.name, rec.Code, c.status, c.want)
		}
		if len(store.all) != 1 {
			t.Errorf("%s: a domain was saved", c.name)
		}
	}
}

func TestDomainSettingsOwnWorkspaceOnly(t *testing.T) {
	store := &fakeDomains{leaky: true, all: []customdomain.Domain{
		{ID: 1, WorkspaceID: 7, Hostname: "mine.example.com", Status: customdomain.StatusActive},
		{ID: 2, WorkspaceID: 8, Hostname: "theirs.example.com", Status: customdomain.StatusPending, VerifyToken: "secrettoken"},
	}}
	h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierSpecialist))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
	body := rec.Body.String()
	if !strings.Contains(body, "mine.example.com") || !strings.Contains(body, "Connected") {
		t.Errorf("own domain missing")
	}
	if strings.Contains(body, "theirs.example.com") || strings.Contains(body, "secrettoken") {
		t.Errorf("another workspace's domain is listed")
	}
	if !strings.Contains(body, "set it up with you") || !strings.Contains(body, "help@example.com") {
		t.Errorf("Specialist lacks managed setup message")
	}
	// Removing another workspace's domain is refused.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"remove"}, "id": {"2"}}, "same-origin"))
	if rec.Code != http.StatusNotFound || store.all[1].Status != customdomain.StatusPending {
		t.Errorf("cross-workspace remove: status %d", rec.Code)
	}
}

func TestIsApex(t *testing.T) {
	for host, want := range map[string]bool{
		"shop.com": true, "shop.co.uk": true, "www.shop.com": false, "shop.example.co.uk": false, "a.b.c": false,
	} {
		if got := isApex(host); got != want {
			t.Errorf("isApex(%q) = %v, want %v", host, got, want)
		}
	}
}

// #1069: an owner whose plan lapsed still sees the domain and can remove it.
func TestDomainSettingsLapsedOwnerCanRemove(t *testing.T) {
	store := &fakeDomains{all: []customdomain.Domain{{ID: 1, WorkspaceID: 7, Hostname: "corner.org", Status: customdomain.StatusActive}}}
	for _, cfg := range []DomainSettings{
		domainTestConfig(store, domain.TierFree),
		func() DomainSettings { c := domainTestConfig(store, domain.TierFree); c.Ents = nil; return c }(), // plan unknown
	} {
		h := NewDomainSettingsHandler(cfg)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
		if body := rec.Body.String(); !strings.Contains(body, "corner.org") || !strings.Contains(body, `value="remove"`) || strings.Contains(body, `name="hostname"`) {
			t.Fatalf("lapsed GET should list the domain with Remove and no add form:\n%s", body)
		}
	}
	rec := httptest.NewRecorder()
	NewDomainSettingsHandler(domainTestConfig(store, domain.TierFree)).ServeHTTP(rec,
		domainReq(domainOwner, http.MethodPost, url.Values{"action": {"remove"}, "id": {"1"}}, "same-origin"))
	if rec.Code != http.StatusSeeOther || store.all[0].Status != customdomain.StatusRemoved {
		t.Fatalf("lapsed remove: status %d, domain %s; want 303 and removed", rec.Code, store.all[0].Status)
	}
	// Adding still needs the plan.
	rec = httptest.NewRecorder()
	NewDomainSettingsHandler(domainTestConfig(store, domain.TierFree)).ServeHTTP(rec,
		domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"corner.org"}}, "same-origin"))
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("lapsed add: status %d, want 402", rec.Code)
	}
}

// #1069: a failed claim doesn't use up the one-domain limit.
func TestDomainSettingsFailedDomainFreesSlot(t *testing.T) {
	store := &fakeDomains{next: 1, all: []customdomain.Domain{{ID: 1, WorkspaceID: 7, Hostname: "typo.org", Status: customdomain.StatusFailed}}}
	h := NewDomainSettingsHandler(domainTestConfig(store, domain.TierIntelligent))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodGet, nil, ""))
	if !strings.Contains(rec.Body.String(), `name="hostname"`) {
		t.Fatalf("add form missing beside a failed domain")
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"corner.org"}}, "same-origin"))
	if rec.Code != http.StatusSeeOther || len(store.all) != 2 {
		t.Fatalf("add beside failed: status %d, %d domains", rec.Code, len(store.all))
	}
}

// limitDomains answers like the database when a concurrent add already
// took the workspace's one slot.
type limitDomains struct{ fakeDomains }

func (l *limitDomains) Add(context.Context, int, string, string) (customdomain.Domain, error) {
	return customdomain.Domain{}, customdomain.ErrLimit
}

// #1069: the database's limit (concurrent adds) shows the plan message.
func TestDomainSettingsDatabaseLimit(t *testing.T) {
	h := NewDomainSettingsHandler(domainTestConfig(&limitDomains{}, domain.TierIntelligent))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, domainReq(domainOwner, http.MethodPost, url.Values{"action": {"add"}, "hostname": {"corner.org"}}, "same-origin"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "one domain per shop") {
		t.Fatalf("status %d body %s; want 409 with the plan limit", rec.Code, rec.Body.String())
	}
}
