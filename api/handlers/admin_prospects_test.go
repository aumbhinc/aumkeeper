package handlers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

const prospectAdmin = "platform-868@example.test"

func prospectMux(pool *pgxpool.Pool) *http.ServeMux {
	h := NewAdminProspectsHandler(pool, func(e string) bool { return e == prospectAdmin })
	mux := http.NewServeMux()
	mux.Handle("GET /admin/prospects", h)
	mux.Handle("POST /admin/prospects", h)
	mux.Handle("POST /admin/prospects/{id}/import-delfina", h)
	mux.Handle("GET /admin/prospects/{id}/preview", h)
	return mux
}

func prospectDo(mux http.Handler, email, method, path string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	acct := domain.Account{User: domain.User{ID: 1, Email: email}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
	req = req.WithContext(WithAccount(req.Context(), acct))
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func prospectPool(t *testing.T) (*pgxpool.Pool, context.Context) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, ctx
}

func TestAdminProspectsNonAdminDenied(t *testing.T) {
	pool, _ := prospectPool(t)
	mux := prospectMux(pool)
	for _, c := range [][2]string{{"GET", "/admin/prospects"}, {"POST", "/admin/prospects"},
		{"POST", "/admin/prospects/1/import-delfina"}, {"GET", "/admin/prospects/1/preview"}} {
		if w := prospectDo(mux, "owner-of-another-business@example.test", c[0], c[1], url.Values{"name": {"x"}, "address": {"y"}}); w.Code != http.StatusNotFound {
			t.Errorf("%s %s as non-admin: %d, want 404", c[0], c[1], w.Code)
		}
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM workspaces WHERE name='x' AND unclaimed`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("non-admin created a workspace: %d %v", n, err)
	}
}

func TestAdminProspectsCreateImportPreviewIdempotentAndPrivate(t *testing.T) {
	pool, ctx := prospectPool(t)
	mux := prospectMux(pool)
	name := fmt.Sprintf("Delfina Test %d", time.Now().UnixNano())

	w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects", url.Values{
		"name": {name}, "address": {"101 E Octavia St, Sierra Blanca, TX 79851"}, "phone": {"+1 915-369-2901"},
		"timezone": {"America/Denver"}, "category": {"Restaurant"}})
	if w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var ws int
	var created *int
	if err := pool.QueryRow(ctx, `SELECT id, created_by FROM workspaces WHERE name=$1 AND unclaimed`, name).Scan(&ws, &created); err != nil {
		t.Fatal(err)
	}
	if created != nil {
		t.Fatal("unclaimed workspace has an owner account")
	}
	var members int
	pool.QueryRow(ctx, `SELECT count(*) FROM workspace_members WHERE workspace_id=$1`, ws).Scan(&members)
	if members != 0 {
		t.Fatalf("members = %d", members)
	}

	imp := fmt.Sprintf("/admin/prospects/%d/import-delfina", ws)
	if w := prospectDo(mux, prospectAdmin, "POST", imp, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("import: %d %s", w.Code, w.Body.String())
	}
	count := func(q string) int {
		var n int
		if err := pool.QueryRow(ctx, q, ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first := count(`SELECT count(*) FROM products WHERE workspace_id=$1`)
	if first == 0 {
		t.Fatal("nothing imported")
	}
	if w := prospectDo(mux, prospectAdmin, "POST", imp, nil); w.Code != http.StatusSeeOther {
		t.Fatalf("re-import: %d", w.Code)
	}
	if again := count(`SELECT count(*) FROM products WHERE workspace_id=$1`); again != first {
		t.Fatalf("re-import duplicated products: %d -> %d", first, again)
	}
	if n := count(`SELECT count(*) FROM products WHERE workspace_id=$1 AND (price<>0 OR online_price IS NOT NULL OR online_published)`); n != 0 {
		t.Fatalf("%d products priced or published from historical prices", n)
	}

	p := prospectDo(mux, prospectAdmin, "GET", fmt.Sprintf("/admin/prospects/%d/preview", ws), nil)
	if p.Code != http.StatusOK || !strings.Contains(p.Body.String(), "Machaca with Eggs") || !strings.Contains(p.Body.String(), "unconfirmed") {
		t.Fatalf("preview: %d", p.Code)
	}
	if !strings.Contains(p.Header().Get("X-Robots-Tag"), "noindex") || !strings.Contains(p.Body.String(), `content="noindex`) {
		t.Fatal("preview is not noindex")
	}

	// Audit: every action carries the admin's identity.
	var audited int
	pool.QueryRow(ctx, `SELECT count(*) FROM prospect_audit WHERE workspace_id=$1 AND admin_email=$2 AND action IN ('create','import_draft','preview')`, ws, prospectAdmin).Scan(&audited)
	if audited != 4 {
		t.Fatalf("audit rows = %d, want 4 (create, 2 imports, preview)", audited)
	}

	// Another tenant: not an admin, and its own owner preview shows nothing of this workspace.
	if w := prospectDo(mux, "other-tenant@example.test", "GET", fmt.Sprintf("/admin/prospects/%d/preview", ws), nil); w.Code != http.StatusNotFound {
		t.Fatalf("other tenant preview: %d", w.Code)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	u, err := accounts.UpsertUser(ctx, fmt.Sprintf("tenant-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	other, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Other tenant"})
	if err != nil {
		t.Fatal(err)
	}
	ownerPrev := NewStorefrontPreviewHandler(pool, true)
	req := httptest.NewRequest("GET", "/online-store/preview", nil)
	req = req.WithContext(WithAccount(req.Context(), domain.Account{User: u, Workspace: &other, Role: domain.RoleOwner}))
	rec := httptest.NewRecorder()
	ownerPrev.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), "Machaca") {
		t.Fatal("other tenant can see the prospect menu")
	}
	// Import into a real (claimed) workspace is refused.
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/import-delfina", other.ID), nil); w.Code != http.StatusNotFound {
		t.Fatalf("import into claimed workspace: %d, want 404", w.Code)
	}

	// Public store, cart and orders refuse the unclaimed workspace.
	shop := http.NewServeMux()
	shop.Handle("GET /shop/{slug}", NewPublicStorefrontHandler(pool, true))
	shop.Handle("POST /shop/{slug}/cart", NewCartHandler(pool, true))
	var slug string
	pool.QueryRow(ctx, `SELECT slug FROM storefronts WHERE workspace_id=$1`, ws).Scan(&slug)
	for _, c := range [][2]string{{"GET", "/shop/" + slug}, {"POST", "/shop/" + slug + "/cart"}} {
		r := httptest.NewRequest(c[0], c[1], strings.NewReader("product=1&qty=1"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		rr := httptest.NewRecorder()
		shop.ServeHTTP(rr, r)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, want 404", c[0], c[1], rr.Code)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET enabled=true WHERE workspace_id=$1`, ws); err == nil {
		t.Fatal("database allowed enabling an unclaimed storefront")
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published=true, online_price=1 WHERE workspace_id=$1`, ws); err == nil {
		t.Fatal("database allowed publishing an unclaimed product")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date) VALUES ($1,1,1,CURRENT_DATE)`, ws); err == nil {
		t.Fatal("database allowed an order for an unclaimed workspace")
	}
}
