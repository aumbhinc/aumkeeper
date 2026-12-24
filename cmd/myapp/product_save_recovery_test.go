package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// #1347: an owner on an iPhone saved a product and got a line of plain text;
// reloading it made Safari ask to send the form again. Every answer to a
// product save must be either a redirect (safe to reload) or a page with a
// way back, and a browser that sends only Origin must be able to save.
func TestProductSaveIsRecoverableInSafari(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_save_recovery")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "safari-owner@example.test")
	other := newAccount(t, ctx, pool, "safari-other@example.test")
	token := strings.Repeat("s", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)

	// Safari before 16.4 sends Origin but no Sec-Fetch-Site.
	safari := map[string]string{"Origin": "https://app.test"}
	const accept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
	send := func(method, path, referer, body, contentType string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "https://app.test"+path, strings.NewReader(body))
		req.Header.Set("Accept", accept)
		if body != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		req.AddCookie(&http.Cookie{Name: handlers.SessionCookie, Value: token})
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	const urlencoded = "application/x-www-form-urlencoded"
	const publishing = "/online-store/products"
	post := func(path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return send(http.MethodPost, path, "https://app.test"+path, form.Encode(), urlencoded, headers)
	}

	// Add a product, then price it for the online store.
	if rec := post("/addproduct", url.Values{"name": {"Window repair"}, "price": {"40"}, "status": {"active"}}, safari); rec.Code != http.StatusSeeOther {
		t.Fatalf("add product: %d %q", rec.Code, rec.Body.String())
	}
	var id int
	if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id=$1`, owner.Workspace.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	cents := func() (n int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT COALESCE(online_price*100, 0)::bigint FROM products WHERE id=$1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	save := url.Values{"id": {itoa(id)}, "price": {"45.50"}, "published": {"on"}, "pickup": {"on"}}
	if rec := post(publishing, save, safari); rec.Code != http.StatusSeeOther {
		t.Errorf("online save without Sec-Fetch-Site: %d %q, want a redirect", rec.Code, rec.Body.String())
	} else if cents() != 4550 {
		t.Errorf("online price saved as %d cents", cents())
	}

	// Another site still can't save.
	before := cents()
	evil := url.Values{"id": {itoa(id)}, "price": {"0.01"}, "published": {"on"}, "pickup": {"on"}}
	for _, h := range []map[string]string{{"Origin": "https://evil.test"}, {"Sec-Fetch-Site": "cross-site"}, {"Origin": "null"}} {
		if rec := post(publishing, evil, h); rec.Code != http.StatusForbidden {
			t.Errorf("cross-site save %v: %d, want 403", h, rec.Code)
		}
	}
	if cents() != before {
		t.Error("a cross-site post changed the price")
	}

	// Mistakes the owner can fix go back to the list with the reason. The
	// answer is a redirect, so reloading never sends the form again.
	follow := func(name string, form url.Values, want string) {
		t.Helper()
		rec := post(publishing, form, safari)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther {
			t.Errorf("%s: %d %q, want a redirect", name, rec.Code, rec.Body.String())
			return
		}
		loc, _, _ = strings.Cut(loc, "#")
		if page := send(http.MethodGet, loc, "", "", "", nil); page.Code != http.StatusOK || !strings.Contains(page.Body.String(), want) {
			t.Errorf("%s: %s (%d) does not say %q", name, loc, page.Code, want)
		}
	}
	follow("bad price", url.Values{"id": {itoa(id)}, "price": {"abc"}, "pickup": {"on"}}, "Enter the online price")
	follow("nothing to order", url.Values{"id": {itoa(id)}, "price": {"5"}, "published": {"on"}}, "Turn on pickup or quote requests")
	if _, err := pool.Exec(ctx, `UPDATE products SET online_published=FALSE, min_age=21 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	follow("age-restricted", save, "age-restricted")

	// A form the server refuses before the page's handler sees it answers
	// with a page: what happened, and a link back that is a plain visit.
	page := func(name string, rec *httptest.ResponseRecorder, status int, back string) {
		t.Helper()
		body := rec.Body.String()
		if rec.Code != status {
			t.Errorf("%s: status %d, want %d", name, rec.Code, status)
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: Content-Type %q, want a page: %q", name, rec.Header().Get("Content-Type"), body)
		}
		if !strings.Contains(body, "Nothing was saved") || !strings.Contains(body, `href="`+back+`"`) {
			t.Errorf("%s: no explanation or no link back to %s: %q", name, back, body)
		}
		if strings.Contains(strings.ToLower(body), "reload") {
			t.Errorf("%s: tells the owner to reload, which sends the form again", name)
		}
	}
	const add = "https://app.test/addproduct?next=order"
	cutOff := "--x\r\nContent-Disposition: form-data; name=\"name\"\r\n\r\nCut off"
	multipart := "multipart/form-data; boundary=x"
	page("upload cut off", send(http.MethodPost, "/addproduct", add, cutOff, multipart, safari), http.StatusBadRequest, "/addproduct?next=order")
	stale := url.Values{"name": {"Stale"}, render.BusinessField: {itoa(other.Workspace.ID)}}.Encode()
	page("page of another business", send(http.MethodPost, "/addproduct", add, stale, urlencoded, safari), http.StatusConflict, "/addproduct?next=order")

	// The link back never leaves the site.
	for _, ref := range []string{"https://evil.test/addproduct", "https://app.test//evil.test/x", "javascript:alert(1)", ""} {
		page("link back from "+ref, send(http.MethodPost, "/addproduct", ref, stale, urlencoded, safari), http.StatusConflict, "/dashboard")
	}

	// A script gets plain text it can show, not a page.
	rec := send(http.MethodPost, "/addproduct", add, stale, urlencoded, map[string]string{"Origin": "https://app.test", "Accept": "application/json"})
	if rec.Code != http.StatusConflict || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain") {
		t.Errorf("script write: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
}
