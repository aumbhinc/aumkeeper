package main

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

var bulkSeen = regexp.MustCompile(`name="seen" value="([0-9a-f]+)"`)

// bulkCheck asks what a change would do and returns the page and the form
// that confirms it.
func bulkCheck(t *testing.T, c shopClient, form url.Values) (string, url.Values) {
	t.Helper()
	rec := c.do(http.MethodPost, "/products/bulk/check", form)
	if rec.Code != http.StatusOK {
		t.Fatalf("check %v: %d %s", form, rec.Code, rec.Body)
	}
	body := rec.Body.String()
	confirm := url.Values{}
	for k, v := range form {
		confirm[k] = v
	}
	if to := form.Get("newname"); to != "" {
		confirm.Del("newname")
		confirm.Set("to", to)
	}
	confirm.Set("confirm", "yes")
	if m := bulkSeen.FindStringSubmatch(body); m != nil {
		confirm.Set("seen", m[1])
	}
	return body, confirm
}

func bulkApply(t *testing.T, c shopClient, confirm url.Values) string {
	t.Helper()
	rec := c.do(http.MethodPost, "/products/bulk/apply", confirm)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("apply %v: %d %s", confirm, rec.Code, rec.Body)
	}
	return rec.Header().Get("Location")
}

func idList(ids ...int) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = strconv.Itoa(id)
	}
	return strings.Join(s, ",")
}

// snapshot is every product of both businesses, as far as a bulk change could
// touch one, and every history line.
func snapshot(t *testing.T, ctx context.Context, s largeCatalog, where string, args ...any) []string {
	t.Helper()
	rows, err := s.pool.Query(ctx, `SELECT concat_ws('|', p.id, p.category, p.online_published, p.online_price, p.online_pickup,
		p.online_delivery, p.online_shipping, p.online_inquiry, p.price, p.cost, p.stock_quantity, p.status,
		(SELECT string_agg(e.summary || ' by ' || e.user_email, '; ' ORDER BY e.id) FROM product_events e WHERE e.product_id = p.id))
		FROM products p WHERE `+where+` ORDER BY p.id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func column(t *testing.T, ctx context.Context, s largeCatalog, sql string, args ...any) []string {
	t.Helper()
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func wants(t *testing.T, body string, parts ...string) {
	t.Helper()
	text := html.UnescapeString(body)
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("the page lacks %q:\n%s", p, text[strings.Index(text, "<main"):])
		}
	}
}

// Only an owner or admin, only this business's products, only after the check
// page, and a second tap changes nothing more (#1699).
func TestBulkProductsGuards(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "bulk_guards", 30)
	rival := signInRival(t, ctx, s)
	before := snapshot(t, ctx, s, "true")

	theirs := url.Values{"action": {"category"}, "newname": {"Mine now"}, "ids": {idList(s.rival)}}
	body, confirm := bulkCheck(t, s.owner, theirs)
	wants(t, body, "0 products chosen")
	if strings.Contains(body, ">Zebra ginger beer<") || strings.Contains(body, `class="btn btn-primary">Move`) {
		t.Errorf("another business's product is listed or can be moved:\n%s", body)
	}
	if got := bulkApply(t, s.owner, confirm); !strings.Contains(got, "msg=unchanged") {
		t.Errorf("applying to another business's product: %s", got)
	}
	offline := url.Values{"action": {"offline"}, "ids": {idList(s.rival)}, "confirm": {"yes"}, "seen": {"00"}}
	bulkApply(t, s.owner, offline)

	mine := url.Values{"action": {"category"}, "newname": {"Taken"}, "all": {"1"}, "show": {"active"}, "confirm": {"yes"}, "seen": {"00"}}
	for _, path := range []string{"/products/bulk/check", "/products/bulk/apply"} {
		if rec := s.member.do(http.MethodPost, path, mine); rec.Code != http.StatusForbidden {
			t.Errorf("a member at %s: %d", path, rec.Code)
		}
		if rec := (shopClient{t: t, app: s.app, token: "nobody"}).do(http.MethodPost, path, mine); rec.Code == http.StatusOK {
			t.Errorf("signed out at %s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/products/bulk/count?show=active", "/products/bulk/suggest"} {
		if rec := s.member.do(http.MethodGet, path, nil); rec.Code != http.StatusForbidden {
			t.Errorf("a member at %s: %d", path, rec.Code)
		}
	}
	if strings.Contains(s.member.page("/products"), "select-on") || !strings.Contains(s.owner.page("/products"), `id="select-on"`) {
		t.Error("choosing products is offered to the wrong people")
	}
	// Without the confirmation field, apply only shows the check page.
	unconfirmed := url.Values{"action": {"category"}, "newname": {"Taken"}, "ids": {idList(s.zebra)}}
	if rec := s.owner.do(http.MethodPost, "/products/bulk/apply", unconfirmed); rec.Code != http.StatusOK {
		t.Errorf("unconfirmed apply: %d", rec.Code)
	}
	// A list the page doesn't have would widen "everything": refused.
	if rec := s.owner.do(http.MethodPost, "/products/bulk/check", url.Values{"action": {"offline"}, "all": {"1"}, "show": {"bogus"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown list: %d", rec.Code)
	}
	if after := snapshot(t, ctx, s, "true"); !slices.Equal(before, after) {
		t.Fatal("something changed")
	}

	// The same rules for a name as a single edit, and an existing spelling.
	chosen := url.Values{"action": {"category"}, "ids": {idList(s.zebra, s.zinnia, s.rival)}}
	body, _ = bulkCheck(t, s.owner, chosen)
	wants(t, body, "2 products chosen", "Check the change")
	chosen.Set("newname", strings.Repeat("x", 101))
	body, _ = bulkCheck(t, s.owner, chosen)
	wants(t, body, "Keep the category under 100 characters.")
	chosen.Set("newname", "  gARDEN ")
	body, confirm = bulkCheck(t, s.owner, chosen)
	wants(t, body, "1 from Soda to Garden", "1 is already in Garden", "Prices, stock and open orders stay as they are.", "Move 1 product<")
	rivalBefore := snapshot(t, ctx, s, "p.id = $1", s.rival)

	to := bulkApply(t, s.owner, confirm)
	if to != "/products?msg=categorized&n=1" {
		t.Fatalf("applied to %q", to)
	}
	wants(t, s.owner.page(to), "1 product was put in the category.")
	if got := bulkApply(t, s.owner, confirm); !strings.Contains(got, "msg=unchanged") {
		t.Errorf("a second tap: %s", got)
	}
	got := column(t, ctx, s, `SELECT e.summary || ' by ' || e.user_email FROM product_events e WHERE e.workspace_id = $1 ORDER BY e.id`, s.ws)
	if !slices.Equal(got, []string{"Category “Soda” → “Garden” by owner@large.example"}) {
		t.Errorf("history %q", got)
	}
	if !slices.Equal(rivalBefore, snapshot(t, ctx, s, "p.id = $1", s.rival)) {
		t.Error("another business's product changed")
	}
	// The rival cannot move this business's products either.
	_, confirm = bulkCheck(t, rival, url.Values{"action": {"category"}, "newname": {"Theirs"}, "ids": {idList(s.zebra)}})
	bulkApply(t, rival, confirm)
	if got := column(t, ctx, s, `SELECT category FROM products WHERE id = $1`, s.zebra); got[0] != "Garden" {
		t.Errorf("another business moved a product to %q", got[0])
	}

	// Set from nothing reads as a single edit does.
	if _, err := s.pool.Exec(ctx, `UPDATE products SET category = '' WHERE id = $1`, s.zinnia); err != nil {
		t.Fatal(err)
	}
	_, confirm = bulkCheck(t, s.owner, url.Values{"action": {"category"}, "newname": {"Seeds"}, "ids": {idList(s.zinnia)}})
	bulkApply(t, s.owner, confirm)
	if got := column(t, ctx, s, `SELECT summary FROM product_events WHERE product_id = $1`, s.zinnia); !slices.Equal(got, []string{"Category set to “Seeds”"}) {
		t.Errorf("history %q", got)
	}
}

// A confirmation applies only to what was checked: a product added, removed
// or moved since shows the new numbers instead (#1699).
func TestBulkProductsStaleCheck(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "bulk_stale", 40)
	form := url.Values{"action": {"category"}, "newname": {"Moved"}, "all": {"1"}, "show": {"active"}, "category": {"cat 1"}}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		name, sql string
	}{
		{"added", `INSERT INTO products (workspace_id, sku, name, category, price) VALUES ($1, 'NEW-1', 'Late arrival', 'Cat 1', 1)`},
		{"removed", `UPDATE products SET status = 'inactive' WHERE sku = 'NEW-1' AND workspace_id = $1`},
		{"edited", `UPDATE products SET category = 'cat 1' WHERE sku = 'S-1' AND workspace_id = $1`},
	} {
		_, confirm := bulkCheck(t, s.owner, form)
		exec(step.sql, s.ws)
		before := snapshot(t, ctx, s, "true")
		rec := s.owner.do(http.MethodPost, "/products/bulk/apply", confirm)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "nothing was changed") {
			t.Fatalf("%s since the check: %d %s", step.name, rec.Code, rec.Header().Get("Location"))
		}
		if !slices.Equal(before, snapshot(t, ctx, s, "true")) {
			t.Fatalf("%s since the check: something changed", step.name)
		}
		// The page it shows confirms the new numbers.
		confirm.Set("seen", bulkSeen.FindStringSubmatch(rec.Body.String())[1])
		if step.name == "edited" {
			if got := bulkApply(t, s.owner, confirm); !strings.Contains(got, "msg=categorized") || !strings.Contains(got, "category=cat+1") {
				t.Errorf("the new numbers: %s", got)
			}
		}
	}
}

// "Everything in this list" is what the list's own query returns, for a
// catalog sent whole and a paged one, and moving all of a category leaves it
// empty (#1699).
func TestBulkProductsEverythingInTheList(t *testing.T) {
	ctx := context.Background()
	for _, size := range []struct {
		schema string
		n      int
	}{{"bulk_small", 200}, {"bulk_large", 700}} {
		t.Run(size.schema, func(t *testing.T) {
			s := newLargeCatalog(t, ctx, largeCatalogDB(t), size.schema, size.n)
			seedFilters(t, ctx, s)
			products := services.NewProductService(repository.NewProductRepository(repository.New(s.pool)))
			list := func(q repository.ProductQuery) []string {
				t.Helper()
				var ids []string
				q.Limit = services.SmallCatalog
				for {
					page, found, err := products.SearchProducts(ctx, s.ws, q)
					if err != nil {
						t.Fatal(err)
					}
					for _, p := range page {
						ids = append(ids, strconv.Itoa(p.ID))
					}
					q.Offset += len(page)
					if len(page) == 0 || q.Offset >= found {
						slices.Sort(ids)
						return ids
					}
				}
			}
			n := 0
			for _, q := range []url.Values{
				{"show": {"active"}}, {"show": {"inactive"}}, {"show": {"restock"}}, {"show": {"uncounted"}},
				{"show": {"nophoto"}}, {"show": {"noprice"}}, {"show": {"belowcost"}},
				{"show": {"active"}, "category": {"cat 3"}}, {"show": {"active"}, "q": {"number 001"}},
				{"show": {"nophoto"}, "q": {"zebra"}, "category": {"soda"}}, {"show": {"active"}, "q": {"no such thing"}},
			} {
				n++
				want := list(repository.ProductQuery{Show: q.Get("show"), Text: q.Get("q"), Category: q.Get("category")})
				if got := s.owner.page("/products/bulk/count?" + q.Encode()); got != fmt.Sprintf(`{"found":%d}`, len(want)) {
					t.Errorf("%v: count %s, want %d", q, got, len(want))
				}
				name := fmt.Sprintf("Target %d", n)
				form := url.Values{"action": {"category"}, "newname": {name}, "all": {"1"}}
				for k, v := range q {
					form[k] = v
				}
				body, confirm := bulkCheck(t, s.owner, form)
				wants(t, body, fmt.Sprintf("%d product", len(want)))
				bulkApply(t, s.owner, confirm)
				got := column(t, ctx, s, `SELECT id::text FROM products WHERE category = $1`, name)
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%v: moved %d products, the list has %d", q, len(got), len(want))
				}
				// Put them back for the next combination.
				if _, err := s.pool.Exec(ctx, `UPDATE products p SET category = split_part(e.summary, '“', 2) FROM product_events e
					WHERE e.product_id = p.id AND p.category = $1`, name); err != nil {
					t.Fatal(err)
				}
				if _, err := s.pool.Exec(ctx, `UPDATE products SET category = split_part(category, '”', 1)`); err != nil {
					t.Fatal(err)
				}
				if _, err := s.pool.Exec(ctx, `DELETE FROM product_events`); err != nil {
					t.Fatal(err)
				}
			}

			// All of one category into another, as renaming it would.
			want := column(t, ctx, s, `SELECT count(*)::text FROM products WHERE workspace_id = $1 AND category IN ('Cat 4', 'Cat 5')`, s.ws)
			for _, show := range []string{"active", "inactive"} {
				_, confirm := bulkCheck(t, s.owner, url.Values{"action": {"category"}, "newname": {"Cat 5"}, "all": {"1"}, "show": {show}, "category": {"Cat 4"}})
				bulkApply(t, s.owner, confirm)
			}
			if got := column(t, ctx, s, `SELECT count(*)::text FROM products WHERE workspace_id = $1 AND category = 'Cat 5'`, s.ws); got[0] != want[0] {
				t.Errorf("Cat 5 has %s, want %s", got[0], want[0])
			}
		})
	}
}

// Take offline leaves a product as unticking it on the publishing page does,
// and nothing here puts one online (#1699).
func TestBulkProductsTakeOffline(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "bulk_offline", 20)
	if _, err := s.pool.Exec(ctx, `UPDATE products SET online_published = TRUE, online_price = 4.25, online_pickup = TRUE,
		online_delivery = TRUE WHERE sku IN ('S-1', 'S-2')`); err != nil {
		t.Fatal(err)
	}
	ids := column(t, ctx, s, `SELECT id::text FROM products WHERE sku IN ('S-1', 'S-2', 'S-3') AND workspace_id = $1 ORDER BY sku`, s.ws)
	// S-1 the single way, S-2 (and S-3, already offline) in bulk.
	rec := s.owner.do(http.MethodPost, "/online-store/products", url.Values{"id": {ids[0]}, "price": {"4.25"}, "pickup": {"on"}, "delivery": {"on"}})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store/products" {
		t.Fatalf("single unpublish: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	body, confirm := bulkCheck(t, s.owner, url.Values{"action": {"offline"}, "ids": {ids[1] + "," + ids[2]}})
	wants(t, body, "1 product is online now and will be taken offline.", "1 is already offline", "Orders customers have already placed are not cancelled.", "Take 1 offline")
	// Extra fields a request might carry change nothing else.
	confirm.Set("published", "on")
	confirm.Set("online_published", "true")
	if got := bulkApply(t, s.owner, confirm); got != "/products?msg=offline&n=1" {
		t.Fatalf("applied to %q", got)
	}
	bulkApply(t, s.owner, confirm)
	state := `SELECT concat_ws('|', online_published, online_price, online_pickup, online_delivery, online_shipping, online_inquiry) FROM products WHERE id = $1`
	single, _ := strconv.Atoi(ids[0])
	bulk, _ := strconv.Atoi(ids[1])
	if a, b := column(t, ctx, s, state, single), column(t, ctx, s, state, bulk); !slices.Equal(a, b) || !strings.HasPrefix(a[0], "f|4.25|t|t") {
		t.Errorf("single %v, bulk %v", a, b)
	}
	if got := column(t, ctx, s, `SELECT product_id::text || ' ' || summary FROM product_events`); !slices.Equal(got, []string{ids[1] + " Taken offline"}) {
		t.Errorf("history %q", got)
	}
	// Offline products stay offline whatever is asked of this page.
	for _, action := range []string{"online", "publish", "all"} {
		if rec := s.owner.do(http.MethodPost, "/products/bulk/apply", url.Values{"action": {action}, "ids": {ids[1]}, "confirm": {"yes"}}); rec.Code != http.StatusNotFound {
			t.Errorf("action %s: %d", action, rec.Code)
		}
	}
	_, confirm = bulkCheck(t, s.owner, url.Values{"action": {"category"}, "newname": {"Online"}, "ids": {idList(bulk)}, "published": {"on"}})
	bulkApply(t, s.owner, confirm)
	if got := column(t, ctx, s, `SELECT count(*)::text FROM products WHERE online_published`); got[0] != "0" {
		t.Errorf("%s products are online", got[0])
	}
}

// Suggestions come from the owner's own categories, say why, and change
// nothing until a ticked group is confirmed (#1699).
func TestBulkProductsSuggestions(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "bulk_suggest", 0)
	page := func() string { return s.owner.page("/products/bulk/suggest") }
	wants(t, page(), "Every product has a category")
	if _, err := s.pool.Exec(ctx, `UPDATE products SET category = ''`); err != nil {
		t.Fatal(err)
	}
	wants(t, page(), "You have no categories yet.")

	add := func(ws int, name, brand, category string) int {
		t.Helper()
		var id int
		if err := s.pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, brand, category, price)
			VALUES ($1, 'G-' || nextval('products_id_seq'), $2, $3, $4, 1) RETURNING id`, ws, name, brand, category).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	add(s.ws, "Cherry cola 12oz", "Coca-Cola", "Drinks")
	add(s.ws, "Diet cola", "", "Drinks")
	add(s.ws, "Salted crisps large", "Lay's", "Snacks")
	add(s.ws, "Vinegar crisps", "", "Snacks")
	add(s.ws, "Orange juice", "Acme", "Drinks")
	add(s.ws, "Orange soap", "Acme", "Household")
	add(s.ws, "Lemon soap", "", "Household")
	add(s.ws, "The big one", "", "Household")
	add(s.ws, "The other one", "", "Household")
	brand := add(s.ws, "Sprite can", "coca-cola", "")
	word := add(s.ws, "Vanilla COLA", "", "")
	for _, name := range []string{
		"Orange thing",           // "orange" is in two categories
		"Lemon drop",             // "lemon" is in only one product
		"The 12oz large",         // nothing but stop words and sizes
		"Acme gadget",            // the brand is in two categories
		"Cola crisps",            // the words disagree
		"Colander",               // not a whole word
		"Zanzibar doorstop item", // nothing alike
	} {
		brand := ""
		if strings.HasPrefix(name, "Acme") {
			brand = "Acme"
		}
		add(s.ws, name, brand, "")
	}
	// Another business's categories suggest nothing here.
	var rivalWS int
	if err := s.pool.QueryRow(ctx, `SELECT workspace_id FROM products WHERE id = $1`, s.rival).Scan(&rivalWS); err != nil {
		t.Fatal(err)
	}
	add(rivalWS, "Zanzibar mat", "", "Rival only")
	add(rivalWS, "Zanzibar rug", "", "Rival only")

	before := snapshot(t, ctx, s, "true")
	body := page()
	wants(t, body, "1 product looks like Drinks", "Why: brand coca-cola", "Why: name contains cola", "Vanilla COLA", "Sprite can")
	if strings.Contains(body, "Rival only") || regexp.MustCompile(`name="group"[^>]*checked`).MatchString(body) {
		t.Errorf("another business's category, or a group already ticked:\n%s", body)
	}
	keys := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)value="([0-9a-f]{16})">.*?Why: ([^<]*)<`).FindAllStringSubmatch(body, -1) {
		keys[html.UnescapeString(m[2])] = m[1]
	}
	if len(keys) != 2 {
		t.Fatalf("groups %v", keys)
	}
	rec := s.owner.do(http.MethodPost, "/products/bulk/check", url.Values{"action": {"suggest"}})
	wants(t, rec.Body.String(), "Tick at least one group.")

	body, confirm := bulkCheck(t, s.owner, url.Values{"action": {"suggest"}, "group": {keys["name contains cola"]}})
	wants(t, body, "1 product chosen", "1 from no category to Drinks", "Move 1 product<", "Vanilla COLA")
	if !slices.Equal(before, snapshot(t, ctx, s, "true")) {
		t.Fatal("looking at suggestions changed something")
	}
	if got := bulkApply(t, s.owner, confirm); got != "/products?msg=categorized&n=1" {
		t.Fatalf("applied to %q", got)
	}
	if got := bulkApply(t, s.owner, confirm); !strings.Contains(got, "msg=unchanged") {
		t.Errorf("a second tap: %s", got)
	}
	got := column(t, ctx, s, `SELECT category FROM products WHERE id IN ($1, $2) ORDER BY id`, brand, word)
	if !slices.Equal(got, []string{"", "Drinks"}) {
		t.Errorf("only the ticked group moves: %q", got)
	}
	if got := column(t, ctx, s, `SELECT summary FROM product_events WHERE product_id = $1`, word); !slices.Equal(got, []string{"Category set to “Drinks”"}) {
		t.Errorf("history %q", got)
	}
}

// Ten thousand products are checked, moved, taken offline and matched within
// the time a request has (#1699).
func TestBulkProductsTenThousand(t *testing.T) {
	ctx := context.Background()
	s := newLargeCatalog(t, ctx, largeCatalogDB(t), "bulk_10k", 10000)
	if _, err := s.pool.Exec(ctx, `UPDATE products SET online_published = TRUE, online_price = 1, online_pickup = TRUE WHERE workspace_id = $1`, s.ws); err != nil {
		t.Fatal(err)
	}
	timed := func(name string, f func()) {
		start := time.Now()
		f()
		d := time.Since(start)
		t.Logf("%s: %v", name, d.Round(time.Millisecond))
		if d >= writeTimeout {
			t.Errorf("%s took %v", name, d)
		}
	}
	ids := column(t, ctx, s, `SELECT id::text FROM products WHERE workspace_id = $1`, s.ws)
	for _, c := range []struct {
		name string
		form url.Values
	}{
		{"category, everything active", url.Values{"action": {"category"}, "newname": {"Everything"}, "all": {"1"}, "show": {"active"}}},
		{"offline, ticked ids", url.Values{"action": {"offline"}, "ids": {strings.Join(ids, ",")}}},
	} {
		var confirm url.Values
		timed("check "+c.name, func() { _, confirm = bulkCheck(t, s.owner, c.form) })
		timed("apply "+c.name, func() {
			if got := bulkApply(t, s.owner, confirm); !strings.Contains(got, "msg=") || strings.Contains(got, "unchanged") {
				t.Fatal(got)
			}
		})
	}
	// Half without a category, to be matched by the other half.
	if _, err := s.pool.Exec(ctx, `UPDATE products SET category = CASE WHEN id % 2 = 0 THEN '' ELSE 'Cat ' || (id % 39) END,
		brand = 'Brand ' || (id % 39) WHERE workspace_id = $1`, s.ws); err != nil {
		t.Fatal(err)
	}
	var body string
	timed("suggest", func() { body = s.owner.page("/products/bulk/suggest") })
	form := url.Values{"action": {"suggest"}}
	for _, m := range regexp.MustCompile(`name="group" value="([0-9a-f]+)"`).FindAllStringSubmatch(body, -1) {
		form.Add("group", m[1])
	}
	var confirm url.Values
	timed("check suggestions", func() { _, confirm = bulkCheck(t, s.owner, form) })
	timed("apply suggestions", func() { t.Log(bulkApply(t, s.owner, confirm)) })
}
