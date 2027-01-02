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

// TestStockCountAreas counts one store in two places (#458). Saved as two
// counts, the stock room's number replaced the display's; as two areas of
// one count, they are added together.
func TestStockCountAreas(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_area")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "area-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "area-neighbor@example.test")
	repos := repository.New(pool)
	accounts, products := repository.NewAccountRepository(repos), repository.NewProductRepository(repos)
	product := func(ws int, name string, stock int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, $2, $2, $3) RETURNING id`, ws, name, stock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ws := owner.Workspace.ID
	apples, beans, corn := product(ws, "Apples", 5), product(ws, "Beans", 5), product(ws, "Corn", 40)
	theirs := product(neighbor.Workspace.ID, "Dates", 1)
	if _, err := pool.Exec(ctx, `INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Carton', 10, 5)`, ws, apples); err != nil {
		t.Fatal(err)
	}
	stock := func(id, want int) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil || n != want {
			t.Errorf("stock of %d: %d (%v), want %d", id, n, err, want)
		}
	}
	counted := func(count, id, want int) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT counted FROM stock_count_lines WHERE count_id = $1 AND product_id = $2`, count, id).Scan(&n); err != nil || n != want {
			t.Errorf("count %d of product %d: %d (%v), want %d", count, id, n, err, want)
		}
	}
	handler := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	login := func(userID int, c string) *browser {
		t.Helper()
		token := strings.Repeat(c, 43)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: handler, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, other := login(owner.User.ID, "a"), login(neighbor.User.ID, "b")
	path := func(id int) string { return "/products/counts/" + strconv.Itoa(id) }
	// save sends the count form, and returns the count it leads to (0 when
	// it was not accepted) and the page.
	save := func(b *browser, token, area string, into int, counts map[int]int) (int, string) {
		t.Helper()
		form := url.Values{"token": {token}, "area": {area}, "into": {strconv.Itoa(into)}}
		for id, n := range counts {
			form.Set("count-"+strconv.Itoa(id), strconv.Itoa(n))
		}
		rec := b.do(http.MethodPost, "/products/counts", form)
		to, _, _ := strings.Cut(rec.Header().Get("Location"), "?")
		id, _ := strconv.Atoi(strings.TrimPrefix(to, "/products/counts/"))
		return id, rec.Body.String()
	}
	draftOf := func(token string) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `SELECT id FROM stock_counts WHERE client_token = $1`, token).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	if page := office.page("/products/counts"); !strings.Contains(page, `name="area"`) || !strings.Contains(page, `data-units="10"`) || strings.Contains(page, `name="into"`) {
		t.Error("the form asks for the area and shows packs; with no open count there is nothing to add to")
	}
	display, _ := save(office, "display", "Display", 0, map[int]int{apples: 12, beans: 3})
	if page := office.page("/products/counts?into=" + strconv.Itoa(display)); !strings.Contains(page, `<option value="`+strconv.Itoa(display)+`" selected>`) ||
		!strings.Contains(page, `data-closed="display `) {
		t.Error("the next area should be offered the open count, and the phone told that Display is saved")
	}
	if id, page := save(office, "noname", " ", display, map[int]int{apples: 1}); id != 0 || !strings.Contains(page, "Name the area you counted") {
		t.Error("an area without a name can't be added")
	}

	// The stock room is added, once however often the form is sent.
	for range 2 {
		if id, _ := save(office, "room", "Stock room", display, map[int]int{apples: 20, corn: 7}); id != display {
			t.Fatalf("stock room led to %d, want %d", id, display)
		}
	}
	counted(display, apples, 32)
	counted(display, beans, 3)
	counted(display, corn, 7)
	page := office.page(path(display))
	for _, want := range []string{"Display 12 + Stock room 20", "No number for Stock room.", "2 products have no number for some areas"} {
		if !strings.Contains(page, want) {
			t.Errorf("the review should say %q", want)
		}
	}
	if room := office.page(path(draftOf("room"))); !strings.Contains(room, "This was added to") {
		t.Error("the added count should lead to the one it is in")
	}

	// The same area again is a question, not a sum.
	if id, page := save(office, "again", "display", display, map[int]int{apples: 13}); id != 0 || !strings.Contains(page, "already has a number for Apples") || !strings.Contains(page, `name="replace" value="1"`) {
		t.Error("an area counted twice should be asked about")
	}
	counted(display, apples, 32)
	again := draftOf("again")
	join := url.Values{"action": {"join"}, "into": {strconv.Itoa(display)}, "replace": {"1"}}
	if rec := office.do(http.MethodPost, path(again), join); rec.Code != http.StatusSeeOther {
		t.Fatalf("replace: %d", rec.Code)
	}
	counted(display, apples, 33)

	// Another business can't add to this count, or add this one to its own.
	mine, page := save(other, "theirs", "Display", display, map[int]int{theirs: 4})
	if mine != 0 || !strings.Contains(page, "no longer open") {
		t.Errorf("adding to another business's count led to %d", mine)
	}
	if rec := other.do(http.MethodPost, path(display), join); rec.Code != http.StatusNotFound {
		t.Errorf("joining another business's count: %d, want 404", rec.Code)
	}
	if rec := other.do(http.MethodPost, path(display), url.Values{"action": {"remove-area"}, "remove": {"1"}}); rec.Code != http.StatusNotFound {
		t.Errorf("removing another business's area: %d, want 404", rec.Code)
	}
	counted(display, apples, 33)

	if rec := office.do(http.MethodPost, path(display), url.Values{"action": {"post"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("post: %d", rec.Code)
	}
	stock(apples, 33)
	stock(beans, 3)
	stock(corn, 7)
	// A posted count takes no more areas; what was counted is kept.
	if id, page := save(office, "late", "Cooler", display, map[int]int{apples: 1}); id != 0 || !strings.Contains(page, "no longer open") {
		t.Error("an area can't be added to a posted count")
	}
	counted(draftOf("late"), apples, 1)

	// A sale between two areas is asked about, and removing an area takes
	// its numbers out.
	first, _ := save(office, "d2", "Display", 0, map[int]int{apples: 13, corn: 7})
	if _, err := products.AdjustStock(ctx, ws, apples, -1, nil, "damaged", "test", owner.User); err != nil {
		t.Fatal(err)
	}
	if id, _ := save(office, "r2", "Stock room", first, map[int]int{apples: 20, beans: 3}); id != first {
		t.Fatalf("second stock room led to %d, want %d", id, first)
	}
	if page := office.page(path(first)); !strings.Contains(page, "This changed after one area was counted and before another.") {
		t.Error("a change between two areas should be explained")
	}
	if rec := office.do(http.MethodPost, path(first), url.Values{"action": {"post"}}); rec.Code != http.StatusConflict {
		t.Errorf("posting without a choice: %d, want 409", rec.Code)
	}
	var room int64
	if err := pool.QueryRow(ctx, `SELECT id FROM stock_count_areas WHERE count_id = $1 AND name = 'Stock room'`, first).Scan(&room); err != nil {
		t.Fatal(err)
	}
	if rec := office.do(http.MethodPost, path(first), url.Values{"action": {"remove-area"}, "remove": {strconv.FormatInt(room, 10)}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("remove area: %d", rec.Code)
	}
	counted(first, apples, 13)
	var lines int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_count_lines WHERE count_id = $1`, first).Scan(&lines); err != nil || lines != 2 {
		t.Errorf("%d lines (%v) after removing the stock room, want 2", lines, err)
	}
}
