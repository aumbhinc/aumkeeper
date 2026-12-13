package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestStockCount covers shelf counts (#432): review before posting, sales
// or deliveries after counting handled explicitly, posting exactly once
// (repeats and concurrent approvals), the record kept, and owner/admin
// and workspace boundaries.
func TestStockCount(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_stock_count")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	products := repository.NewProductRepository(repos)
	owner := newAccount(t, ctx, pool, "count-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "count-neighbor@example.test")
	ws := owner.Workspace.ID

	product := func(wsID int, name string, stock int) int {
		t.Helper()
		var id int
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, stock_quantity) VALUES ($1, $2, $3, $4) RETURNING id`,
			wsID, strings.ToUpper(name[:3])+strconv.Itoa(wsID), name, stock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	apples, beans, corn := product(ws, "Apples", 10), product(ws, "Beans", 5), product(ws, "Corn", 3)
	theirs := product(neighbor.Workspace.ID, "Dates", 7)
	stock := func(id int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT stock_quantity FROM products WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	countedMoves := func(id int) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_movements WHERE product_id = $1 AND reason = 'counted'`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	move := func(id, change int, reason string) {
		t.Helper()
		if _, err := products.AdjustStock(ctx, ws, id, change, nil, reason, "test", owner.User); err != nil {
			t.Fatal(err)
		}
	}

	member, err := accounts.UpsertUser(ctx, "clerk@count.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID); err != nil {
		t.Fatal(err)
	}
	handler := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	logins := 0
	login := func(userID int) *browser {
		t.Helper()
		logins++
		token := strings.Repeat("k", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, userID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: handler, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, clerk, other := login(owner.User.ID), login(member.ID), login(neighbor.User.ID)

	// create submits the count form and returns the new count's ID.
	create := func(b *browser, token string, counts map[int]string) (int, *http.Response) {
		t.Helper()
		form := url.Values{"token": {token}, "note": {"Front shelf"}}
		for id, v := range counts {
			form.Set("count-"+strconv.Itoa(id), v)
		}
		rec := b.do(http.MethodPost, "/products/counts", form)
		res := rec.Result()
		loc := rec.Header().Get("Location")
		id, _ := strconv.Atoi(strings.TrimPrefix(loc, "/products/counts/"))
		return id, res
	}
	post := func(b *browser, id int, form url.Values) *http.Response {
		t.Helper()
		if form == nil {
			form = url.Values{}
		}
		form.Set("action", "post")
		return b.do(http.MethodPost, "/products/counts/"+strconv.Itoa(id), form).Result()
	}

	t.Run("members cannot count", func(t *testing.T) {
		if rec := clerk.do(http.MethodGet, "/products/counts", nil); rec.Code != http.StatusForbidden {
			t.Errorf("GET: %d, want 403", rec.Code)
		}
		if _, res := create(clerk, "m1", map[int]string{apples: "1"}); res.StatusCode != http.StatusForbidden {
			t.Errorf("POST: %d, want 403", res.StatusCode)
		}
		if strings.Contains(clerk.page("/products"), "/products/counts") {
			t.Error("members should not see the Count stock link")
		}
		if !strings.Contains(office.page("/products"), "/products/counts") {
			t.Error("owners should see the Count stock link")
		}
	})

	var first int
	t.Run("count a subset, once per form", func(t *testing.T) {
		page := office.page("/products/counts")
		if !strings.Contains(page, `inputmode="numeric"`) || !strings.Contains(page, "Apples") || strings.Contains(page, "Dates") {
			t.Fatal("the form should list this workspace's products with number keypads")
		}
		rec := office.do(http.MethodPost, "/products/counts", url.Values{"token": {"t0"}, "count-" + strconv.Itoa(apples): {"-3"}})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `value="-3"`) {
			t.Errorf("a negative count should be refused and kept on the form: %d", rec.Code)
		}
		var res *http.Response
		first, res = create(office, "t1", map[int]string{apples: "8", beans: "5", corn: ""})
		if res.StatusCode != http.StatusSeeOther || first == 0 {
			t.Fatalf("create: %d", res.StatusCode)
		}
		again, _ := create(office, "t1", map[int]string{apples: "8", beans: "5"})
		if again != first {
			t.Errorf("the same form twice made counts %d and %d", first, again)
		}
		var lines int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_count_lines WHERE count_id = $1`, first).Scan(&lines); err != nil || lines != 2 {
			t.Errorf("%d lines, want 2 (blank Corn skipped): %v", lines, err)
		}
		if stock(apples) != 10 {
			t.Error("saving a count must not change stock")
		}
	})

	t.Run("a delivery after counting needs a decision", func(t *testing.T) {
		move(apples, 4, domain.StockReceived) // 14 on hand now
		page := office.page("/products/counts/" + strconv.Itoa(first))
		if !strings.Contains(page, "Stock changed by &#43;4 since you counted (1 movement), so it&#39;s 14 now.") ||
			!strings.Contains(page, "stock becomes 12") || !strings.Contains(page, "−2") {
			t.Fatalf("review should explain the change and both choices:\n%s", page)
		}
		if res := post(office, first, nil); res.StatusCode != http.StatusConflict {
			t.Errorf("posting without a choice: %d, want 409", res.StatusCode)
		}
		if stock(apples) != 14 {
			t.Fatal("a refused post must not change stock")
		}
		if res := post(office, first, url.Values{"apply-" + strconv.Itoa(apples): {"keep"}}); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("post: %d", res.StatusCode)
		}
		if stock(apples) != 12 || stock(beans) != 5 || countedMoves(apples) != 1 || countedMoves(beans) != 0 {
			t.Fatalf("after posting: apples %d (want 12), beans %d (want 5), moves %d/%d", stock(apples), stock(beans), countedMoves(apples), countedMoves(beans))
		}
		var note string
		var applied int
		var counted, expected int
		if err := pool.QueryRow(ctx, `SELECT m.note, l.applied_change, l.counted, l.expected FROM stock_count_lines l
			JOIN stock_movements m ON m.id = l.movement_id WHERE l.count_id = $1 AND l.product_id = $2`, first, apples).
			Scan(&note, &applied, &counted, &expected); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(note, "Stock count #"+strconv.Itoa(first)) || applied != -2 || counted != 8 || expected != 10 {
			t.Errorf("record: note %q applied %d counted %d expected %d", note, applied, counted, expected)
		}
		// Approving again, by a double tap or the back button, changes nothing.
		res := post(office, first, url.Values{"apply-" + strconv.Itoa(apples): {"keep"}})
		if res.StatusCode != http.StatusSeeOther || !strings.Contains(res.Header.Get("Location"), "done=already") || stock(apples) != 12 || countedMoves(apples) != 1 {
			t.Errorf("repeat post: %d %s, apples %d", res.StatusCode, res.Header.Get("Location"), stock(apples))
		}
		if page := office.page("/products/counts/" + strconv.Itoa(first)); !strings.Contains(page, "Stock changed by −2 when posted.") {
			t.Error("a posted count should show what it changed")
		}
	})

	t.Run("concurrent approvals post once", func(t *testing.T) {
		id, _ := create(office, "t2", map[int]string{beans: "4"})
		var wg sync.WaitGroup
		errs := make([]error, 6)
		for i := range errs {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				errs[i] = repository.PostStockCount(ctx, pool, ws, id, nil, owner.User)
			}(i)
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case !errors.Is(err, repository.ErrCountClosed):
				t.Errorf("unexpected error: %v", err)
			}
		}
		if ok != 1 || stock(beans) != 4 || countedMoves(beans) != 1 {
			t.Errorf("%d posts succeeded, beans %d (want 4), %d counted moves", ok, stock(beans), countedMoves(beans))
		}
	})

	t.Run("a product counted again since must be recounted", func(t *testing.T) {
		x, _ := create(office, "t3", map[int]string{apples: "10"})
		y, _ := create(office, "t4", map[int]string{apples: "11"})
		if res := post(office, x, nil); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("post x: %d", res.StatusCode)
		}
		if res := post(office, y, url.Values{"apply-" + strconv.Itoa(apples): {"keep"}}); res.StatusCode != http.StatusConflict {
			t.Errorf("post y: %d, want 409", res.StatusCode)
		}
		if stock(apples) != 10 {
			t.Errorf("apples %d, want 10 from the first count only", stock(apples))
		}
		if page := office.page("/products/counts/" + strconv.Itoa(y)); !strings.Contains(page, "Another count was posted for this product") || strings.Contains(page, ">Post count<") {
			t.Error("the stale count should explain and hide Post")
		}
		discard := office.do(http.MethodPost, "/products/counts/"+strconv.Itoa(y), url.Values{"action": {"discard"}})
		if discard.Code != http.StatusSeeOther || stock(apples) != 10 {
			t.Errorf("discard: %d, apples %d", discard.Code, stock(apples))
		}
	})

	t.Run("set stock to exactly the count", func(t *testing.T) {
		id, _ := create(office, "t5", map[int]string{corn: "1"})
		move(corn, -1, domain.StockDamaged) // 2 on hand
		if res := post(office, id, url.Values{"apply-" + strconv.Itoa(corn): {"exact"}}); res.StatusCode != http.StatusSeeOther {
			t.Fatalf("post: %d", res.StatusCode)
		}
		if stock(corn) != 1 {
			t.Errorf("corn %d, want exactly 1", stock(corn))
		}
	})

	t.Run("workspaces stay separate", func(t *testing.T) {
		if rec := other.do(http.MethodGet, "/products/counts/"+strconv.Itoa(first), nil); rec.Code != http.StatusNotFound {
			t.Errorf("view: %d, want 404", rec.Code)
		}
		id, _ := create(office, "t6", map[int]string{corn: "0"})
		if res := post(other, id, nil); res.StatusCode != http.StatusNotFound || stock(corn) != 1 {
			t.Errorf("post another workspace's count: %d, corn %d", res.StatusCode, stock(corn))
		}
		var before int
		pool.QueryRow(ctx, `SELECT count(*) FROM stock_counts`).Scan(&before)
		if _, res := create(office, "t7", map[int]string{theirs: "1"}); res.StatusCode != http.StatusBadRequest {
			t.Errorf("counting another workspace's product: %d, want 400", res.StatusCode)
		}
		var after int
		pool.QueryRow(ctx, `SELECT count(*) FROM stock_counts`).Scan(&after)
		if after != before || stock(theirs) != 7 {
			t.Errorf("a refused count was saved (%d → %d) or touched their stock (%d)", before, after, stock(theirs))
		}
		if strings.Contains(other.page("/products/counts"), "Front shelf") || strings.Contains(other.page("/products/counts"), "Apples") {
			t.Error("another workspace sees these counts")
		}
	})
}
