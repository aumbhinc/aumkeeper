package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/aispend"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner photographs a menu, corrects it and adds it, through the real
// pages, plan check, spending guard and model client (#1103). Only the
// provider's answer is scripted.
func TestMenuPhotoThroughThePages(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("set TEST_DATABASE_URL to run")
	}
	var calls atomic.Int64
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"id": "m", "type": "message", "role": "assistant", "model": "claude-test", "stop_reason": "end_turn",
			"usage": map[string]int{"input_tokens": 2000, "output_tokens": 300},
			"content": []any{map[string]string{"type": "text", "text": `{"currency":"$","items":[
				{"name":"Chicken Meal","category":"Chicken","price":"","description":"","variants":[{"name":"2 pc","price":"7.99"},{"name":"3 pc","price":""}]},
				{"name":"Fries <b>","category":"Sides","price":"2.49","description":"Family recipe.","variants":[]}]}`}}})
	}))
	defer provider.Close()
	t.Setenv("ANTHROPIC_API_KEY", "test-not-used")
	t.Setenv("ANTHROPIC_BASE_URL", provider.URL)

	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "menu_pages")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	spend, err := aispend.ConfigFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	was := aiSpend
	aiSpend = &aispend.Guard{Pool: pool, Config: spend, Tier: func(context.Context, domain.Workspace) (domain.Tier, error) { return domain.TierIntelligent, nil }}
	t.Cleanup(func() { aiSpend = was })
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), true)
	signIn := func(acct domain.Account, letter string) shopClient {
		t.Helper()
		token := strings.Repeat(letter, 43)
		if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return shopClient{t: t, app: app, token: token}
	}
	acct := newAccount(t, ctx, pool, "food@example.com")
	owner, other := signIn(acct, "m"), signIn(newAccount(t, ctx, pool, "elsewhere@example.com"), "n")
	upload := func(fields map[string]string, files ...[]byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		for k, v := range fields {
			m.WriteField(k, v)
		}
		for n, f := range files {
			w, _ := m.CreateFormFile("file", fmt.Sprintf("menu%d", n))
			w.Write(f)
		}
		m.Close()
		req := httptest.NewRequest(http.MethodPost, "https://app.test/products/import/menu", &body)
		req.AddCookie(&http.Cookie{Name: "aumkeeper_session", Value: owner.token})
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Origin", "https://app.test")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	wants := func(page string, texts ...string) {
		t.Helper()
		for _, w := range texts {
			if !strings.Contains(page, w) {
				t.Errorf("the page doesn't say %q", w)
			}
		}
	}
	// keep writes a page to MENU_PAGES, to look at it in a browser.
	keep := func(name, page string) {
		if dir := os.Getenv("MENU_PAGES"); dir != "" {
			os.WriteFile(dir+"/"+name+".html", []byte(page), 0o644)
		}
	}
	page := owner.page("/products/import")
	wants(page, "From a menu", "allowed to use this menu", "menu-import.js", "Upload and check")
	keep("form", page)

	if rec := upload(nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "choose a PDF or photo") {
		t.Errorf("nothing chosen: %d", rec.Code)
	}
	if rec := upload(map[string]string{"url": "http://127.0.0.1/admin"}); rec.Code != http.StatusSeeOther {
		t.Errorf("a private address: %d", rec.Code)
	} else {
		at := rec.Header().Get("Location")
		for n := 0; n < 100 && strings.Contains(owner.page(at), "Aum is reading"); n++ {
			time.Sleep(50 * time.Millisecond)
		}
		wants(owner.page(at), "This menu couldn't be read", "public web page")
	}
	// A menu kept as a spreadsheet goes straight to the usual check.
	if rec := upload(nil, []byte("Item,Price\nSoup,4.50\n")); rec.Code != http.StatusSeeOther || !strings.Contains(owner.page(rec.Header().Get("Location")), "How your columns are read") {
		t.Errorf("a CSV menu: %d", rec.Code)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the model was asked %d times", n)
	}

	var photo bytes.Buffer
	if err := png.Encode(&photo, image.NewGray(image.Rect(0, 0, 40, 40))); err != nil {
		t.Fatal(err)
	}
	rec := upload(map[string]string{"wording": "1"}, photo.Bytes(), photo.Bytes())
	at := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("a photo: %d", rec.Code)
	}
	for n := 0; n < 100; n++ {
		if page = owner.page(at); !strings.Contains(page, "Aum is reading") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	wants(page, "3 products to add", "1 has no price", "Chicken Meal", "2 pc", `value="7.99"`, "Fries &lt;b&gt;", "Family recipe.", "Compare every name and price", "Check this price", "checked the prices", "Nothing has been added yet")
	keep("check", page)
	var feature string
	if err := pool.QueryRow(ctx, `SELECT feature FROM ai_spend_events WHERE status = 'settled' AND workspace_id = $1`, acct.Workspace.ID).Scan(&feature); err != nil || feature != "menu_import" {
		t.Errorf("the reading wasn't charged to the business: %q %v", feature, err)
	}
	if strings.Contains(owner.page("/products"), "Chicken Meal") {
		t.Error("products were added before the owner approved")
	}
	if rec := other.do(http.MethodGet, at, nil); rec.Code != http.StatusNotFound {
		t.Errorf("another business sees it: %d", rec.Code)
	}
	if rec := other.do(http.MethodPost, at+"/menu", url.Values{"revision": {"1"}, "then": {"add"}}); rec.Code != http.StatusNotFound {
		t.Errorf("another business adds it: %d", rec.Code)
	}

	form := func(revision, then, price string) url.Values {
		return url.Values{"revision": {revision}, "then": {then}, "line": {"0", "1", "2"}, "keep0": {"1"}, "name0": {"Chicken Meal"}, "price0": {"7.99"},
			"name1": {"Chicken Meal"}, "keep2": {"1"}, "name2": {"Fries"}, "price2": {price}}
	}
	if rec := owner.do(http.MethodPost, at+"/menu", form("1", "add", "two")); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Fix the marked items") {
		t.Fatalf("a wrong price: %d", rec.Code)
	}
	// Correct names, right prices, no tick: the page asks before making drafts.
	revision := "2"
	unticked := url.Values{"revision": {revision}, "then": {"add"}, "line": {"0", "1"}, "keep0": {"1"}, "name0": {"Chicken Meal"}, "price0": {"7.99"}, "keep1": {"1"}, "name1": {"Fries"}, "price1": {"2,75"}}
	unticked.Set("confirmed", "1")
	if rec := owner.do(http.MethodPost, at+"/menu", unticked); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `name="confirmed" value="1" checked`) {
		t.Fatalf("one refused price lost the owner's tick: %d", rec.Code)
	}
	unticked.Set("revision", "3")
	unticked.Set("price1", "2.75")
	unticked.Del("confirmed")
	if rec := owner.do(http.MethodPost, at+"/menu", unticked); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Nothing is added yet") || !strings.Contains(rec.Body.String(), "Add all as drafts") {
		t.Fatalf("unticked prices were added without asking: %d", rec.Code)
	}
	again := url.Values{"revision": {"4"}, "then": {"add"}, "confirmed": {"1"}, "line": {"0", "1"}, "keep0": {"1"}, "name0": {"Chicken Meal"}, "price0": {"7.99"}, "keep1": {"1"}, "name1": {"Fries"}, "price1": {"2.75"}}
	for range 2 { // a double tap
		if rec := owner.do(http.MethodPost, at+"/menu", again); rec.Code != http.StatusSeeOther {
			t.Fatalf("add: %d %s", rec.Code, rec.Body)
		}
	}
	if worked, err := newProductImports(pool).Work(ctx); err != nil || !worked {
		t.Fatalf("work: %v %v", worked, err)
	}
	page = owner.page(at)
	wants(page, "2 products added", "2 for sale", "Start a sale", "Undo this import")
	// With only drafts there is nothing to sell yet.
	status := func(to string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE products SET status = $2 WHERE workspace_id = $1`, acct.Workspace.ID, to); err != nil {
			t.Fatal(err)
		}
	}
	status("draft")
	if none := owner.page(at); strings.Contains(none, "Start a sale") || !strings.Contains(none, "0 for sale, 2 not yet") {
		t.Error("drafts alone lead to a sale")
	}
	status("active")
	keep("done", page)
	var drafts, priced int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE price > 0) FROM products WHERE workspace_id = $1 AND status = 'active' AND NOT track_stock AND NOT online_published`, acct.Workspace.ID).Scan(&drafts, &priced); err != nil || drafts != 2 || priced != 2 {
		t.Errorf("%d for sale, %d priced, %v", drafts, priced, err)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the model was asked %d times", n)
	}

	// "Add all as drafts" sells nothing, even with the price box ticked.
	if _, err := pool.Exec(ctx, `DELETE FROM products WHERE workspace_id = $1`, acct.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	second := upload(nil, photo.Bytes()).Header().Get("Location")
	for n := 0; n < 100 && strings.Contains(owner.page(second), "Aum is reading"); n++ {
		time.Sleep(50 * time.Millisecond)
	}
	if rec := owner.do(http.MethodPost, second+"/menu", url.Values{"revision": {"1"}, "then": {"drafts"}, "confirmed": {"1"}, "line": {"0", "1", "2"}, "keep0": {"1"}, "name0": {"Chicken Meal"}, "price0": {"7.99"}, "keep2": {"1"}, "name2": {"Fries"}, "price2": {"2.75"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add as drafts: %d %.600s", rec.Code, rec.Body)
	}
	if worked, err := newProductImports(pool).Work(ctx); err != nil || !worked {
		t.Fatalf("work: %v %v", worked, err)
	}
	wants(owner.page(second), "2 products added", "0 for sale, 2 not yet")

	// Once the free month is over the page says what is needed.
	if tag, err := pool.Exec(ctx, `UPDATE entitlement_grants SET starts_at = now() - interval '60 days', ends_at = now() - interval '30 days' WHERE workspace_id = $1`, acct.Workspace.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("end the free month: %v", err)
	}
	if rec := upload(nil, photo.Bytes()); rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "Excel or CSV") {
		t.Errorf("without the plan: %d", rec.Code)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("the model was asked without the plan")
	}
	if _, err := pool.Exec(ctx, `UPDATE workspace_members SET role = 'member' WHERE user_id = $1`, acct.User.ID); err != nil {
		t.Fatal(err)
	}
	if rec := upload(nil, photo.Bytes()); rec.Code != http.StatusForbidden {
		t.Errorf("a member can read a menu: %d", rec.Code)
	}
}
