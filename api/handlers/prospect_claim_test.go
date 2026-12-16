package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/prospectimport"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Tests for #869 use a synthetic business only. No email is sent anywhere.

func claimMux(pool *pgxpool.Pool, sessions map[string]int) *http.ServeMux {
	inv := NewProspectOwnerInviteHandler(pool, func(e string) bool { return e == prospectAdmin }, "https://app.test", false)
	lookup := func(ctx context.Context, session string) (domain.Account, error) {
		uid, ok := sessions[session]
		if !ok {
			return domain.Account{}, errors.New("not signed in")
		}
		var a domain.Account
		err := pool.QueryRow(ctx, `SELECT id, email, email_verified_at FROM users WHERE id=$1`, uid).Scan(&a.User.ID, &a.User.Email, &a.User.EmailVerifiedAt)
		if err != nil {
			return a, err
		}
		var ws int
		if pool.QueryRow(ctx, `SELECT workspace_id FROM workspace_members WHERE user_id=$1`, uid).Scan(&ws) == nil {
			a.Workspace = &domain.Workspace{ID: ws}
		}
		return a, nil
	}
	mux := http.NewServeMux()
	mux.Handle("GET /admin/prospects/{id}/owner", inv)
	mux.Handle("POST /admin/prospects/{id}/owner-invite", inv)
	mux.Handle("POST /admin/prospects/{id}/owner-invite/revoke", inv)
	mux.Handle("/claim", NewProspectClaimHandler(pool, lookup))
	return mux
}

func claimDo(mux http.Handler, session, method, path string, form url.Values, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", origin)
	if session != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: session})
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

var claimLinkRE = regexp.MustCompile(`https://app\.test/claim\?token=([A-Za-z0-9_-]{43})`)

type claimFixture struct {
	pool  *pgxpool.Pool
	ctx   context.Context
	mux   *http.ServeMux
	sess  map[string]int
	ws    int
	owner string
}

func newClaimFixture(t *testing.T) *claimFixture {
	t.Helper()
	pool, ctx := prospectPool(t)
	f := &claimFixture{pool: pool, ctx: ctx, sess: map[string]int{}}
	f.mux = claimMux(pool, f.sess)
	n := time.Now().UnixNano()
	ws, err := repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{
		Name: fmt.Sprintf("Synthetic Taqueria %d", n), Address: "1 Test St, Testville, TX 00000",
		TimeZone: "America/Denver", Category: "Restaurant"})
	if err != nil {
		t.Fatal(err)
	}
	price := int64(899)
	if _, _, err := repository.ImportProspectDraft(ctx, pool, prospectAdmin, ws, prospectimport.Draft{
		Name: "Synthetic Taqueria", Address: "1 Test St",
		Menu: []prospectimport.MenuItem{
			{Name: "Test Taco", Category: "Tacos", HistoricalPriceCents: &price, Source: "https://example.test/menu"},
			{Name: "Test Horchata", Category: "Drinks", Source: "https://example.test/menu"},
		}}); err != nil {
		t.Fatal(err)
	}
	f.ws = ws
	f.owner = fmt.Sprintf("owner-%d@example.test", n)
	return f
}

// user makes a signed-up user and a fake session for them.
func (f *claimFixture) user(t *testing.T, email string, verified bool) string {
	t.Helper()
	var at *time.Time
	if verified {
		now := time.Now()
		at = &now
	}
	var id int
	if err := f.pool.QueryRow(f.ctx, `INSERT INTO users (email, email_verified_at) VALUES ($1,$2) RETURNING id`, email, at).Scan(&id); err != nil {
		t.Fatal(err)
	}
	s := fmt.Sprintf("sess-%d", id)
	f.sess[s] = id
	return s
}

func (f *claimFixture) invite(t *testing.T, email string) string {
	t.Helper()
	w := claimDo(f.mux, "", "POST", fmt.Sprintf("/admin/prospects/%d/owner-invite", f.ws), url.Values{"email": {email}}, "same-origin")
	m := claimLinkRE.FindStringSubmatch(w.Body.String())
	if w.Code != http.StatusOK || m == nil {
		t.Fatalf("invite: %d %s", w.Code, w.Body.String())
	}
	return m[1]
}

func (f *claimFixture) auditCount(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM prospect_audit WHERE workspace_id=$1 AND action=$2`, f.ws, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The admin gate is in front of these handlers; with no account in the
// context (or a non-admin one) every owner-invite route is 404.
func adminCtxMux(mux http.Handler, email string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acct := domain.Account{User: domain.User{ID: 1, Email: email}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
		mux.ServeHTTP(w, r.WithContext(WithAccount(r.Context(), acct)))
	})
}

func TestProspectOwnerClaimVerifiedAtomicAudited(t *testing.T) {
	f := newClaimFixture(t)
	admin := adminCtxMux(f.mux, prospectAdmin)
	stranger := adminCtxMux(f.mux, "owner-of-another-business@example.test")
	f.mux = http.NewServeMux()
	f.mux.Handle("/admin/", admin)
	f.mux.Handle("/claim", admin)

	for _, c := range [][2]string{{"GET", "/owner"}, {"POST", "/owner-invite"}, {"POST", "/owner-invite/revoke"}} {
		if w := claimDo(stranger, "", c[0], fmt.Sprintf("/admin/prospects/%d%s", f.ws, c[1]), url.Values{"email": {f.owner}}, "same-origin"); w.Code != http.StatusNotFound {
			t.Errorf("non-admin %s %s: %d, want 404", c[0], c[1], w.Code)
		}
	}
	if w := claimDo(f.mux, "", "POST", fmt.Sprintf("/admin/prospects/%d/owner-invite", f.ws), url.Values{"email": {"not an email"}}, "same-origin"); !strings.Contains(w.Body.String(), "valid email") {
		t.Fatalf("bad email accepted: %s", w.Body.String())
	}

	first := f.invite(t, f.owner)
	token := f.invite(t, f.owner) // a resend replaces the first link
	var open int
	f.pool.QueryRow(f.ctx, `SELECT count(*) FROM prospect_owner_invites WHERE workspace_id=$1 AND claimed_at IS NULL AND revoked_at IS NULL`, f.ws).Scan(&open)
	if open != 1 {
		t.Fatalf("open invites = %d, want 1", open)
	}
	var stored int
	f.pool.QueryRow(f.ctx, `SELECT count(*) FROM prospect_owner_invites WHERE token_hash=convert_to($1,'UTF8')`, token).Scan(&stored)
	if stored != 0 {
		t.Fatal("raw token stored")
	}

	// Not signed in: told to sign in, and the full email is not shown.
	w := claimDo(f.mux, "", "GET", "/claim?token="+token, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Sign in with that email") || strings.Contains(w.Body.String(), f.owner) {
		t.Fatalf("signed-out claim page: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("X-Robots-Tag") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("claim page must be noindex and no-store")
	}
	if w := claimDo(f.mux, "", "GET", "/claim?token="+first, nil, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("replaced link still works: %d", w.Code)
	}

	other := f.user(t, "someone-else-"+f.owner, true)
	unverified := ""
	if w := claimDo(f.mux, other, "POST", "/claim", url.Values{"token": {token}}, "same-origin"); w.Code != http.StatusConflict {
		t.Fatalf("wrong email claim: %d", w.Code)
	}
	if w := claimDo(f.mux, other, "POST", "/claim", url.Values{"token": {token}}, "cross-site"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site claim: %d", w.Code)
	}
	unverified = f.user(t, f.owner, false)
	if w := claimDo(f.mux, unverified, "POST", "/claim", url.Values{"token": {token}}, "same-origin"); w.Code != http.StatusConflict {
		t.Fatalf("unverified claim: %d", w.Code)
	}
	if n := f.auditCount(t, "owner_claim_refused"); n != 2 {
		t.Fatalf("refused claims audited = %d, want 2", n)
	}

	// Verify the owner's email the way sign-in does, then claim.
	f.pool.Exec(f.ctx, `UPDATE users SET email_verified_at=now() WHERE email=$1`, f.owner)
	owner := unverified
	var products int
	f.pool.QueryRow(f.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, f.ws).Scan(&products)
	if w := claimDo(f.mux, owner, "GET", "/claim?token="+token, nil, ""); !strings.Contains(w.Body.String(), "<button>Claim") {
		t.Fatalf("owner sees no claim button: %s", w.Body.String())
	}
	w = claimDo(f.mux, owner, "POST", "/claim", url.Values{"token": {token}}, "same-origin")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/dashboard?claimed=1" {
		t.Fatalf("claim: %d %s", w.Code, w.Body.String())
	}

	var (
		unclaimed, enabled bool
		createdBy, owners  int
		published, after   int
		status             string
	)
	f.pool.QueryRow(f.ctx, `SELECT unclaimed, created_by FROM workspaces WHERE id=$1`, f.ws).Scan(&unclaimed, &createdBy)
	f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id=$1 AND role='owner'`, f.ws).Scan(&owners)
	f.pool.QueryRow(f.ctx, `SELECT enabled FROM storefronts WHERE workspace_id=$1`, f.ws).Scan(&enabled)
	f.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE online_published), count(*) FROM products WHERE workspace_id=$1`, f.ws).Scan(&published, &after)
	f.pool.QueryRow(f.ctx, `SELECT status FROM subscriptions WHERE workspace_id=$1`, f.ws).Scan(&status)
	if unclaimed || createdBy != f.sess[owner] || owners != 1 {
		t.Fatalf("after claim: unclaimed=%v created_by=%d owners=%d", unclaimed, createdBy, owners)
	}
	if enabled || published != 0 || after != products || products != 2 {
		t.Fatalf("claim changed the store: enabled=%v published=%d products %d→%d", enabled, published, products, after)
	}
	if status != domain.SubTrialing {
		t.Fatalf("subscription = %q", status)
	}
	if n := f.auditCount(t, "owner_claimed"); n != 1 {
		t.Fatalf("owner_claimed audited %d times", n)
	}

	// Replay, re-invite and revoke after the claim all fail.
	if w := claimDo(f.mux, owner, "POST", "/claim", url.Values{"token": {token}}, "same-origin"); w.Code != http.StatusConflict {
		t.Fatalf("replayed claim: %d", w.Code)
	}
	if w := claimDo(f.mux, "", "POST", fmt.Sprintf("/admin/prospects/%d/owner-invite", f.ws), url.Values{"email": {"x@example.test"}}, "same-origin"); w.Code != http.StatusNotFound {
		t.Fatalf("invite after claim: %d", w.Code)
	}
	if w := claimDo(f.mux, "", "GET", fmt.Sprintf("/admin/prospects/%d/owner", f.ws), nil, ""); !strings.Contains(w.Body.String(), "claimed") {
		t.Fatal("staff page does not show the claim")
	}
}

func TestProspectOwnerClaimExpiryRevokeConcurrency(t *testing.T) {
	f := newClaimFixture(t)
	owner := f.user(t, f.owner, true)
	uid := f.sess[owner]
	hash := func(tok string) []byte {
		h, ok := repository.HashClaimToken(tok)
		if !ok {
			t.Fatal("bad token")
		}
		return h
	}

	// Expired: made eight days ago.
	tok, _, err := repository.CreateOwnerInvite(f.ctx, f.pool, prospectAdmin, f.ws, f.owner, time.Now().Add(-8*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ClaimProspect(f.ctx, f.pool, hash(tok), uid, time.Now()); !errors.Is(err, repository.ErrClaimInvalid) {
		t.Fatalf("expired claim: %v", err)
	}

	// Revoked.
	tok, _, err = repository.CreateOwnerInvite(f.ctx, f.pool, prospectAdmin, f.ws, f.owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.RevokeOwnerInvite(f.ctx, f.pool, prospectAdmin, f.ws, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ClaimProspect(f.ctx, f.pool, hash(tok), uid, time.Now()); !errors.Is(err, repository.ErrClaimInvalid) {
		t.Fatalf("revoked claim: %v", err)
	}
	if n := f.auditCount(t, "owner_invite_revoked"); n != 1 {
		t.Fatalf("revoke audited %d", n)
	}

	// Many simultaneous claims: exactly one wins.
	tok, _, err = repository.CreateOwnerInvite(f.ctx, f.pool, prospectAdmin, f.ws, f.owner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		wins int
	)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := repository.ClaimProspect(f.ctx, f.pool, hash(tok), uid, time.Now()); err == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	var members int
	f.pool.QueryRow(f.ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id=$1`, f.ws).Scan(&members)
	if wins != 1 || members != 1 {
		t.Fatalf("concurrent claims: %d wins, %d members", wins, members)
	}

	// Someone who already runs a business cannot be invited to another.
	g := newClaimFixture(t)
	if _, _, err := repository.CreateOwnerInvite(g.ctx, g.pool, prospectAdmin, g.ws, f.owner, time.Now()); !errors.Is(err, repository.ErrClaimHasWorkspace) {
		t.Fatalf("invite to an existing owner: %v", err)
	}
}
