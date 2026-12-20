package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

const influencerAdmin = "platform-1209@example.test"

func influencerMux(t *testing.T) http.Handler {
	t.Helper()
	pool, _ := prospectPool(t)
	mux := http.NewServeMux()
	h := NewInfluencerHandler(pool)
	mux.Handle("GET /influencer", h)
	mux.Handle("POST /influencer", h)
	mux.Handle("POST /influencer/withdraw", h)
	mux.Handle("POST /influencer/credentials", h)
	mux.Handle("POST /influencer/credentials/{id}/remove", h)
	a := NewAdminInfluencersHandler(pool, func(e string) bool { return e == influencerAdmin })
	mux.Handle("GET /admin/influencers", a)
	mux.Handle("POST /admin/influencers/credentials/{id}/verify", a)
	return mux
}

// influencerDo runs a request as acct. A person with no business has a
// nil Workspace, as RequireSignedIn passes them.
func influencerDo(mux http.Handler, acct domain.Account, method, path string, form url.Values, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", origin)
	req = req.WithContext(WithAccount(req.Context(), acct))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func newInfluencerUser(t *testing.T, ctx context.Context, tag string) domain.Account {
	t.Helper()
	pool, _ := prospectPool(t)
	email := fmt.Sprintf("%s-%d@example.test", tag, time.Now().UnixNano())
	u, err := repository.NewAccountRepository(repository.New(pool)).UpsertUser(ctx, email)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Account{User: u}
}

// A professional with no business registers, declares a credential that
// shows unverified, and only a platform admin can record a verification.
// Another person can neither see nor remove it, cross-site posts are
// refused, and every outcome is kept.
func TestInfluencerRegistrationVerificationAndIsolation(t *testing.T) {
	mux := influencerMux(t)
	pool, ctx := prospectPool(t)
	ana := newInfluencerUser(t, ctx, "ana")
	ben := newInfluencerUser(t, ctx, "ben")
	same := "same-origin"

	if w := influencerDo(mux, ana, "POST", "/influencer", url.Values{"display_name": {"Ana"}, "classification": {"accountant"}}, "cross-site"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site register: %d, want 403", w.Code)
	}
	if w := influencerDo(mux, ana, "POST", "/influencer/credentials", url.Values{"kind": {"license"}, "title": {"CPA"}}, same); !strings.Contains(w.Header().Get("Location"), "Register+first") {
		t.Fatalf("credential before registering: %q", w.Header().Get("Location"))
	}
	if w := influencerDo(mux, ana, "POST", "/influencer", url.Values{"display_name": {"Ana Ruiz"}, "classification": {"accountant"}, "summary": {"Monthly books"}}, same); w.Code != http.StatusSeeOther {
		t.Fatalf("register: %d", w.Code)
	}
	if w := influencerDo(mux, ana, "POST", "/influencer/credentials", url.Values{"kind": {"license"}, "title": {"Certified Public Accountant"}, "issuer": {"Texas State Board"}, "region": {"TX"}}, same); w.Code != http.StatusSeeOther {
		t.Fatalf("add credential: %d", w.Code)
	}
	inf, err := repository.GetInfluencer(ctx, pool, ana.User.ID)
	if err != nil || len(inf.Credentials) != 1 {
		t.Fatalf("read back: %+v %v", inf, err)
	}
	cred := inf.Credentials[0]
	if s := cred.Status(time.Now()); s != domain.CredentialUnverified {
		t.Fatalf("declared credential status %q, want unverified", s)
	}
	page := influencerDo(mux, ana, "GET", "/influencer", nil, same).Body.String()
	if !strings.Contains(page, "Unverified (self-declared)") || strings.Contains(page, "Verified by AumKeeper") {
		t.Fatal("page must show the credential as unverified")
	}

	// Ben sees only his own page and cannot remove Ana's credential.
	if strings.Contains(influencerDo(mux, ben, "GET", "/influencer", nil, same).Body.String(), "Certified Public Accountant") {
		t.Fatal("another person's credential leaked")
	}
	if w := influencerDo(mux, ben, "POST", fmt.Sprintf("/influencer/credentials/%d/remove", cred.ID), nil, same); w.Code != http.StatusNotFound {
		t.Fatalf("removing another person's credential: %d, want 404", w.Code)
	}

	// Only a platform admin reaches the staff page and records outcomes.
	verify := fmt.Sprintf("/admin/influencers/credentials/%d/verify", cred.ID)
	if w := influencerDo(mux, ana, "POST", verify, url.Values{"outcome": {"verified"}, "method": {"self"}}, same); w.Code != http.StatusNotFound {
		t.Fatalf("non-admin verify: %d, want 404", w.Code)
	}
	if w := influencerDo(mux, ana, "GET", "/admin/influencers", nil, same); w.Code != http.StatusNotFound {
		t.Fatalf("non-admin staff page: %d, want 404", w.Code)
	}
	admin := domain.Account{User: domain.User{ID: ben.User.ID, Email: influencerAdmin}, PlatformAdmin: true}
	if w := influencerDo(mux, admin, "POST", verify, url.Values{"outcome": {"verified"}, "method": {""}}, same); !strings.Contains(w.Header().Get("Location"), "Nothing+was+recorded") {
		t.Fatal("a verification without a method was accepted")
	}
	influencerDo(mux, admin, "POST", verify, url.Values{"outcome": {"verified"}, "method": {"Issuer licence lookup"}}, same)
	if inf, _ = repository.GetInfluencer(ctx, pool, ana.User.ID); inf.Credentials[0].Status(time.Now()) != domain.CredentialVerified || inf.Credentials[0].LastBy != influencerAdmin {
		t.Fatalf("after verify: %+v", inf.Credentials[0])
	}
	influencerDo(mux, admin, "POST", verify, url.Values{"outcome": {"revoked"}, "method": {"Licence lapsed"}}, same)
	if inf, _ = repository.GetInfluencer(ctx, pool, ana.User.ID); inf.Credentials[0].Status(time.Now()) != domain.CredentialRevoked {
		t.Fatalf("after revoke: %q", inf.Credentials[0].Status(time.Now()))
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM influencer_verifications WHERE credential_id = $1`, cred.ID).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("verification history rows = %d (%v), want 2 kept", rows, err)
	}
	if !strings.Contains(influencerDo(mux, admin, "GET", "/admin/influencers", nil, same).Body.String(), "Ana Ruiz") {
		t.Fatal("staff page lacks the registration")
	}

	// Withdrawing keeps the record; adding credentials then needs registering again.
	influencerDo(mux, ana, "POST", "/influencer/withdraw", nil, same)
	if w := influencerDo(mux, ana, "POST", "/influencer/credentials", url.Values{"kind": {"degree"}, "title": {"BBA"}}, same); !strings.Contains(w.Header().Get("Location"), "Register+first") {
		t.Fatal("withdrawn registration accepted a credential")
	}
	if inf, err = repository.GetInfluencer(ctx, pool, ana.User.ID); err != nil || inf.Active() || len(inf.Credentials) != 1 {
		t.Fatalf("after withdraw: active=%v creds=%d err=%v", inf.Active(), len(inf.Credentials), err)
	}
}

// A store PIN session is not a person with a user ID and never registers.
func TestInfluencerPageRefusesStoreSessions(t *testing.T) {
	mux := influencerMux(t)
	store := domain.Account{User: domain.User{FullName: "Till"}, StoreStaffID: 3, Workspace: &domain.Workspace{ID: 1}}
	if w := influencerDo(mux, store, "GET", "/influencer", nil, "same-origin"); w.Code != http.StatusNotFound {
		t.Fatalf("store session: %d, want 404", w.Code)
	}
}
