package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner changes many prices at once, after checking each new one, and can
// undo it (#1712).
func TestBulkPrices(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bulk_price")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	pass := func(h http.Handler) http.Handler { return h }
	rd := render.NewRenderer(loadTemplates(t), false)
	handlers.NewBulkPriceHandler(rd, repository.NewBulkPriceRepository(repository.New(pool)), time.UTC).Register(mux, pass)
	handlers.NewBulkEditHandler(rd, repository.NewBulkEditRepository(repository.New(pool)), time.UTC).Register(mux, pass)
	account := func(email string) domain.Account {
		a := newAccount(t, ctx, pool, email)
		a.Role = domain.RoleOwner
		return a
	}
	owner, other := account("owner@prices.test"), account("other@prices.test")
	ws := owner.Workspace.ID
	n := 0
	add := func(ws int, name, category, price, cost string) (id int64) {
		t.Helper()
		n++
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, category, price, cost) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
			ws, fmt.Sprintf("SKU-%d", n), name, category, price, cost).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	value := func(column string, id int64) (v string) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT COALESCE("+column+"::text, 'none') FROM products WHERE id = $1", id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	wantPrice := func(when string, want map[int64]string) {
		t.Helper()
		for id, w := range want {
			if got := value("price", id); got != w {
				t.Errorf("%s: product %d is %s, want %s", when, id, got, w)
			}
		}
	}
	call := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	form := func(kv ...string) url.Values {
		v := url.Values{"price": {"price"}, "scope": {"all"}}
		for i := 0; i < len(kv); i += 2 {
			if kv[i] == "id" {
				v.Add("id", kv[i+1])
				v.Set("scope", "ticked")
			} else {
				v.Set(kv[i], kv[i+1])
			}
		}
		return v
	}
	checkAs := func(acct domain.Account, v url.Values) string {
		t.Helper()
		rec := call(acct, http.MethodPost, "/products/prices/check", v)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("check %v: %d %s", v, rec.Code, rec.Body)
		}
		return rec.Header().Get("Location")
	}
	check := func(kv ...string) string { t.Helper(); return checkAs(owner, form(kv...)) }
	do := func(at, what string, kv ...string) {
		t.Helper()
		if rec := call(owner, http.MethodPost, at+"/"+what, form(kv...)); rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	has := func(at string, wants ...string) {
		t.Helper()
		page := call(owner, http.MethodGet, at, nil).Body.String()
		for _, w := range wants {
			if !strings.Contains(page, w) {
				t.Errorf("%s is missing %q", at, w)
			}
		}
	}
	str := func(id int64) string { return fmt.Sprint(id) }

	cola := add(ws, "Cola", "Drinks", "1.99", "1.20")
	water := add(ws, "Water", "Drinks", "1.00", "0.95")
	chips := add(ws, "Chips", "Snacks", "2.50", "0")
	mystery := add(ws, "Mystery", "Snacks", "0", "1.00")
	archived := add(ws, "Old gum", "Snacks", "0.50", "0.10")
	exec(`UPDATE products SET status = 'archived' WHERE id = $1`, archived)
	theirs := add(other.Workspace.ID, "Their tea", "Drinks", "3.00", "1.00")

	has("/products/prices", "Cola", "$1.99 · costs $1.20 · 39.69% margin", "No price yet", "All 4 products", "Drinks")
	if page := call(owner, http.MethodGet, "/products/prices", nil).Body.String(); strings.Contains(page, "Their tea") || strings.Contains(page, "Old gum") {
		t.Error("another business's product, or an archived one, is listed")
	}
	has("/products/prices?under=20", "Water", "All 1 product in this search")

	// Up 10%. Checking changes nothing, and their product is not counted.
	at := check("action", "percent", "percent", "10", "id", str(cola), "id", str(water), "id", str(chips), "id", str(mystery), "id", str(archived), "id", str(theirs))
	has(at, "Price up 10%", "3 products will change", "1 product with no cost on file", "1 product left out: no price yet", "$1.99 → $2.19", "Change 3 prices")
	wantPrice("checked", map[int64]string{cola: "1.99", water: "1.00"})

	// Water is repriced in between, so that price is kept.
	exec(`UPDATE products SET price = 1.25 WHERE id = $1`, water)
	var wg sync.WaitGroup
	for range 4 { // an impatient owner
		wg.Go(func() { call(owner, http.MethodPost, at+"/apply", nil) })
	}
	wg.Wait()
	after := map[int64]string{cola: "2.19", water: "1.25", chips: "2.75", mystery: "0.00", archived: "0.50", theirs: "3.00"}
	wantPrice("applied", after)
	has(at, "Done", "2 products changed", "1 product left alone", "Undo this change")
	var events int
	var said string
	if err := pool.QueryRow(ctx, `SELECT count(*), max(summary) FROM product_events WHERE product_id = $1`, cola).Scan(&events, &said); err != nil || events != 1 || !strings.HasPrefix(said, "Price $1.99 → $2.19. Change of many prices") {
		t.Errorf("history: %d %q %v", events, said, err)
	}

	// Undo, except where the price changed since.
	exec(`UPDATE products SET price = 9 WHERE id = $1`, chips)
	do(at, "undo")
	do(at, "undo")
	do(at, "apply") // too late: it must stay undone
	wantPrice("undone", map[int64]string{cola: "1.99", water: "1.25", chips: "9.00"})
	has(at, "Undone", "1 product back to the old price", "1 product left alone")
	has("/products/prices", "Price up 10%: 2 products, undone")

	// To a margin, for a whole category, ending in 9. No cost, no guess.
	at = check("action", "margin", "margin", "40", "end", "9", "category", "Drinks")
	has(at, "Price for a margin of 40%, ending in 9", "$1.99 → $2.09", "$1.25 → $1.59")
	do(at, "apply")
	wantPrice("margin", map[int64]string{cola: "2.09", water: "1.59", chips: "9.00"})
	at = check("action", "margin", "margin", "50")
	has(at, "1 product left out: no cost on file", "$0.00 → $2.00")

	// Below cost needs a yes to that many, also when the cost rose since.
	at = check("action", "amount", "amount", "$0.50", "way", "down", "id", str(cola), "id", str(water))
	has(at, "Price down $0.50")
	exec(`UPDATE products SET cost = 1.60 WHERE id = $1`, cola)
	has(at, `value="`+domain.PricesAgreed([]int64{cola})+`" required`)
	for _, agreed := range []string{"", "1", domain.PricesAgreed([]int64{water})} {
		if rec := call(owner, http.MethodPost, at+"/apply", form("below_cost", agreed)); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "1 new price is below what you pay") {
			t.Errorf("below cost with %q: %d", agreed, rec.Code)
		}
	}
	wantPrice("refused", map[int64]string{cola: "2.09", water: "1.59"})
	has(at, "1 product would sell below cost", "Below cost: you pay $1.60")
	do(at, "apply", "below_cost", domain.PricesAgreed([]int64{cola}))
	wantPrice("agreed", map[int64]string{cola: "1.59", water: "1.09"})

	// The online price is its own: it stays, is pointed out, and can follow.
	exec(`UPDATE products SET online_published = TRUE, online_price = 1.59, wholesale_price = 1.40 WHERE id = $1`, cola)
	at = check("action", "amount", "amount", "1", "id", str(cola))
	has(at, "1 product sold online at a separate price")
	do(at, "apply")
	if o, w := value("online_price", cola), value("wholesale_price", cola); o != "1.59" || w != "1.40" {
		t.Errorf("other prices moved: %s, %s", o, w)
	}
	has(at, "Match online prices")
	has("/products/prices?price=online&action=shelf", "Cola", "The same as the shelf price", "All 1 product")
	do(check("price", "online", "action", "shelf"), "apply")
	do(check("price", "wholesale", "action", "percent", "percent", "10"), "apply", "below_cost", domain.PricesAgreed([]int64{cola}))
	if o, w, none := value("online_price", cola), value("wholesale_price", cola), value("online_price", water); o != "2.59" || w != "1.54" || none != "none" {
		t.Errorf("online %s, wholesale %s, water online %s", o, w, none)
	}

	// An online price of 0 is "Price on request", not a price: it is never
	// given one here, so an undo can't leave a product for sale at nothing.
	exec(`UPDATE products SET online_published = TRUE, online_price = 0, wholesale_price = 1.30 WHERE id = $1`, water)
	for _, action := range []string{"shelf", "margin"} {
		if rec := call(owner, http.MethodPost, "/products/prices/check", form("price", "online", "action", action, "margin", "40", "id", str(water))); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("an online price on request, by %s: %d", action, rec.Code)
		}
	}

	// Two changes to one price: the older can't go back first, and still can
	// after the newer one.
	first := check("action", "amount", "amount", "1", "id", str(water))
	do(first, "apply")
	second := check("action", "amount", "amount", "1", "way", "down", "id", str(water))
	has(second, "1 product with a wholesale price above the new price")
	do(second, "apply", "below_cost", domain.PricesAgreed([]int64{water}))
	third := check("action", "amount", "amount", "2", "id", str(water))
	do(third, "apply")
	if rec := call(owner, http.MethodPost, first+"/undo", form()); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "undo that one first") || !strings.Contains(rec.Body.String(), "Undo this change") {
		t.Errorf("undo in the wrong order: %d", rec.Code)
	}
	for _, at := range []string{third, second, first} {
		do(at, "undo")
	}
	wantPrice("undone in order", map[int64]string{water: "1.09"})

	// A price that moved since the check is said to stay, and isn't counted.
	at = check("action", "percent", "percent", "10", "id", str(water), "id", str(chips))
	exec(`UPDATE products SET price = 9.50 WHERE id = $1`, chips)
	has(at, "1 product will change", "1 product left alone: the price has changed", "Change 1 price")

	// Tax inside the price is not the owner's: the margin is on what is kept.
	nepal := owner
	shop := *owner.Workspace
	shop.SaleTax, shop.Currency = domain.SaleTax{Rate: 13, Inclusive: true}, "NPR"
	nepal.Workspace = &shop
	momo := add(ws, "Momo", "Food", "60", "50")
	at = checkAs(nepal, form("action", "margin", "margin", "50", "id", str(momo)))
	if page := call(nepal, http.MethodGet, at, nil).Body.String(); !strings.Contains(page, "Rs 60.00 → Rs 113.00") || !strings.Contains(page, "50% margin") {
		t.Error("the margin ignores the tax inside the price")
	}

	// Refusals. What was typed and ticked comes back.
	for name, c := range map[string]struct {
		form url.Values
		want string
	}{
		"nothing ticked":     {url.Values{"price": {"price"}, "action": {"percent"}, "percent": {"5"}}, "Choose at least one product."},
		"only theirs":        {form("action", "percent", "percent", "5", "id", str(theirs)), "Choose at least one product."},
		"no number":          {form("action", "percent"), "Enter a percent such as 5 or 2.5."},
		"a percent amount":   {form("action", "amount", "amount", "5%"), "Enter an amount such as 0.25."},
		"an amount percent":  {form("action", "percent", "percent", "$5"), "Enter a percent such as 5 or 2.5."},
		"a sign twice":       {form("action", "amount", "amount", "$$5"), "Enter an amount such as 0.25."},
		"a comma as a point": {form("action", "amount", "amount", "0,250"), "Enter an amount such as 0.25."},
		"a margin filter":    {form("action", "percent", "percent", "5", "under", "20,5"), "To search by margin"},
		"a comma":            {form("action", "amount", "amount", "1,50"), "Enter an amount such as 0.25."},
		"a third of a cent":  {form("action", "amount", "amount", "0.333"), "Enter an amount such as 0.25."},
		"too low":            {form("action", "percent", "percent", "95", "way", "down"), "up to 90 to lower prices"},
		"margin of 100":      {form("action", "margin", "margin", "100"), "Enter a margin from 1 to 95 percent."},
		"no way to change":   {form("action", "set"), "Choose how to change the prices."},
		"cost":               {form("price", "cost", "action", "percent", "percent", "5"), "Choose which price to change."},
	} {
		rec := call(owner, http.MethodPost, "/products/prices/check", c.form)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d, no %q", name, rec.Code, c.want)
		}
	}
	page := call(owner, http.MethodPost, "/products/prices/check", form("action", "amount", "amount", "1,50", "way", "down", "id", str(cola))).Body.String()
	for _, w := range []string{fmt.Sprintf(`value="%d" checked`, cola), `name="amount" value="1,50"`, `value="down" checked`, `name="page" value="1"`} {
		if !strings.Contains(page, w) {
			t.Errorf("a refused form lost %q", w)
		}
	}

	// Another business can't open, save or undo it; a member can't use the
	// page, even one whose session still says owner. The page for other bulk
	// edits can't reach it either.
	at = check("action", "percent", "percent", "5")
	id := at[strings.LastIndex(at, "/"):]
	member, store, stale := owner, owner, other
	member.Role, store.StoreStaffID, stale.Workspace = domain.RoleMember, 7, owner.Workspace
	for _, c := range []struct {
		acct         domain.Account
		method, path string
		want         int
	}{
		{other, http.MethodGet, at, http.StatusNotFound},
		{other, http.MethodPost, at + "/apply", http.StatusNotFound},
		{other, http.MethodPost, at + "/undo", http.StatusNotFound},
		{member, http.MethodGet, "/products/prices", http.StatusForbidden},
		{member, http.MethodPost, at + "/apply", http.StatusForbidden},
		{store, http.MethodGet, "/products/prices", http.StatusForbidden},
		{stale, http.MethodPost, at + "/apply", http.StatusForbidden},
		{owner, http.MethodPost, at + "/undo", http.StatusConflict}, // not saved yet
		{owner, http.MethodGet, "/bulk-edit/prices" + id, http.StatusNotFound},
		{owner, http.MethodPost, "/bulk-edit/staff" + id + "/apply", http.StatusNotFound},
		{owner, http.MethodGet, "/products/prices/0", http.StatusNotFound},
	} {
		if rec := call(c.acct, c.method, c.path, nil); rec.Code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, rec.Code, c.want)
		}
	}
	exec(`UPDATE bulk_edits SET created_at = NOW() - INTERVAL '25 hours' WHERE status = 'prepared'`)
	if rec := call(owner, http.MethodPost, at+"/apply", form("below_cost", "9")); rec.Code != http.StatusConflict {
		t.Errorf("an old change: %d", rec.Code)
	}
	wantPrice("refused", map[int64]string{water: "1.09", theirs: "3.00"})
}

// The largest change fits in one request, also with long descriptions, and
// sales go on beside it.
func TestBulkPricesTenThousand(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_bulk_price_large")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@many.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `
		INSERT INTO products (workspace_id, sku, name, description, price, cost)
		SELECT $1, 'S' || n, 'Product ' || n, repeat('A long description. ', 20), 1 + n / 100.0, n / 200.0 FROM generate_series(1, $2::int) n`, ws, domain.BulkEditMax); err != nil {
		t.Fatal(err)
	}
	repo := repository.NewBulkPriceRepository(repository.New(pool))
	h := handlers.NewBulkPriceHandler(render.NewRenderer(loadTemplates(t), false), repo, time.UTC)
	usd := currency.For("USD")
	timed := func(what string, do func() error) {
		t.Helper()
		start := time.Now()
		if err := do(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		took := time.Since(start)
		t.Logf("%s: %v", what, took.Round(time.Millisecond))
		if took > 8*time.Second {
			t.Errorf("%s took %v", what, took)
		}
	}
	sum := func() (s string) {
		if err := pool.QueryRow(ctx, `SELECT sum(price)::text FROM products WHERE workspace_id = $1`, ws).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := sum()
	up := domain.PriceChange{Price: domain.PriceShelf, Action: domain.PriceByAmount, Amount: 10}
	var id int64
	timed("check", func() (err error) {
		id, err = repo.Prepare(ctx, ws, up, repository.PriceFilter{}, nil, domain.SaleTax{}, owner.User)
		return err
	})
	timed("show", func() error {
		e, err := repo.Get(ctx, ws, id, domain.SaleTax{})
		if err == nil && len(e.Lines) != domain.BulkEditMax {
			t.Errorf("%d lines", len(e.Lines))
		}
		return err
	})
	// Every new price can be looked at.
	mux := http.NewServeMux()
	h.Register(mux, func(h http.Handler) http.Handler { return h })
	owner.Role = domain.RoleOwner
	listed := 0
	for next := fmt.Sprintf("/products/prices/%d", id); next != "" && listed <= domain.BulkEditMax; {
		rec := httptest.NewRecorder()
		asAccount(owner, mux).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, next, nil))
		page := rec.Body.String()
		listed += strings.Count(page, `<li class="line">`)
		_, after, more := strings.Cut(page, "Previous</a><a class=\"btn\" href=\"")
		if listed == 200 {
			_, after, more = strings.Cut(page, `<div class="tabs"><a class="btn" href="`)
		}
		if next = ""; more {
			next, _, _ = strings.Cut(after, `"`)
		}
	}
	if listed != domain.BulkEditMax {
		t.Errorf("%d of the new prices can be seen", listed)
	}
	timed("apply", func() error { return repo.Apply(ctx, ws, id, "", domain.SaleTax{}, usd, owner.User) })
	var raised bool
	if err := pool.QueryRow(ctx, `SELECT sum(price) = $2::numeric + $3 * 0.10 FROM products WHERE workspace_id = $1`, ws, before, domain.BulkEditMax).Scan(&raised); err != nil || !raised {
		t.Errorf("the prices add up to %s, from %s: %v", sum(), before, err)
	}
	timed("undo", func() error { return repo.Undo(ctx, ws, id, usd, owner.User) })
	if got := sum(); got != before {
		t.Errorf("after undo the prices add up to %s, not %s", got, before)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, price) VALUES ($1, 'ONE-MORE', 'One more', 1)`, ws); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Prepare(ctx, ws, up, repository.PriceFilter{}, nil, domain.SaleTax{}, owner.User); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("over the limit: %v", err)
	}
}
