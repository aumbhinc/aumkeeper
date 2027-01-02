package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestStockCountStaff: staff count without being told what is expected, mark
// what they aren't sure of, and only an owner or admin changes stock (#458).
func TestStockCountStaff(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_staff")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "staffcount-owner@example.test")
	ws := owner.Workspace.ID
	accounts := repository.NewAccountRepository(repository.New(pool))
	handler := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	login := func(userID int, c string) *browser {
		t.Helper()
		token := strings.Repeat(c, 43)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: handler, cookies: map[string]string{"aumkeeper_session": token}}
	}
	member := func(email, c string) *browser {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, u.ID); err != nil {
			t.Fatal(err)
		}
		return login(u.ID, c)
	}
	office, ann, ben := login(owner.User.ID, "o"), member("ann@staffcount.test", "a"), member("ben@staffcount.test", "b")
	product := func(name string, stock int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, $2, $2, $3) RETURNING id`, ws, name, stock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	apples, beans := product("Apples", 7654), product("Beans", 5)
	stock := func(id, want int) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil || n != want {
			t.Errorf("stock of %d: %d (%v), want %d", id, n, err, want)
		}
	}
	path := func(id int) string { return "/products/counts/" + strconv.Itoa(id) }
	save := func(b *browser, token, area string, into int, counts map[int]int, unsure ...int) int {
		t.Helper()
		form := url.Values{"token": {token}, "area": {area}, "into": {strconv.Itoa(into)}}
		for id, n := range counts {
			form.Set("count-"+strconv.Itoa(id), strconv.Itoa(n))
		}
		for _, id := range unsure {
			form.Set("unsure-"+strconv.Itoa(id), "1")
		}
		rec := b.do(http.MethodPost, "/products/counts", form)
		to, _, _ := strings.Cut(rec.Header().Get("Location"), "?")
		id, _ := strconv.Atoi(strings.TrimPrefix(to, "/products/counts/"))
		if rec.Code != http.StatusSeeOther || id == 0 {
			t.Fatalf("save %s: %d %q", token, rec.Code, to)
		}
		return id
	}
	act := func(b *browser, id, want int, pairs ...string) string {
		t.Helper()
		form := url.Values{}
		for i := 0; i < len(pairs); i += 2 {
			form.Set(pairs[i], pairs[i+1])
		}
		rec := b.do(http.MethodPost, path(id), form)
		if rec.Code != want {
			t.Fatalf("%v: %d, want %d", pairs, rec.Code, want)
		}
		return rec.Body.String()
	}
	area := func(count int, name string) string {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `SELECT id FROM stock_count_areas WHERE count_id = $1 AND name = $2`, count, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return strconv.FormatInt(id, 10)
	}

	for _, p := range []string{"/products/counts", "/products/counts/rows?q=apples"} {
		if page := ann.page(p); !strings.Contains(page, "Apples") || strings.Contains(page, "7654") || strings.Contains(page, "expected") {
			t.Errorf("%s should list products to a member without the number expected", p)
		}
	}
	if !strings.Contains(office.page("/products/counts"), "7654") {
		t.Error("an owner sees what is expected")
	}
	for _, p := range []string{"/products/counts/file", "/products/counts/sheet.csv"} {
		if rec := ann.do(http.MethodGet, p, nil); rec.Code != http.StatusForbidden {
			t.Errorf("member GET %s: %d, want 403", p, rec.Code)
		}
	}

	display := save(ann, "display", "Display", 0, map[int]int{apples: 12, beans: 3}, apples)
	page := ann.page(path(display))
	if strings.Contains(page, "7654") || strings.Contains(page, "Difference") || strings.Contains(page, `value="post"`) || !strings.Contains(page, "An owner or admin checks it") {
		t.Error("a member's review shows their numbers, and neither what was expected nor a way to post")
	}
	if rec := ben.do(http.MethodGet, path(display), nil); rec.Code != http.StatusNotFound {
		t.Errorf("another member's count: %d, want 404", rec.Code)
	}
	if !strings.Contains(office.page("/products"), "(1 to check)") || strings.Contains(ann.page("/products"), "to check)") {
		t.Error("the owner, and only the owner, should be told that a count waits")
	}
	for _, action := range []string{"post", "undo", "leave-out", "leave-unsure", "remove-area"} {
		act(ann, display, http.StatusForbidden, "action", action)
	}
	if rec := ann.do(http.MethodGet, path(display)+"/changes.csv", nil); rec.Code != http.StatusForbidden {
		t.Errorf("member download: %d, want 403", rec.Code)
	}

	// Ben's stock room joins Ann's display. Neither can change the other's.
	if id := save(ben, "room", "Stock room", display, map[int]int{apples: 20}); id != display {
		t.Fatalf("stock room led to %d, want %d", id, display)
	}
	again := save(ben, "again", "Display", 0, map[int]int{beans: 9})
	act(ben, again, http.StatusConflict, "action", "join", "into", strconv.Itoa(display))
	act(ben, again, http.StatusForbidden, "action", "join", "into", strconv.Itoa(display), "replace", "1")
	act(ben, display, http.StatusForbidden, "action", "recheck", "product", strconv.Itoa(apples), "area", area(display, "Display"), "number", "1")
	act(ann, display, http.StatusForbidden, "action", "discard")
	act(ben, again, http.StatusSeeOther, "action", "discard")

	// It can't be posted until the unsure number is counted again.
	if page := office.page(path(display)); !strings.Contains(page, "Count these again") || strings.Contains(page, `value="post"`) {
		t.Error("the owner should be asked to settle the unsure number first")
	}
	if body := act(office, display, http.StatusConflict, "action", "post", "apply-all", "exact"); !strings.Contains(body, "Apples must be counted again first") {
		t.Error("posting an unsure number should say which one")
	}
	stock(apples, 7654)
	act(ann, display, http.StatusBadRequest, "action", "recheck", "product", strconv.Itoa(apples), "area", area(display, "Display"), "number", "-1")
	act(ann, display, http.StatusSeeOther, "action", "recheck", "product", strconv.Itoa(apples), "area", area(display, "Display"), "number", "14")
	act(office, display, http.StatusSeeOther, "action", "post")
	stock(apples, 34)
	stock(beans, 3)
	if !strings.Contains(ann.page(path(display)), "Checked and posted") {
		t.Error("the person who counted should see that it was posted")
	}

	// Left out, an unsure product keeps its stock; the rest can be posted.
	second := save(ann, "second", "", 0, map[int]int{apples: 1, beans: 8}, apples)
	act(office, second, http.StatusSeeOther, "action", "leave-unsure")
	act(office, second, http.StatusSeeOther, "action", "post")
	stock(apples, 34)
	stock(beans, 8)
}
