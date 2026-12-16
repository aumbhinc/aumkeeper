package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/aum"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// #870 with a synthetic business: only the owner grants and revokes outside
// help, revoking stops access at once, and the owner (not staff) turns the
// store on after claiming.

const specialistTool = "test_specialist_read"

func specialistExec(t *testing.T, pool *pgxpool.Pool) *aum.Executor {
	t.Helper()
	reg, err := aum.NewRegistry(aum.Tool{
		Name: specialistTool, Tier: aum.TierRead, Specialists: true,
		Authorize: func(context.Context, aum.Actor) error { return nil },
		Run: func(context.Context, aum.Actor, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{}`), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &aum.Executor{Tools: reg, Store: aum.NewPGStore(pool)}
}

type specFixture struct {
	pool                   *pgxpool.Pool
	ctx                    context.Context
	ws                     int
	owner, admin, outsider int
	outsiderEmail          string
	adminEmail             string
}

func newSpecFixture(t *testing.T) specFixture {
	t.Helper()
	pool, ctx := prospectPool(t)
	f := specFixture{pool: pool, ctx: ctx}
	n := time.Now().UnixNano()
	user := func(tag string) (int, string) {
		email := fmt.Sprintf("%s-%d@example.test", tag, n)
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO users (email, email_verified_at) VALUES ($1, now()) RETURNING id`, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id, email
	}
	f.owner, _ = user("owner")
	f.admin, f.adminEmail = user("admin")
	f.outsider, f.outsiderEmail = user("specialist")
	if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ($1,$2) RETURNING id`, fmt.Sprintf("Synthetic Cafe %d", n), f.owner).Scan(&f.ws); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1,$2,'owner'),($1,$3,'admin')`, f.ws, f.owner, f.admin); err != nil {
		t.Fatal(err)
	}
	return f
}

func specDo(h http.Handler, ws, uid int, role, method, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	acct := domain.Account{User: domain.User{ID: uid, Email: "x@example.test"}, Workspace: &domain.Workspace{ID: ws}, Role: role}
	req = req.WithContext(WithAccount(req.Context(), acct))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func specMux(exec *aum.Executor, pool *pgxpool.Pool) *http.ServeMux {
	h := NewSpecialistAccessHandler(exec, pool)
	mux := http.NewServeMux()
	mux.Handle("GET /team/specialists", h)
	mux.Handle("POST /team/specialists", h)
	mux.Handle("POST /team/specialists/{id}/revoke", h)
	return mux
}

func TestSpecialistAccessOwnerGrantsAndRevokes(t *testing.T) {
	f := newSpecFixture(t)
	exec := specialistExec(t, f.pool)
	mux := specMux(exec, f.pool)
	grant := url.Values{"email": {f.outsiderEmail}, "tool": {specialistTool}, "days": {"7"}, "consent": {"Set up my menu and opening hours."}}

	// Admins and members cannot see or change outside help, even though
	// they can manage the team.
	for _, role := range []string{domain.RoleAdmin, domain.RoleMember} {
		if w := specDo(mux, f.ws, f.admin, role, "GET", "/team/specialists", nil); w.Code != http.StatusForbidden {
			t.Errorf("%s GET: %d", role, w.Code)
		}
		if w := specDo(mux, f.ws, f.admin, role, "POST", "/team/specialists", grant); w.Code != http.StatusForbidden {
			t.Errorf("%s grant: %d", role, w.Code)
		}
	}
	// A session that claims to be owner but isn't is refused by the
	// executor's database check.
	if w := specDo(mux, f.ws, f.admin, domain.RoleOwner, "POST", "/team/specialists", grant); w.Code == http.StatusSeeOther {
		t.Fatal("a non-owner with an owner role in the session granted access")
	}

	if w := specDo(mux, f.ws, f.owner, domain.RoleOwner, "GET", "/team/specialists", nil); w.Code != 200 || !strings.Contains(w.Body.String(), specialistTool) {
		t.Fatalf("owner page: %d %s", w.Code, w.Body.String())
	}
	for name, form := range map[string]url.Values{
		"no account":  {"email": {"nobody-870@example.test"}, "tool": {specialistTool}, "days": {"7"}, "consent": {"Set up my menu please."}},
		"team member": {"email": {f.adminEmail}, "tool": {specialistTool}, "days": {"7"}, "consent": {"Set up my menu please."}},
		"too long":    {"email": {f.outsiderEmail}, "tool": {specialistTool}, "days": {"31"}, "consent": {"Set up my menu please."}},
		"no tool":     {"email": {f.outsiderEmail}, "days": {"7"}, "consent": {"Set up my menu please."}},
	} {
		if w := specDo(mux, f.ws, f.owner, domain.RoleOwner, "POST", "/team/specialists", form); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, w.Code)
		}
	}

	if w := specDo(mux, f.ws, f.owner, domain.RoleOwner, "POST", "/team/specialists", grant); w.Code != http.StatusSeeOther {
		t.Fatalf("grant: %d %s", w.Code, w.Body.String())
	}
	store := aum.NewPGStore(f.pool)
	id, err := store.Access(f.ctx, f.ws, f.outsider, specialistTool, time.Now())
	if err != nil || id <= 0 {
		t.Fatalf("access after grant: %d %v", id, err)
	}
	if other, _ := store.Access(f.ctx, f.ws, f.outsider, "some_other_tool", time.Now()); other != 0 {
		t.Fatal("grant reached a tool it did not name")
	}
	if _, err := exec.Execute(f.ctx, aum.Actor{WorkspaceID: f.ws, UserID: f.outsider}, specialistTool, "spec-870-0001", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("specialist run with grant: %v", err)
	}

	// Another business's owner cannot revoke (or see) this grant.
	g := newSpecFixture(t)
	if w := specDo(mux, g.ws, g.owner, domain.RoleOwner, "POST", fmt.Sprintf("/team/specialists/%d/revoke", id), nil); w.Code != http.StatusNotFound {
		t.Fatalf("cross-business revoke: %d", w.Code)
	}

	if w := specDo(mux, f.ws, f.owner, domain.RoleOwner, "POST", fmt.Sprintf("/team/specialists/%d/revoke", id), nil); w.Code != http.StatusSeeOther {
		t.Fatalf("revoke: %d", w.Code)
	}
	if id, _ := store.Access(f.ctx, f.ws, f.outsider, specialistTool, time.Now()); id != 0 {
		t.Fatal("access survived revocation")
	}
	if _, err := exec.Execute(f.ctx, aum.Actor{WorkspaceID: f.ws, UserID: f.outsider}, specialistTool, "spec-870-0002", json.RawMessage(`{}`)); err == nil {
		t.Fatal("specialist ran a tool after revocation")
	}
	var events []string
	rows, _ := f.pool.Query(f.ctx, `SELECT event FROM aum_access_events WHERE workspace_id=$1 ORDER BY id`, f.ws)
	for rows.Next() {
		var e string
		rows.Scan(&e)
		events = append(events, e)
	}
	if got := strings.Join(events, ","); !strings.Contains(got, "grant") || !strings.Contains(got, "revoke") {
		t.Fatalf("audit events = %q", got)
	}
	if w := specDo(mux, f.ws, f.owner, domain.RoleOwner, "GET", "/team/specialists", nil); !strings.Contains(w.Body.String(), "revoked") {
		t.Fatal("owner page does not show the revocation")
	}
}

// The store stays closed while a business is a prospect, whoever asks, and
// opens once its owner has claimed it and turns it on.
func TestClaimedProspectOwnerActivatesStore(t *testing.T) {
	pool, ctx := prospectPool(t)
	ws, err := repository.CreateProspect(ctx, pool, prospectAdmin, repository.ProspectInput{
		Name: fmt.Sprintf("Synthetic Diner %d", time.Now().UnixNano()), Address: "2 Test Ave, Testville, TX 00000", Category: "Restaurant"})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.PublishPickupStorefront(ctx, pool, ws); err == nil {
		t.Fatal("an unclaimed business went live")
	}
	// The claim itself is #869 (PR #881); here only its result matters:
	// an owner and unclaimed=false.
	var uid int
	if err := pool.QueryRow(ctx, `INSERT INTO users (email, email_verified_at) VALUES ($1, now()) RETURNING id`,
		fmt.Sprintf("diner-owner-%d@example.test", time.Now().UnixNano())).Scan(&uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET unclaimed=false, created_by=$2 WHERE id=$1`, ws, uid); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	pool.QueryRow(ctx, `SELECT enabled FROM storefronts WHERE workspace_id=$1`, ws).Scan(&enabled)
	if enabled {
		t.Fatal("claiming turned the store on")
	}
	if err := repository.PublishPickupStorefront(ctx, pool, ws); err != nil {
		t.Fatalf("owner turning the store on: %v", err)
	}
	pool.QueryRow(ctx, `SELECT enabled FROM storefronts WHERE workspace_id=$1`, ws).Scan(&enabled)
	if !enabled {
		t.Fatal("store not live after the owner turned it on")
	}
}
