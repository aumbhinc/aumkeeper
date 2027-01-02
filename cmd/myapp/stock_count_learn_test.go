package main

import (
	"context"
	"encoding/json"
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

// TestStockCountLearn counts a shelf that AumKeeper knows nothing about
// (#458): each barcode is explained once, and what has no price is counted
// but never for sale.
func TestStockCountLearn(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_learn")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "learn-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "learn-neighbor@example.test")
	accounts := repository.NewAccountRepository(repository.New(pool))
	member, err := accounts.UpsertUser(ctx, "clerk@learn.test")
	if err != nil {
		t.Fatal(err)
	}
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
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
	office, clerk, other := login(owner.User.ID, "a"), login(member.ID, "b"), login(neighbor.User.ID, "c")

	type answer struct {
		Found, Draft bool
		ID, Units    int
		Name, Pack   string
		Error        string
	}
	learn := func(b *browser, want int, pairs ...string) answer {
		t.Helper()
		form := url.Values{}
		for i := 0; i < len(pairs); i += 2 {
			form.Set(pairs[i], pairs[i+1])
		}
		rec := b.do(http.MethodPost, "/products/counts/learn", form)
		if rec.Code != want {
			t.Fatalf("learn %v: %d, want %d: %s", pairs, rec.Code, want, rec.Body.String())
		}
		var a answer
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	number := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return n
	}

	if page := office.page("/products/counts"); !strings.Contains(page, "No products yet. Scan the first one") || !strings.Contains(page, `id="scan-box"`) {
		t.Error("an empty store should be able to start by scanning")
	}
	if a := learn(clerk, http.StatusUnprocessableEntity, "code", "012345678905", "name", "Crowns", "kind", "one", "price", "5"); !strings.Contains(a.Error, "Only an owner or admin can set a price") {
		t.Errorf("a member setting a price: %+v", a)
	}

	// A new item without a price: counted, not for sale. Sent twice, one product.
	crowns := learn(office, http.StatusOK, "code", "012345678905", "name", " Crowns  Menthol ", "kind", "one")
	if !crowns.Found || !crowns.Draft || crowns.Name != "Crowns Menthol" || crowns.Units != 0 {
		t.Errorf("new item: %+v", crowns)
	}
	if again := learn(office, http.StatusOK, "code", "0012345678905", "name", "Crowns Menthol", "kind", "one"); again.ID != crowns.ID {
		t.Errorf("the same barcode again made product %d, want %d", again.ID, crowns.ID)
	}
	if n := number(`SELECT count(*) FROM products WHERE workspace_id = $1`, ws); n != 1 {
		t.Errorf("%d products, want 1", n)
	}

	// Its carton is a pack of it, and off sale.
	if a := learn(office, http.StatusUnprocessableEntity, "code", "CTN-1", "name", "crowns menthol", "kind", "pack", "units", "10"); !strings.Contains(a.Error, "You already have Crowns Menthol") {
		t.Errorf("a second product of the same name: %+v", a)
	}
	if a := learn(office, http.StatusUnprocessableEntity, "code", "CTN-1", "product", strconv.Itoa(crowns.ID), "kind", "pack", "units", "1"); !strings.Contains(a.Error, "2 or more") {
		t.Errorf("a pack of 1: %+v", a)
	}
	carton := learn(office, http.StatusOK, "code", "CTN-1", "product", strconv.Itoa(crowns.ID), "kind", "pack", "units", "10", "packName", "Carton")
	if carton.ID != crowns.ID || carton.Pack != "Carton" || carton.Units != 10 {
		t.Errorf("carton: %+v", carton)
	}
	if n := number(`SELECT count(*) FROM product_packs WHERE product_id = $1 AND NOT active AND price = 0`, crowns.ID); n != 1 {
		t.Error("a carton without a price must not be for sale")
	}
	// Another barcode of the same carton size joins it.
	learn(office, http.StatusOK, "code", "CTN-2", "product", strconv.Itoa(crowns.ID), "kind", "pack", "units", "10", "packName", "Box")
	if n := number(`SELECT count(*) FROM product_codes c JOIN product_packs k ON k.id = c.pack_id WHERE k.product_id = $1 AND k.name = 'Carton'`, crowns.ID); n != 2 {
		t.Errorf("%d barcodes on the carton, want 2", n)
	}
	// So does another barcode of the item, and its name and price stay.
	learn(office, http.StatusOK, "code", "CRWN-B", "product", strconv.Itoa(crowns.ID), "kind", "one")

	priced := learn(office, http.StatusOK, "code", "CHIPS-1", "name", "Chips 2 oz", "kind", "one", "price", "2.49")
	if priced.Draft || number(`SELECT (price * 100)::int FROM products WHERE id = $1 AND status = 'active'`, priced.ID) != 249 {
		t.Errorf("an item with a price is for sale: %+v", priced)
	}
	if free := learn(office, http.StatusOK, "code", "GUM-1", "name", "Gum", "kind", "one", "price", "0"); !free.Draft {
		t.Error("a price of 0 must not put an item on sale for nothing")
	}
	learn(office, http.StatusUnprocessableEntity, "code", "X-1", "name", "Typo", "kind", "one", "price", "abc")
	learn(office, http.StatusUnprocessableEntity, "code", "X-1", "name", "", "kind", "one")

	// Another business can't use this product, and its codes are its own.
	learn(other, http.StatusUnprocessableEntity, "code", "OTHER-1", "product", strconv.Itoa(crowns.ID), "kind", "one")
	if a := learn(other, http.StatusOK, "code", "012345678905", "name", "Something else", "kind", "one"); a.ID == crowns.ID {
		t.Error("a barcode learned by one business must mean nothing to another")
	}

	// The draft is on the form with its carton, is counted and posted, and is still not for sale.
	page := office.page("/products/counts")
	if !strings.Contains(page, "not for sale yet") || !strings.Contains(page, `data-units="10"`) {
		t.Error("the learned item and its carton should be on the count form")
	}
	rec := office.do(http.MethodPost, "/products/counts", url.Values{"token": {"learned"}, "count-" + strconv.Itoa(crowns.ID): {"44"}})
	to := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(office.page(to), "1 product is not for sale yet") {
		t.Fatalf("count: %d %q", rec.Code, to)
	}
	if rec := office.do(http.MethodPost, to, url.Values{"action": {"post"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("post: %d", rec.Code)
	}
	if n := number(`SELECT stock_quantity FROM products WHERE id = $1 AND status = 'draft'`, crowns.ID); n != 44 {
		t.Errorf("stock %d, want 44", n)
	}
}
