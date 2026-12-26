package handlers

import (
	"context"
	"crypto/sha256"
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
	"aumkeeper/internal/httpsec"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

type claimMail struct {
	mu   sync.Mutex
	sent []mailer.Message
}

func (m *claimMail) Send(_ context.Context, msg mailer.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return nil
}

var claimTokenRE = regexp.MustCompile(`/claim/([A-Za-z0-9_-]{43})`)

type claimEnv struct {
	auditStart int64
	pool       *pgxpool.Pool
	ctx        context.Context
	mux        *http.ServeMux
	mail       *claimMail
	ws         int
}

func newClaimEnv(t *testing.T) *claimEnv {
	t.Helper()
	pool, ctx := prospectPool(t)
	mm := &claimMail{}
	sessions := services.NewOnboardingService(repository.NewAccountRepository(repository.New(pool)), mm)
	svc := services.NewOwnerClaimService(pool, sessions, mm)
	admin := NewAdminProspectsHandlerWithClaims(pool, func(e string) bool { return e == prospectAdmin }, svc, "https://claim.example.test")
	claim := NewOwnerClaimHandler(svc, "https://claim.example.test", false)
	mux := http.NewServeMux()
	for _, p := range []string{"GET /admin/prospects", "POST /admin/prospects", "POST /admin/prospects/{id}/import-delfina",
		"GET /admin/prospects/{id}/preview", "GET /admin/prospects/{id}/edit", "POST /admin/prospects/{id}/claim", "POST /admin/prospects/{id}/claim/revoke",
		"POST /admin/prospects/{id}/info", "POST /admin/prospects/{id}/items/{item}/edit", "POST /admin/prospects/{id}/items/{item}/remove"} {
		mux.Handle(p, admin)
	}
	mux.Handle("GET /claim/{token}", claim)
	mux.Handle("POST /claim/{token}", claim)
	e := &claimEnv{auditStart: prospectAuditStart(t, pool), pool: pool, ctx: ctx, mux: mux, mail: mm}
	name := fmt.Sprintf("Claim Test %d", time.Now().UnixNano())
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects", url.Values{"name": {name}, "address": {"1 Main St"}, "timezone": {"America/Denver"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", w.Code)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE name=$1`, name).Scan(&e.ws); err != nil {
		t.Fatal(err)
	}
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/import-delfina", e.ws), nil); w.Code != http.StatusSeeOther {
		t.Fatalf("import: %d", w.Code)
	}
	return e
}

func (e *claimEnv) invite(t *testing.T, email string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	before := len(e.mail.sent)
	w := prospectDo(e.mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/claim", e.ws), url.Values{"email": {email}, "confirm": {"yes"}})
	if w.Code != http.StatusSeeOther {
		return "", w
	}
	if len(e.mail.sent) != before+1 {
		t.Fatalf("emails sent = %d, want %d", len(e.mail.sent), before+1)
	}
	m := claimTokenRE.FindStringSubmatch(e.mail.sent[before].Body)
	if m == nil || e.mail.sent[before].To != email {
		t.Fatalf("claim email missing token or wrong recipient: %+v", e.mail.sent[before])
	}
	return m[1], w
}

func (e *claimEnv) claim(method, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/claim/"+token, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	e.mux.ServeHTTP(w, req)
	return w
}

func uniqueEmail(p string) string { return fmt.Sprintf("%s-%d@example.test", p, time.Now().UnixNano()) }

func TestOwnerClaimInviteEmailOnlyAndAdminGate(t *testing.T) {
	e := newClaimEnv(t)
	email := uniqueEmail("owner")
	base := fmt.Sprintf("/admin/prospects/%d", e.ws)

	// Confirm box required: nothing stored or sent.
	if w := prospectDo(e.mux, prospectAdmin, "POST", base+"/claim", url.Values{"email": {email}}); w.Code != http.StatusBadRequest || len(e.mail.sent) != 0 {
		t.Fatalf("unconfirmed claim: %d, mails %d", w.Code, len(e.mail.sent))
	}
	// Non-admins get 404 and nothing is sent.
	for _, p := range []string{base + "/claim", base + "/claim/revoke"} {
		if w := prospectDo(e.mux, "someone@example.test", "POST", p, url.Values{"email": {email}, "confirm": {"yes"}}); w.Code != http.StatusNotFound {
			t.Errorf("non-admin POST %s: %d, want 404", p, w.Code)
		}
	}
	if len(e.mail.sent) != 0 {
		t.Fatal("non-admin caused an email")
	}

	token, w := e.invite(t, email)
	if strings.Contains(w.Header().Get("Location"), token) || strings.Contains(w.Body.String(), token) {
		t.Fatal("token leaked in the admin response")
	}
	sum := sha256.Sum256([]byte(token))
	var n int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM ownership_claims WHERE workspace_id=$1 AND token_hash=$2 AND email=$3`, e.ws, sum[:], email).Scan(&n)
	if n != 1 {
		t.Fatalf("stored hash rows = %d", n)
	}
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM prospect_audit WHERE workspace_id=$1 AND detail::text LIKE '%'||$2||'%'`, e.ws, token).Scan(&n)
	if n != 0 {
		t.Fatal("token found in audit")
	}
	page := prospectDo(e.mux, prospectAdmin, "GET", base+"/edit", nil)
	if page.Code != http.StatusOK || strings.Contains(page.Body.String(), token) || !strings.Contains(page.Body.String(), email) ||
		!strings.Contains(page.Body.String(), "This sends an email to this address now") {
		t.Fatalf("admin page: %d", page.Code)
	}
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM prospect_audit WHERE id > $3 AND workspace_id=$1 AND admin_email=$2 AND action='claim_invite'`, e.ws, prospectAdmin, e.auditStart).Scan(&n)
	if n != 1 {
		t.Fatalf("claim_invite audit = %d", n)
	}
	// Non-admin cannot revoke; admin can.
	if w := prospectDo(e.mux, prospectAdmin, "POST", base+"/claim/revoke", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	}
	if w := e.claim("GET", token); w.Code != http.StatusNotFound {
		t.Fatalf("revoked token page: %d", w.Code)
	}
	if w := e.claim("POST", token); w.Code != http.StatusNotFound {
		t.Fatalf("revoked token claim: %d", w.Code)
	}
}

func TestOwnerClaimSucceedsOnceAndPreservesData(t *testing.T) {
	e := newClaimEnv(t)
	email := uniqueEmail("owner")
	token, _ := e.invite(t, email)
	var products int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, e.ws).Scan(&products)

	if w := e.claim("GET", token); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Claim Claim Test") {
		t.Fatalf("claim page: %d %s", w.Code, w.Body.String())
	}
	var unclaimed bool
	e.pool.QueryRow(e.ctx, `SELECT unclaimed FROM workspaces WHERE id=$1`, e.ws).Scan(&unclaimed)
	if !unclaimed {
		t.Fatal("opening the link changed the workspace")
	}
	cross := httptest.NewRecorder()
	evil := httptest.NewRequest("POST", "/claim/"+token, nil)
	evil.Header.Set("Origin", "https://evil.test")
	e.mux.ServeHTTP(cross, evil)
	if cross.Code != http.StatusForbidden {
		t.Fatalf("cross-site claim: %d, want 403", cross.Code)
	}
	w := e.claim("POST", token)
	if w.Code != http.StatusSeeOther || !strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), ";"), SessionCookie) {
		t.Fatalf("claim: %d, cookie %v", w.Code, w.Header().Values("Set-Cookie"))
	}
	var role string
	var created int
	var uid int
	e.pool.QueryRow(e.ctx, `SELECT unclaimed, created_by FROM workspaces WHERE id=$1`, e.ws).Scan(&unclaimed, &created)
	e.pool.QueryRow(e.ctx, `SELECT m.user_id, m.role FROM workspace_members m JOIN users u ON u.id=m.user_id WHERE m.workspace_id=$1 AND u.email=$2`, e.ws, email).Scan(&uid, &role)
	if unclaimed || role != "owner" || created != uid || uid == 0 {
		t.Fatalf("unclaimed=%v role=%q created_by=%d user=%d", unclaimed, role, created, uid)
	}
	var members, after, enabled, published int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id=$1`, e.ws).Scan(&members)
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1`, e.ws).Scan(&after)
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM storefronts WHERE workspace_id=$1 AND enabled`, e.ws).Scan(&enabled)
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1 AND online_published`, e.ws).Scan(&published)
	if members != 1 || after != products || products == 0 || enabled != 0 || published != 0 {
		t.Fatalf("members=%d products %d->%d enabled=%d published=%d", members, products, after, enabled, published)
	}
	var claimed int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM ownership_claims WHERE workspace_id=$1 AND accepted_user_id=$2 AND accepted_at IS NOT NULL`, e.ws, uid).Scan(&claimed)
	var audited int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM prospect_audit WHERE id > $2 AND workspace_id=$1 AND action='claimed'`, e.ws, e.auditStart).Scan(&audited)
	if claimed != 1 || audited != 1 {
		t.Fatalf("claim rows=%d audit=%d", claimed, audited)
	}
	// Replay fails and changes nothing.
	if w := e.claim("POST", token); w.Code != http.StatusNotFound {
		t.Fatalf("replay: %d, want 404", w.Code)
	}
	// The admin tool no longer sees the workspace.
	for _, p := range []string{"GET /admin/prospects/%d/edit", "GET /admin/prospects/%d/preview", "POST /admin/prospects/%d/import-delfina", "POST /admin/prospects/%d/claim", "POST /admin/prospects/%d/claim/revoke"} {
		parts := strings.SplitN(fmt.Sprintf(p, e.ws), " ", 2)
		if w := prospectDo(e.mux, prospectAdmin, parts[0], parts[1], url.Values{"email": {uniqueEmail("x")}, "confirm": {"yes"}}); w.Code != http.StatusNotFound {
			t.Errorf("%s after claim: %d, want 404", p, w.Code)
		}
	}
}

// Safari before 16.4 sends Origin and no Sec-Fetch-Site (#1357). The page's
// Referrer-Policy matters too: under no-referrer the browser would send
// "Origin: null", which is refused.
func TestOwnerClaimWithOriginOnly(t *testing.T) {
	e := newClaimEnv(t)
	token, _ := e.invite(t, uniqueEmail("safari-owner"))
	page := e.claim("GET", token)
	if got := page.Header().Get("Referrer-Policy"); page.Code != http.StatusOK || got != "strict-origin" {
		t.Fatalf("claim page: %d, Referrer-Policy %q, want strict-origin", page.Code, got)
	}
	post := func(origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "https://claim.example.test/claim/"+token, nil)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		e.mux.ServeHTTP(w, req)
		return w
	}
	for _, origin := range []string{"https://evil.test", "https://shop.claim.example.test", "null"} {
		if w := post(origin); w.Code != http.StatusForbidden || len(w.Header().Values("Set-Cookie")) != 0 {
			t.Errorf("claim from Origin %q: %d, want 403 and no session", origin, w.Code)
		}
	}
	if w := post("https://claim.example.test"); w.Code != http.StatusSeeOther || !strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), ";"), SessionCookie) {
		t.Fatalf("claim with Origin only: %d, want a redirect and a session", w.Code)
	}
}

func TestOwnerClaimExpiredReplacedAndAlreadyMember(t *testing.T) {
	e := newClaimEnv(t)
	email := uniqueEmail("owner")
	first, _ := e.invite(t, email)
	second, _ := e.invite(t, email)
	if w := e.claim("POST", first); w.Code != http.StatusNotFound {
		t.Fatalf("replaced claim usable: %d", w.Code)
	}
	var open int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM ownership_claims WHERE workspace_id=$1 AND accepted_at IS NULL AND revoked_at IS NULL`, e.ws).Scan(&open)
	if open != 1 {
		t.Fatalf("open claims = %d", open)
	}
	e.pool.Exec(e.ctx, `UPDATE ownership_claims SET expires_at=now()-interval '1 minute' WHERE workspace_id=$1`, e.ws)
	if w := e.claim("POST", second); w.Code != http.StatusNotFound {
		t.Fatalf("expired claim: %d", w.Code)
	}
	if w := e.claim("GET", "short"); w.Code != http.StatusNotFound {
		t.Fatalf("garbage token: %d", w.Code)
	}

	// The email already belongs to another business: refused at creation...
	accounts := repository.NewAccountRepository(repository.New(e.pool))
	busy := uniqueEmail("busy")
	u, err := accounts.UpsertUser(e.ctx, busy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.CreateWorkspace(e.ctx, u.ID, "Busy", domain.Workspace{Name: "Busy tenant"}); err != nil {
		t.Fatal(err)
	}
	if _, w := e.invite(t, busy); w.Code != http.StatusConflict {
		t.Fatalf("invite to member: %d, want 409", w.Code)
	}
	// ...and at acceptance, if they joined one after the email went out.
	late := uniqueEmail("late")
	token, _ := e.invite(t, late)
	u2, err := accounts.UpsertUser(e.ctx, late)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := accounts.CreateWorkspace(e.ctx, u2.ID, "Late", domain.Workspace{Name: "Late tenant"}); err != nil {
		t.Fatal(err)
	}
	if w := e.claim("POST", token); w.Code != http.StatusConflict {
		t.Fatalf("claim by existing member: %d, want 409", w.Code)
	}
	var unclaimed bool
	var members, accepted int
	e.pool.QueryRow(e.ctx, `SELECT unclaimed FROM workspaces WHERE id=$1`, e.ws).Scan(&unclaimed)
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id=$1`, e.ws).Scan(&members)
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM ownership_claims WHERE workspace_id=$1 AND accepted_at IS NOT NULL`, e.ws).Scan(&accepted)
	if !unclaimed || members != 0 || accepted != 0 {
		t.Fatalf("refused claim changed state: unclaimed=%v members=%d accepted=%d", unclaimed, members, accepted)
	}
}

func TestOwnerClaimConcurrentExactlyOne(t *testing.T) {
	e := newClaimEnv(t)
	email := uniqueEmail("owner")
	token, _ := e.invite(t, email)
	codes := make([]int, 2)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = e.claim("POST", token).Code
		}()
	}
	close(start)
	wg.Wait()
	ok, notFound := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusSeeOther:
			ok++
		case http.StatusNotFound:
			notFound++
		}
	}
	var owners int
	e.pool.QueryRow(e.ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id=$1 AND role='owner'`, e.ws).Scan(&owners)
	if ok != 1 || notFound != 1 || owners != 1 {
		t.Fatalf("codes=%v owners=%d, want exactly one success", codes, owners)
	}
}

// Accepting a claim link needs no session, so another site must not be able
// to post it for a visitor whose old browser sends neither Origin nor
// Sec-Fetch-Site (review of #1361).
func TestOwnerClaimRefusesAPostWithNoOrigin(t *testing.T) {
	e := newClaimEnv(t)
	token, _ := e.invite(t, uniqueEmail("claim-no-origin"))
	req := httptest.NewRequest(http.MethodPost, "https://claim.example.test/claim/"+token, nil)
	req.Header.Set("Referer", "https://evil.test/lure.html")
	w := httptest.NewRecorder()
	httpsec.SameOrigin(e.mux, nil).ServeHTTP(w, req)
	if signedIn := strings.Contains(strings.Join(w.Header().Values("Set-Cookie"), ";"), SessionCookie); w.Code != http.StatusForbidden || signedIn {
		t.Errorf("status %d, session cookie set=%t; want 403 and no session", w.Code, signedIn)
	}
}
