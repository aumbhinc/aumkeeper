package handlers

import (
	"context"
	"errors"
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
	h := NewInfluencerHandler(pool, testAssignments(t, pool))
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
	if w := influencerDo(mux, ana, "POST", "/influencer/credentials", url.Values{"kind": {"license"}, "title": {"CPA"}}, same); !strings.Contains(w.Header().Get("Location"), "done=register-first") {
		t.Fatalf("credential before registering: %q", w.Header().Get("Location"))
	}
	if w := influencerDo(mux, ana, "POST", "/influencer", url.Values{"intent": {"register"}, "display_name": {"Ana Ruiz"}, "classification": {"accountant"}, "summary": {"Monthly books"}}, same); w.Code != http.StatusSeeOther {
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
	if w := influencerDo(mux, admin, "POST", verify, url.Values{"outcome": {"verified"}, "method": {""}}, same); !strings.Contains(w.Header().Get("Location"), "done=invalid") {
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
	if w := influencerDo(mux, ana, "POST", "/influencer/credentials", url.Values{"kind": {"degree"}, "title": {"BBA"}}, same); !strings.Contains(w.Header().Get("Location"), "done=register-first") {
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

// Review of #1222: withdrawing is final until the person deliberately
// registers again. An old edit form never reactivates a registration or
// overwrites newer details, a credential can't be marked verified while
// the registration is withdrawn (revoking still works), and the pages show
// only the server's own messages.
func TestInfluencerWithdrawalReRegistrationAndStaleForms(t *testing.T) {
	mux := influencerMux(t)
	pool, ctx := prospectPool(t)
	cam := newInfluencerUser(t, ctx, "cam")
	same := "same-origin"
	details := func(extra url.Values) url.Values {
		v := url.Values{"display_name": {"Cam Lee"}, "classification": {"accountant"}, "summary": {"Payroll"}}
		for k, x := range extra {
			v[k] = x
		}
		return v
	}
	location := func(w *httptest.ResponseRecorder) string { return w.Header().Get("Location") }

	if w := influencerDo(mux, cam, "POST", "/influencer", details(url.Values{"intent": {"register"}}), same); !strings.Contains(location(w), "done=registered") {
		t.Fatalf("register: %q", location(w))
	}
	// A second registration form (double tap, old tab) changes nothing.
	if w := influencerDo(mux, cam, "POST", "/influencer", details(url.Values{"intent": {"register"}, "display_name": {"Other"}}), same); !strings.Contains(location(w), "done=already") {
		t.Fatalf("second register: %q", location(w))
	}
	inf, err := repository.GetInfluencer(ctx, pool, cam.User.ID)
	if err != nil || inf.DisplayName != "Cam Lee" {
		t.Fatalf("after second register: %+v %v", inf, err)
	}
	oldSeen := fmt.Sprint(inf.UpdatedAt.UnixMicro())

	// An edit with the current version saves; the same old version again is stale.
	if w := influencerDo(mux, cam, "POST", "/influencer", details(url.Values{"seen": {oldSeen}, "summary": {"Payroll and books"}}), same); !strings.Contains(location(w), "done=saved") {
		t.Fatalf("edit: %q", location(w))
	}
	if w := influencerDo(mux, cam, "POST", "/influencer", details(url.Values{"seen": {oldSeen}, "summary": {"Old tab"}}), same); !strings.Contains(location(w), "done=stale") {
		t.Fatalf("stale edit: %q", location(w))
	}
	if inf, _ = repository.GetInfluencer(ctx, pool, cam.User.ID); inf.Summary != "Payroll and books" {
		t.Fatalf("a stale form overwrote newer details: %q", inf.Summary)
	}

	if w := influencerDo(mux, cam, "POST", "/influencer/credentials", url.Values{"kind": {"license"}, "title": {"Enrolled Agent"}}, same); !strings.Contains(location(w), "done=credential-added") {
		t.Fatalf("add credential: %q", location(w))
	}
	inf, _ = repository.GetInfluencer(ctx, pool, cam.User.ID)
	cred := inf.Credentials[0]
	currentSeen := fmt.Sprint(inf.UpdatedAt.UnixMicro())
	influencerDo(mux, cam, "POST", "/influencer/withdraw", nil, same)

	// An edit form opened before the withdrawal doesn't reactivate it.
	if w := influencerDo(mux, cam, "POST", "/influencer", details(url.Values{"seen": {currentSeen}}), same); !strings.Contains(location(w), "done=stale") {
		t.Fatalf("edit after withdrawal: %q", location(w))
	}
	if inf, _ = repository.GetInfluencer(ctx, pool, cam.User.ID); inf.Active() {
		t.Fatal("an edit form reactivated a withdrawn registration")
	}

	// While withdrawn: no verification, but a revocation is recorded.
	admin := domain.Account{User: domain.User{ID: cam.User.ID, Email: influencerAdmin}, PlatformAdmin: true}
	verify := fmt.Sprintf("/admin/influencers/credentials/%d/verify", cred.ID)
	if w := influencerDo(mux, admin, "POST", verify, url.Values{"outcome": {"verified"}, "method": {"Issuer lookup"}}, same); !strings.Contains(location(w), "done=withdrawn") {
		t.Fatalf("verify while withdrawn: %q", location(w))
	}
	if w := influencerDo(mux, admin, "POST", verify, url.Values{"outcome": {"revoked"}, "method": {"Expired"}}, same); !strings.Contains(location(w), "done=recorded") {
		t.Fatalf("revoke while withdrawn: %q", location(w))
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM influencer_verifications WHERE credential_id = $1`, cred.ID).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("history rows = %d (%v), want only the revocation", rows, err)
	}

	// Registering again is a deliberate step, and the credential and its history stay.
	page := influencerDo(mux, cam, "GET", "/influencer", nil, same).Body.String()
	if !strings.Contains(page, "Register again") || !strings.Contains(page, `name="intent" value="register"`) {
		t.Fatal("a withdrawn person should see Register again")
	}
	if w := influencerDo(mux, cam, "POST", "/influencer", details(url.Values{"intent": {"register"}}), same); !strings.Contains(location(w), "done=registered") {
		t.Fatalf("register again: %q", location(w))
	}
	if inf, _ = repository.GetInfluencer(ctx, pool, cam.User.ID); !inf.Active() || len(inf.Credentials) != 1 {
		t.Fatalf("after registering again: active=%v creds=%d", inf.Active(), len(inf.Credentials))
	}

	// Only the server's own messages are shown.
	for _, path := range []string{"/influencer?msg=Your+payout+is+ready&done=nonsense", "/admin/influencers?msg=Verified+by+AumKeeper&done=nonsense"} {
		who := cam
		if strings.HasPrefix(path, "/admin") {
			who = admin
		}
		if body := influencerDo(mux, who, "GET", path, nil, same).Body.String(); strings.Contains(body, "payout") || strings.Contains(body, `role="status">Verified`) {
			t.Errorf("%s shows text from the address", path)
		}
	}
}

// A verification recorded while the owner is withdrawing waits for the
// withdrawal and then refuses to mark the credential verified.
func TestInfluencerVerificationWaitsForWithdrawal(t *testing.T) {
	pool, ctx := prospectPool(t)
	dee := newInfluencerUser(t, ctx, "dee")
	if err := repository.RegisterInfluencer(ctx, pool, dee.User.ID, domain.InfluencerInput{DisplayName: "Dee", Classification: "accountant"}); err != nil {
		t.Fatal(err)
	}
	id, err := repository.AddCredential(ctx, pool, dee.User.ID, domain.CredentialInput{Kind: "license", Title: "CPA"})
	if err != nil {
		t.Fatal(err)
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	withdraw, err := pool.Begin(tctx)
	if err != nil {
		t.Fatal(err)
	}
	defer withdraw.Rollback(context.Background())
	if _, err := withdraw.Exec(tctx, `UPDATE influencers SET withdrawn_at = NOW(), updated_at = NOW() WHERE user_id = $1`, dee.User.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- repository.RecordVerification(tctx, pool, influencerAdmin, id, domain.VerificationVerified, "Issuer lookup")
	}()
	select {
	case err := <-done:
		t.Fatalf("verification did not wait for the withdrawal: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := withdraw.Commit(tctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, repository.ErrRegistrationWithdrawn) {
		t.Fatalf("verification after a concurrent withdrawal: %v, want ErrRegistrationWithdrawn", err)
	}
}

// Review of #1222: the page promises only what exists today (no business
// sees anything yet), and hiding is not called removal: the person is told
// what is kept and how to ask for deletion.
func TestInfluencerPageSaysWhatExistsAndWhatIsKept(t *testing.T) {
	mux := influencerMux(t)
	_, ctx := prospectPool(t)
	dee := newInfluencerUser(t, ctx, "dee")
	page := influencerDo(mux, dee, "GET", "/influencer", nil, "same-origin").Body.String()
	for _, want := range []string{"Register your professional skills with AumKeeper", "AumKeeper may contact you", "nothing is shown to businesses yet", "Your name<input"} {
		if !strings.Contains(page, want) {
			t.Errorf("unregistered page lacks %q", want)
		}
	}
	for _, bad := range []string{"Name shown to businesses", "businesses choose", "offer your professional skills"} {
		if strings.Contains(page, bad) {
			t.Errorf("unregistered page still promises %q", bad)
		}
	}
	for _, key := range []string{"removed", "withdrawn"} {
		msg := influencerNotices[key]
		if strings.Contains(msg, "removed") || !strings.Contains(msg, "keeps") || !strings.Contains(msg, "support@aumkeeper.com") {
			t.Errorf("notice %q = %q: must say it is kept and how to ask for deletion", key, msg)
		}
	}
	influencerDo(mux, dee, "POST", "/influencer", url.Values{"intent": {"register"}, "display_name": {"Dee"}, "classification": {"mentor"}}, "same-origin")
	page = influencerDo(mux, dee, "GET", "/influencer", nil, "same-origin").Body.String()
	if !strings.Contains(page, "Withdrawing hides your registration; it does not delete it.") || !strings.Contains(page, "Removing a credential hides it") {
		t.Error("registered page should say withdrawing and removing hide and keep data")
	}
}

// The registration POST is limited per account and per client IP; a refusal
// saves nothing, and other actions are not limited by it.
func TestInfluencerRegistrationRateLimit(t *testing.T) {
	pool, ctx := prospectPool(t)
	mux := http.NewServeMux()
	h := newInfluencerHandler(pool, testAssignments(t, pool), NewRateLimiter(2, time.Hour), NewRateLimiter(3, time.Hour))
	mux.Handle("POST /influencer", h)
	mux.Handle("POST /influencer/withdraw", h)
	reg := func(a domain.Account, name string) string {
		w := influencerDo(mux, a, "POST", "/influencer", url.Values{"intent": {"register"}, "display_name": {name}, "classification": {"mentor"}}, "same-origin")
		return w.Header().Get("Location")
	}
	eve := newInfluencerUser(t, ctx, "eve")
	if loc := reg(eve, "Eve"); !strings.Contains(loc, "done=registered") {
		t.Fatalf("first: %q", loc)
	}
	if loc := reg(eve, "Eve 2"); !strings.Contains(loc, "done=already") {
		t.Fatalf("second: %q", loc)
	}
	// Third from the same account: refused before anything is saved.
	influencerDo(mux, eve, "POST", "/influencer/withdraw", nil, "same-origin")
	if loc := reg(eve, "Eve 3"); !strings.Contains(loc, "done=slow-down") {
		t.Fatalf("over the per-account limit: %q", loc)
	}
	if inf, err := repository.GetInfluencer(ctx, pool, eve.User.ID); err != nil || inf.Active() || inf.DisplayName != "Eve" {
		t.Fatalf("a refused registration saved: %+v %v", inf, err)
	}
	// The three tries above used up this IP's limit, so another account
	// from the same IP is refused too.
	fay := newInfluencerUser(t, ctx, "fay")
	if loc := reg(fay, "Fay"); !strings.Contains(loc, "done=slow-down") {
		t.Fatalf("over the per-IP limit: %q", loc)
	}
	if _, err := repository.GetInfluencer(ctx, pool, fay.User.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("a refused registration saved: %v", err)
	}
}
