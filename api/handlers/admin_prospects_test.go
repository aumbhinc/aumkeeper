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
	mux.Handle("POST /admin/prospects/prepare", h)
	mux.Handle("POST /admin/prospects/{id}/import-draft", h)
	mux.Handle("GET /admin/prospects/{id}/preview", h)
	mux.Handle("GET /admin/prospects/{id}/edit", h)
	mux.Handle("POST /admin/prospects/{id}/info", h)
	mux.Handle("POST /admin/prospects/{id}/items/{item}/edit", h)
	mux.Handle("POST /admin/prospects/{id}/items/{item}/remove", h)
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

// Workspace IDs can restart in other packages, but audit rows survive.
// Count only events from this fixture, without clearing the audit trail.
func prospectAuditStart(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT COALESCE(MAX(id),0) FROM prospect_audit`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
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
	auditStart := prospectAuditStart(t, pool)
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
	pool.QueryRow(ctx, `SELECT count(*) FROM prospect_audit WHERE id > $3 AND workspace_id=$1 AND admin_email=$2 AND action IN ('create','import_draft','preview')`, ws, prospectAdmin, auditStart).Scan(&audited)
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

func TestAdminProspectsEditInfoHoursItems(t *testing.T) {
	pool, ctx := prospectPool(t)
	auditStart := prospectAuditStart(t, pool)
	mux := prospectMux(pool)
	name := fmt.Sprintf("Edit Test %d", time.Now().UnixNano())
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects", url.Values{"name": {name}, "address": {"1 Main St"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("create: %d", w.Code)
	}
	var ws int
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE name=$1 AND unclaimed`, name).Scan(&ws); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/admin/prospects/%d", ws)
	if w := prospectDo(mux, prospectAdmin, "POST", base+"/import-delfina", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("import: %d", w.Code)
	}
	var pid int
	if err := pool.QueryRow(ctx, `SELECT product_id FROM prospect_menu_items WHERE workspace_id=$1 ORDER BY product_id LIMIT 1`, ws).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	var pid2 int
	if err := pool.QueryRow(ctx, `SELECT product_id FROM prospect_menu_items WHERE workspace_id=$1 AND product_id<>$2 ORDER BY product_id LIMIT 1`, ws, pid).Scan(&pid2); err != nil {
		t.Fatal(err)
	}

	// Invalid time zone is rejected and changes nothing.
	bad := url.Values{"name": {"Renamed " + name}, "address": {"2 Side St"}, "timezone": {"Mars/Olympus"}}
	if w := prospectDo(mux, prospectAdmin, "POST", base+"/info", bad); w.Code != http.StatusBadRequest {
		t.Fatalf("bad time zone: %d, want 400", w.Code)
	}
	var cur string
	pool.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1`, ws).Scan(&cur)
	if cur != name {
		t.Fatalf("rejected edit changed the name to %q", cur)
	}

	noTZ := url.Values{"name": {"Renamed " + name}, "address": {"2 Side St"}}
	if w := prospectDo(mux, prospectAdmin, "POST", base+"/info", noTZ); w.Code != http.StatusBadRequest {
		t.Fatalf("empty time zone: %d, want 400", w.Code)
	}

	good := url.Values{"name": {"Renamed " + name}, "address": {"2 Side St"}, "phone": {"555-0100"}, "timezone": {"America/Denver"},
		"category": {"Cafe"}, "opens-1": {"09:00"}, "closes-1": {"17:30"}}
	if w := prospectDo(mux, prospectAdmin, "POST", base+"/info", good); w.Code != http.StatusSeeOther {
		t.Fatalf("edit info: %d %s", w.Code, w.Body.String())
	}
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("%s/items/%d/edit", base, pid), url.Values{
		"name": {"Edited Dish"}, "category": {"Specials"}, "description": {"House made"}, "price": {"12.50"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("edit item: %d %s", w.Code, w.Body.String())
	}
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("%s/items/%d/remove", base, pid2), nil); w.Code != http.StatusSeeOther {
		t.Fatalf("remove item: %d", w.Code)
	}
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("%s/items/%d/edit", base, pid), url.Values{"name": {"x"}, "price": {"abc"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("bad price: %d, want 400", w.Code)
	}

	// Re-import creates only missing items: edits and removals survive.
	if w := prospectDo(mux, prospectAdmin, "POST", base+"/import-delfina", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("re-import: %d", w.Code)
	}
	var reimpCount int
	pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE id=$1 AND name='Edited Dish' AND category='Specials'`, pid).Scan(&reimpCount)
	var refPrice int64
	pool.QueryRow(ctx, `SELECT historical_price_cents FROM prospect_menu_items WHERE product_id=$1`, pid).Scan(&refPrice)
	var st2 string
	pool.QueryRow(ctx, `SELECT status FROM products WHERE id=$1`, pid2).Scan(&st2)
	if reimpCount != 1 || refPrice != 1250 || st2 != "archived" {
		t.Fatalf("re-import overwrote edits: edited=%d price=%d status=%s", reimpCount, refPrice, st2)
	}

	prev := prospectDo(mux, prospectAdmin, "GET", base+"/preview", nil).Body.String()
	for _, want := range []string{"Renamed " + name, "2 Side St", "555-0100", "Monday: 9:00 AM – 5:30 PM", "Edited Dish", "House made", "historical $12.50, unconfirmed"} {
		if !strings.Contains(prev, want) {
			t.Errorf("preview missing %q", want)
		}
	}
	var removed string
	pool.QueryRow(ctx, `SELECT name FROM products WHERE id=$1`, pid2).Scan(&removed)
	if strings.Contains(prev, ">"+removed+"<") {
		t.Errorf("removed item %q still in preview", removed)
	}
	var tz, status string
	var price, online *int64
	pool.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE id=$1`, ws).Scan(&tz)
	pool.QueryRow(ctx, `SELECT status FROM products WHERE id=$1`, pid2).Scan(&status)
	pool.QueryRow(ctx, `SELECT price::bigint, online_price::bigint FROM products WHERE id=$1`, pid).Scan(&price, &online)
	if tz != "America/Denver" || status != "archived" || *price != 0 || online != nil {
		t.Fatalf("tz=%q status=%q price=%v online=%v", tz, status, price, online)
	}
	if w := prospectDo(mux, prospectAdmin, "GET", base+"/edit", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Edited Dish") {
		t.Fatalf("edit page: %d", w.Code)
	}

	// Audit rows carry the admin and a small detail.
	for _, a := range []string{"edit_info", "edit_item", "remove_item"} {
		var n int
		pool.QueryRow(ctx, `SELECT count(*) FROM prospect_audit WHERE id > $4 AND workspace_id=$1 AND admin_email=$2 AND action=$3 AND detail<>'{}'`, ws, prospectAdmin, a, auditStart).Scan(&n)
		if n != 1 {
			t.Errorf("audit %s rows = %d, want 1", a, n)
		}
	}

	// Publishing is still refused after the edits.
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published=true, online_price=1 WHERE id=$1`, pid); err == nil {
		t.Fatal("database allowed publishing an edited unclaimed product")
	}
	if _, err := pool.Exec(ctx, `UPDATE storefronts SET enabled=true WHERE workspace_id=$1`, ws); err == nil {
		t.Fatal("database allowed enabling an edited unclaimed storefront")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO orders (workspace_id, number, customer_id, order_date) VALUES ($1,1,1,CURRENT_DATE)`, ws); err == nil {
		t.Fatal("database allowed an order after edits")
	}

	// Non-admins (including another tenant's owner) get 404 on every new route and change nothing.
	routes := [][2]string{{"GET", base + "/edit"}, {"POST", base + "/info"},
		{"POST", fmt.Sprintf("%s/items/%d/edit", base, pid)}, {"POST", fmt.Sprintf("%s/items/%d/remove", base, pid)}}
	for _, c := range routes {
		if w := prospectDo(mux, "owner-of-another-business@example.test", c[0], c[1], good); w.Code != http.StatusNotFound {
			t.Errorf("non-admin %s %s: %d, want 404", c[0], c[1], w.Code)
		}
	}
	var after string
	pool.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1`, ws).Scan(&after)
	if after != "Renamed "+name {
		t.Fatalf("non-admin changed the workspace: %q", after)
	}

	// A claimed (non-unclaimed) workspace is 404 for the admin too.
	accounts := repository.NewAccountRepository(repository.New(pool))
	u, err := accounts.UpsertUser(ctx, fmt.Sprintf("edit-tenant-%d@example.test", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	other, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Claimed tenant"})
	if err != nil {
		t.Fatal(err)
	}
	cb := fmt.Sprintf("/admin/prospects/%d", other.ID)
	for _, c := range [][2]string{{"GET", cb + "/edit"}, {"POST", cb + "/info"},
		{"POST", fmt.Sprintf("%s/items/%d/edit", cb, pid)}, {"POST", fmt.Sprintf("%s/items/%d/remove", cb, pid)}} {
		if w := prospectDo(mux, prospectAdmin, c[0], c[1], good); w.Code != http.StatusNotFound {
			t.Errorf("claimed workspace %s %s: %d, want 404", c[0], c[1], w.Code)
		}
	}
	var claimedName string
	pool.QueryRow(ctx, `SELECT name FROM workspaces WHERE id=$1`, other.ID).Scan(&claimedName)
	if claimedName != "Claimed tenant" {
		t.Fatalf("claimed workspace was edited: %q", claimedName)
	}
	// An item of this prospect cannot be edited through another prospect's id.
	otherName := "Second " + name
	if w := prospectDo(mux, prospectAdmin, "POST", "/admin/prospects", url.Values{"name": {otherName}, "address": {"2 Main St"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("create second prospect: %d", w.Code)
	}
	var second int
	if err := pool.QueryRow(ctx, `SELECT id FROM workspaces WHERE name=$1 AND unclaimed AND id<>$2`, otherName, ws).Scan(&second); err != nil {
		t.Fatal(err)
	}
	if w := prospectDo(mux, prospectAdmin, "POST", fmt.Sprintf("/admin/prospects/%d/items/%d/remove", second, pid), nil); w.Code != http.StatusNotFound {
		t.Errorf("cross-workspace remove: %d, want 404", w.Code)
	}
}
