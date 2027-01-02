package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// A stock count from a file (#1747): nothing changes before it is posted,
// blanks are not zeros, sales since the count are kept, posting and undoing
// happen once, and another business sees and changes nothing.
func TestStockCountFile(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_file")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	products := repository.NewProductRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "file-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "file-neighbor@example.test")
	ws := owner.Workspace.ID
	add := func(wsID int, sku, name string, stock int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity, cost) VALUES ($1, $2, $3, $4, 2.50) RETURNING id`, wsID, sku, name, stock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if stock > 0 {
			if _, err := pool.Exec(ctx, `INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, created_at) VALUES ($1, $2, $3, $3, 'opening', NOW() - interval '3 days')`, wsID, id, stock); err != nil {
				t.Fatal(err)
			}
		}
		return id
	}
	cola, chips, juice, soap := add(ws, "COLA", "Cola", 50), add(ws, "00123", "Chips", 5), add(ws, "JUICE", "Juice", 3), add(ws, "SOAP", "Soap", 0)
	theirs := add(neighbor.Workspace.ID, "COLA", "Their cola", 7)
	if _, err := pool.Exec(ctx, `
		WITH p AS (INSERT INTO product_packs (workspace_id, product_id, name, units, price) VALUES ($1, $2, 'Case of 24', 24, 20) RETURNING id)
		INSERT INTO product_codes (workspace_id, product_id, pack_id, kind, code) SELECT $1, $2, id, 'barcode', '10012000001298' FROM p`, ws, cola); err != nil {
		t.Fatal(err)
	}
	stock := func(id int) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	want := func(when string, id, n int) {
		t.Helper()
		if got := stock(id); got != n {
			t.Errorf("%s: stock is %d, want %d", when, got, n)
		}
	}
	member, err := accounts.UpsertUser(ctx, "file-clerk@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	login := func(userID, n int) *browser {
		t.Helper()
		token := strings.Repeat("f", 42) + strconv.Itoa(n)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	office, other, clerk := login(owner.User.ID, 1), login(neighbor.User.ID, 2), login(member.ID, 3)
	const page = "/products/counts/file"
	send := func(fields map[string]string, file string) (string, string) {
		t.Helper()
		if fields["counted"] == "" && fields["kind"] == "" {
			fields["counted"] = "now"
		}
		var data []byte
		if file != "" {
			data = []byte(file)
		}
		rec := postFile(t, office, page, fields, "friday.csv", data)
		if rec.Code == http.StatusSeeOther {
			return rec.Header().Get("Location"), ""
		}
		return "", rec.Body.String()
	}
	post := func(path string, form url.Values, code int, loc string) {
		t.Helper()
		rec := office.do(http.MethodPost, path, form)
		if rec.Code != code || !strings.Contains(rec.Header().Get("Location"), loc) {
			t.Fatalf("POST %s %v: %d %q", path, form, rec.Code, rec.Header().Get("Location"))
		}
	}

	// undoForm is what the page asking to undo sends when confirmed.
	undoForm := func(path string) url.Values { return undoFields(office.page(path + "?undo=1")) }

	// The sheet to count on, filled in, comes back as a count of only what
	// was written. A blank is left alone.
	sheet := office.do(http.MethodGet, "/products/counts/sheet.csv", nil).Body.String()
	if !strings.Contains(sheet, "Case of 24 = 24") || !strings.Contains(sheet, "Not counted yet") || strings.Contains(sheet, "Their cola") {
		t.Errorf("the count sheet is wrong: %s", sheet)
	}
	filled := strings.Replace(sheet, ",COLA,Cola,,50,,,", ",COLA,Cola,,50,48,,", 1)
	if filled == sheet {
		t.Fatalf("the sheet has no line for Cola to fill in: %s", sheet)
	}
	first, problem := send(map[string]string{"token": "count-file-1"}, filled)
	if first == "" {
		t.Fatalf("the filled sheet was refused: %.300s", problem)
	}
	body := office.page(first)
	for _, s := range []string{"friday.csv", "3 products without a number", "−$5.00", "Post count"} {
		if !strings.Contains(body, s) {
			t.Errorf("the check page is missing %q", s)
		}
	}
	want("before posting", cola, 50)
	// Sending the same page twice makes one count.
	if again, _ := send(map[string]string{"token": "count-file-1"}, filled); again != first {
		t.Errorf("the same page sent twice made %q and %q", first, again)
	}

	// Nobody else can see or use it.
	for _, p := range []string{first, first + "/changes.csv", first + "/left-out.csv"} {
		if rec := other.do(http.MethodGet, p, nil); rec.Code != http.StatusNotFound {
			t.Errorf("another business opened %s: %d", p, rec.Code)
		}
		// A member sees only what they counted (#458), and downloads nothing.
		closed := http.StatusForbidden
		if p == first {
			closed = http.StatusNotFound
		}
		if rec := clerk.do(http.MethodGet, p, nil); rec.Code != closed {
			t.Errorf("a member opened %s: %d, want %d", p, rec.Code, closed)
		}
	}
	for _, action := range []string{"post", "undo", "leave-out"} {
		if rec := other.do(http.MethodPost, first, url.Values{"action": {action}}); rec.Code != http.StatusNotFound {
			t.Errorf("another business: %s answered %d", action, rec.Code)
		}
	}
	if rec := postFile(t, clerk, page, nil, "x.csv", []byte("SKU,Counted\nCOLA,1")); rec.Code != http.StatusForbidden {
		t.Errorf("a member sent a count: %d", rec.Code)
	}

	post(first, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	want("posted", cola, 48)
	want("blank", chips, 5)
	want("blank and never counted", soap, 0)
	want("another business", theirs, 7)
	var uncounted int
	if uncounted, err = repository.NotCountedProducts(ctx, pool, ws); err != nil || uncounted != 1 {
		t.Errorf("%d products never counted, want 1 (Soap): %v", uncounted, err)
	}
	post(first, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=already")
	want("posted twice", cola, 48)

	// A file with every kind of line: zero counts, a case barcode is 24
	// units, and what can't be used is named and can be downloaded.
	second, problem := send(map[string]string{"token": "count-file-2", "repeats": "add"},
		"Barcode,SKU,Product,Counted\n10012000001298,,,2\n,COLA,,1\n,JUICE,,0\n,,Mystery,4\n,,Soap,1.5\n,SOAP,,\n")
	if second == "" {
		t.Fatalf("refused: %.300s", problem)
	}
	body = office.page(second)
	for _, s := range []string{"Mystery", "Not in your products", "whole number", "1 product without a number", "added together"} {
		if !strings.Contains(body, s) {
			t.Errorf("the check page is missing %q", s)
		}
	}
	if left := office.do(http.MethodGet, second+"/left-out.csv", nil).Body.String(); !strings.Contains(left, ",Mystery,4,5,") {
		t.Errorf("the download of left out lines is wrong: %s", left)
	}
	post(second, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	want("2 cases and 1", cola, 49)
	want("a counted zero", juice, 0)

	// Undo puts back the difference, once, and keeps a sale made since.
	if _, err := products.AdjustStock(ctx, ws, cola, -4, nil, "damaged", "test", owner.User); err != nil {
		t.Fatal(err)
	}
	// The first count can't be taken back over the newer one.
	post(first, url.Values{"action": {"undo"}}, http.StatusConflict, "")
	want("an older count", cola, 45)
	if plan := office.page(second + "?undo=1"); !strings.Contains(plan, "Stock is put back for 2 products") {
		t.Error("the undo isn't explained before it is done")
	}
	// Without the page, or with another plan, nothing is put back.
	for _, plan := range []string{"", "0123"} {
		if rec := office.do(http.MethodPost, second, url.Values{"action": {"undo"}, "plan": {plan}}); rec.Code != http.StatusConflict {
			t.Errorf("undo with plan %q: %d", plan, rec.Code)
		}
	}
	want("not confirmed", cola, 45)
	rec := office.do(http.MethodPost, second, undoForm(second))
	undone := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(undone, "done=undone") {
		t.Fatalf("undo: %d %q", rec.Code, undone)
	}
	want("undone, with the damage kept", cola, 44)
	want("undone", juice, 3)
	if again := office.do(http.MethodPost, second, url.Values{"action": {"undo"}}).Header().Get("Location"); again != undone {
		t.Errorf("undone twice: %q and %q", undone, again)
	}
	want("undone twice", cola, 44)
	if strings.Contains(office.page(strings.Split(undone, "?")[0]), ">Undo</a>") {
		t.Error("an undo can be undone")
	}
	// Counted yesterday, one damaged since: the owner is asked, and the
	// difference keeps the damage.
	when := time.Now().Add(-24 * time.Hour)
	if _, err := pool.Exec(ctx, `UPDATE stock_movements SET created_at = NOW() - interval '2 days' WHERE workspace_id = $1 AND product_id = $2`, ws, chips); err != nil {
		t.Fatal(err)
	}
	if _, err := products.AdjustStock(ctx, ws, chips, -1, nil, "damaged", "test", owner.User); err != nil {
		t.Fatal(err)
	}
	var zone string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(NULLIF(time_zone, ''), 'America/Chicago') FROM workspaces WHERE id = $1`, ws).Scan(&zone); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	third, problem := send(map[string]string{"token": "count-file-3", "counted": "earlier", "when": when.In(loc).Format("2006-01-02T15:04"), "list": "SKU\tCounted\n00123\t7"}, "")
	if third == "" {
		t.Fatalf("refused: %.300s", problem)
	}
	post(third, url.Values{"action": {"post"}}, http.StatusConflict, "")
	want("not chosen yet", chips, 4)
	// A choice for all covers only what the page showed: one damaged after
	// that is asked about again, not overwritten.
	shown := func(path string) string {
		_, rest, _ := strings.Cut(office.page(path), `name="seen" value="`)
		n, _, _ := strings.Cut(rest, `"`)
		return n
	}
	seen := shown(third)
	if _, err := products.AdjustStock(ctx, ws, chips, -1, nil, "damaged", "test", owner.User); err != nil {
		t.Fatal(err)
	}
	post(third, url.Values{"action": {"post"}, "apply-all": {"exact"}, "seen": {seen}}, http.StatusConflict, "")
	want("one more damaged while choosing", chips, 3)
	post(third, url.Values{"action": {"post"}, "apply-all": {"keep"}, "seen": {shown(third)}}, http.StatusSeeOther, "done=posted")
	want("7 found of 5, then two damaged", chips, 5)

	// A paper count from before a newer one that matched is out of date.
	matched, _ := send(map[string]string{"token": "count-file-3b"}, "SKU,Counted\n00123,5")
	post(matched, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	// Nothing moved since, so only the time of counting tells them apart.
	if _, err := pool.Exec(ctx, `UPDATE stock_movements SET created_at = NOW() - interval '1 hour' WHERE workspace_id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	paper, _ := send(map[string]string{"token": "count-file-3c", "counted": "earlier", "when": time.Now().Add(-time.Minute).In(loc).Format("2006-01-02T15:04")}, "SKU,Counted\n00123,2")
	post(paper, url.Values{"action": {"post"}, "apply-all": {"exact"}, "seen": {shown(paper)}}, http.StatusConflict, "")
	want("the newer count", chips, 5)

	// Undoing the only count of a product makes it unknown again, whether
	// the count found some or none.
	for i, n := range []string{"4", "0"} {
		only, _ := send(map[string]string{"token": "count-soap-" + n}, "SKU,Counted\nSOAP,"+n)
		post(only, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
		if c, err := repository.NotCountedProducts(ctx, pool, ws); err != nil || c != 0 {
			t.Errorf("round %d: %d not counted after counting: %v", i, c, err)
		}
		post(only, undoForm(only), http.StatusSeeOther, "done=undone")
		want("undone", soap, 0)
		if c, err := repository.NotCountedProducts(ctx, pool, ws); err != nil || c != 1 {
			t.Errorf("round %d: %d not counted after the undo, want 1: %v", i, c, err)
		}
	}

	// A draft made before a newer count: leave that product out, post the rest.
	older, _ := send(map[string]string{"token": "count-file-4"}, "SKU,Counted\nCOLA,40\nJUICE,9")
	newer, _ := send(map[string]string{"token": "count-file-5"}, "SKU,Counted\nCOLA,41")
	post(newer, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	post(older, url.Values{"action": {"post"}}, http.StatusConflict, "")
	want("nothing posted", juice, 3)
	post(older, url.Values{"action": {"leave-out"}}, http.StatusSeeOther, "done=left-out")
	if !strings.Contains(office.page(older), "newer count stays") {
		t.Error("the product left out isn't named")
	}
	post(older, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	want("the newer count", cola, 41)
	want("the rest", juice, 9)

	// Changes: the difference applies whatever happened since the check, and
	// never to a product nobody has counted or below zero.
	adjust := map[string]string{"token": "count-file-6", "kind": "adjustment"}
	changes, problem := send(adjust, "SKU,Change\nCOLA,+5\nJUICE,-9\nSOAP,3\n00123,-50\n")
	if changes == "" {
		t.Fatalf("refused: %.300s", problem)
	}
	body = office.page(changes)
	if !strings.Contains(body, "Nobody has counted this product yet") || !strings.Contains(body, "Only 5 in stock") {
		t.Error("the check page doesn't say why two lines are left out")
	}
	if _, err := products.AdjustStock(ctx, ws, cola, -1, nil, "damaged", "test", owner.User); err != nil {
		t.Fatal(err)
	}
	post(changes, url.Values{"action": {"post"}, "kind": {"adjustment"}}, http.StatusSeeOther, "done=adjusted")
	want("41 less 1 plus 5", cola, 45)
	if lines := office.do(http.MethodGet, changes+"/changes.csv", nil).Body.String(); !strings.Contains(lines, "COLA,Cola,40,45,5,") {
		t.Errorf("the posted changes don't say what the stock was: %s", lines)
	}
	want("9 less 9", juice, 0)
	want("never counted", soap, 0)
	// Selling what an adjustment would take away stops all of it.
	adjust["token"] = "count-file-7"
	low, _ := send(adjust, "SKU,Change\nCOLA,1\n00123,-5")
	if _, err := products.AdjustStock(ctx, ws, chips, -1, nil, "damaged", "test", owner.User); err != nil {
		t.Fatal(err)
	}
	post(low, url.Values{"action": {"post"}}, http.StatusConflict, "")
	want("all or nothing", cola, 45)

	// A change waiting for a product whose only count is then undone.
	soapCount, _ := send(map[string]string{"token": "count-soap-last"}, "SKU,Counted\nSOAP,5")
	post(soapCount, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	adjust["token"] = "count-file-8"
	waiting, _ := send(adjust, "SKU,Change\nSOAP,3")
	post(soapCount, undoForm(soapCount), http.StatusSeeOther, "done=undone")
	post(waiting, url.Values{"action": {"post"}}, http.StatusConflict, "")
	want("not counted", soap, 0)

	// The page says Chips can't be put back. A delivery then makes it
	// possible: nothing moves until the owner has seen that.
	move := func(id, by int, reason string) {
		t.Helper()
		if _, err := products.AdjustStock(ctx, ws, id, by, nil, reason, "test", owner.User); err != nil {
			t.Fatal(err)
		}
	}
	both, _ := send(map[string]string{"token": "count-undo-plan"}, "SKU,Counted\n00123,10\nJUICE,2")
	post(both, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	want("counted", chips, 10)
	want("counted", juice, 2)
	move(chips, -8, domain.StockDamaged)
	shownPlan := office.page(both + "?undo=1")
	if !strings.Contains(shownPlan, "Stock is put back for 1 product,") || !strings.Contains(shownPlan, "Only 2 left") {
		t.Error("the page doesn't say Chips stays")
	}
	move(chips, 20, domain.StockCorrection)
	again := office.do(http.MethodPost, both, undoFields(shownPlan))
	if b := again.Body.String(); again.Code != http.StatusConflict || !strings.Contains(b, "Stock changed, so undoing") || !strings.Contains(b, "Stock is put back for 2 products") {
		t.Errorf("undo after a delivery: %d, or the page doesn't show the new plan", again.Code)
	}
	want("not put back unseen", chips, 22)
	want("not put back unseen", juice, 2)
	// A sale that changes neither which products nor by how much is fine.
	form := undoFields(again.Body.String())
	move(chips, -1, domain.StockDamaged)
	post(both, form, http.StatusSeeOther, "done=undone")
	want("put back, delivery and sale kept", chips, 15)
	want("put back", juice, 0)

	// Made to order (#1158) keeps no stock: such a product isn't on the sheet
	// or counted, a draft from before changes nothing, and an undo leaves it.
	track := func(id int, on bool) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = $2 WHERE id = $1`, id, on); err != nil {
			t.Fatal(err)
		}
	}
	made, _ := send(map[string]string{"token": "count-made-1"}, "SKU,Counted\n00123,20\nJUICE,6")
	post(made, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	draft, _ := send(map[string]string{"token": "count-made-2"}, "SKU,Counted\n00123,30\nJUICE,7")
	stale := undoFields(office.page(made + "?undo=1"))
	track(chips, false)
	post(made, stale, http.StatusConflict, "")
	want("the undo changed with the product", juice, 6)
	if p := office.page(made + "?undo=1"); !strings.Contains(p, "Made to order now") || !strings.Contains(p, "Stock is put back for 1 product,") {
		t.Error("the page doesn't say that a made-to-order product stays")
	}
	post(draft, url.Values{"action": {"post"}}, http.StatusSeeOther, "done=posted")
	want("a draft from before", chips, 20)
	want("the rest of the draft", juice, 7)
	post(draft, undoForm(draft), http.StatusSeeOther, "done=undone")
	post(made, undoForm(made), http.StatusSeeOther, "done=undone")
	want("left alone by the undo", chips, 20)
	want("undone beside it", juice, 0)
	if s := office.do(http.MethodGet, "/products/counts/sheet.csv", nil).Body.String(); strings.Contains(s, "Chips") || !strings.Contains(s, "Juice") {
		t.Errorf("a made-to-order product is on the count sheet: %s", s)
	}
	if to, body := send(map[string]string{"list": "SKU,Counted\n00123,4"}, ""); to != "" || !strings.Contains(body, "made to order") {
		t.Errorf("a made-to-order product was counted: %q", to)
	}
	track(chips, true)

	// Files that can't be used say why, keep what was typed and save nothing.
	var before, after int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_counts`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if to, body := send(map[string]string{"list": "SKU,Counted\nCOLA,4", "counted": "?"}, ""); to != "" || !strings.Contains(body, "Say when you counted") {
		t.Errorf("a count without its time went to %q", to)
	}
	for list, why := range map[string]string{
		"":                    "Choose a file, or paste",
		"SKU,Counted\nCOLA,":  "A blank means it wasn&#39;t counted",
		"SKU,Counted\nNOPE,4": "Not in your products",
		"COLA,4":              "first row has to name",
		"SKU,Price\nCOLA,4":   "first row has to name",
		"SKU,Change\nCOLA,4":  "Changes to add or take away",
	} {
		if to, body := send(map[string]string{"list": list}, ""); to != "" || !strings.Contains(body, why) || !strings.Contains(body, strings.Split(list, "\n")[0]) {
			t.Errorf("%q: went to %q, want %q on the page", list, to, why)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_counts`).Scan(&after); err != nil || after != before {
		t.Errorf("%d counts were saved by files that can't be used: %v", after-before, err)
	}

	// Stock, its history and the counts agree.
	if found, err := repository.InventoryDiscrepancies(ctx, pool, ws); err != nil || len(found) != 0 {
		t.Errorf("stock and its history disagree: %+v %v", found, err)
	}
}

// 10,000 products are read, posted and undone well inside the time a page
// has, and every one is right.
func TestStockCountFileLarge(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count_file_large")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "file-large@example.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name) SELECT $1, 'P' || g, 'Product ' || g FROM generate_series(1, 10000) g`, ws); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("g", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	b := &browser{t: t, app: secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false), cookies: map[string]string{handlers.SessionCookie: token}}
	var file strings.Builder
	file.WriteString("SKU,Counted\n")
	for i := 1; i <= 10_000; i++ {
		fmt.Fprintf(&file, "P%d,%d\n", i, i%30)
	}
	step := func(name string, f func()) {
		start := time.Now()
		f()
		if took := time.Since(start); took > 20*time.Second {
			t.Errorf("%s took %v", name, took)
		} else {
			t.Logf("%s: %v", name, took.Round(time.Millisecond))
		}
	}
	var to string
	step("read", func() {
		rec := postFile(t, b, "/products/counts/file", map[string]string{"token": "large", "counted": "now"}, "all.csv", []byte(file.String()))
		if to = rec.Header().Get("Location"); rec.Code != http.StatusSeeOther {
			t.Fatalf("read: %d %.300s", rec.Code, rec.Body.String())
		}
	})
	step("check page", func() {
		if page := b.page(to); !strings.Contains(page, "The first 200 of 10000 lines") || len(page) > 1<<20 {
			t.Errorf("the check page has %d bytes", len(page))
		}
	})
	step("post", func() {
		if rec := b.do(http.MethodPost, to, url.Values{"action": {"post"}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("post: %d", rec.Code)
		}
	})
	var wrong, uncounted int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND stock_quantity <> substr(sku, 2)::int % 30`, ws).Scan(&wrong); err != nil || wrong != 0 {
		t.Errorf("%d products have the wrong stock: %v", wrong, err)
	}
	if n, err := repository.NotCountedProducts(ctx, pool, ws); err != nil || n != 0 {
		t.Errorf("%d products still say never counted, want none: a zero was counted too: %v", n, err)
	}
	step("undo", func() {
		if rec := b.do(http.MethodPost, to, undoFields(b.page(to+"?undo=1"))); rec.Code != http.StatusSeeOther {
			t.Fatalf("undo: %d", rec.Code)
		}
	})
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM products WHERE workspace_id = $1 AND stock_quantity <> 0`, ws).Scan(&uncounted); err != nil || uncounted != 0 {
		t.Errorf("%d products were not put back: %v", uncounted, err)
	}
	if _, err := repository.UndoStockCount(ctx, pool, ws, 0, "", domain.User{}); !errors.Is(err, repository.ErrNotFound) {
		t.Errorf("undoing nothing: %v", err)
	}
	if found, err := repository.InventoryDiscrepancies(ctx, pool, ws); err != nil || len(found) != 0 {
		t.Errorf("stock and its history disagree: %d %v", len(found), err)
	}
}

var undoPlanField = regexp.MustCompile(`name="plan" value="([0-9a-f]+)"`)

// undoFields confirms the undo that a page shows.
func undoFields(page string) url.Values {
	form := url.Values{"action": {"undo"}}
	if m := undoPlanField.FindStringSubmatch(page); m != nil {
		form.Set("plan", m[1])
	}
	return form
}
