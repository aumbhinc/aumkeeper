package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Receiving a delivery from the reorder list (#434): counted in cases with a
// base-unit total, an optional supplier reference and cost that averages
// into the product cost, partial deliveries, and a repeated submission
// that adds nothing.
func TestStockReceipts(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dsn, "e2e_stock_receipts")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "receipts@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other-receipts@example.com")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	repo := repository.NewProductRepository(repository.New(pool))
	svc := services.NewProductService(repo)
	p, err := svc.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, Name: "Cola", SKU: "COLA-R", Unit: "can", Price: 1.5, Cost: 1, StockQuantity: 12, ReorderLevel: 62, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := repo.SavePack(ctx, ws, p.ID, domain.Pack{Name: "Case", Units: 24, Price: 30, Active: true}, owner.User, "Added Case")
	if err != nil {
		t.Fatal(err)
	}
	h := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), svc)
	h.Locations = pool
	path := "/products/" + itoa(p.ID)
	send := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path+"/stock", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	get := func(acct domain.Account, target string) string {
		// A browser drops the #fragment of a redirect before requesting
		// it; httptest would pass it on inside the query string.
		target, _, _ = strings.Cut(target, "#")
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", target, rec.Code)
		}
		return rec.Body.String()
	}
	state := func() (stock int, cost float64, receipts, movements int) {
		t.Helper()
		err := pool.QueryRow(ctx, `SELECT p.stock_quantity, p.cost::float8,
			(SELECT count(*) FROM stock_receipts r WHERE r.product_id = p.id),
			(SELECT count(*) FROM stock_movements m WHERE m.product_id = p.id AND m.reason = 'received')
			FROM products p WHERE p.id = $1`, p.ID).Scan(&stock, &cost, &receipts, &movements)
		if err != nil {
			t.Fatal(err)
		}
		return
	}

	// The form offers the pack sizes and a one-time key.
	page := get(owner, path+"?receive=1")
	for _, want := range []string{`name="receiptKey" value="`, `data-units="24"`, `id="packCost"`, `id="receivePreview"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("receive form missing %q", want)
		}
	}
	if strings.Contains(get(member, path), `id="packCost"`) {
		t.Fatal("members should not see the cost field")
	}

	// First part of the delivery: 2 cases of 24 at $26.88 a case.
	first := url.Values{"reason": {"received"}, "quantity": {"2"}, "pack": {itoa(cs.ID)}, "packCost": {"26.88"},
		"vendorRef": {"INV-77"}, "receiptKey": {"receipt-key-0001"}}
	rec := send(owner, first)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "msg=received&") {
		t.Fatalf("receive: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	// 12 on hand at $1.00 plus 48 at $1.12: (12 + 53.76) / 60 = $1.096, kept
	// to 4 decimals (#578); the page shows it to the cent.
	if stock, cost, n, m := state(); stock != 60 || cost != 1.096 || n != 1 || m != 1 {
		t.Fatalf("after first receipt: stock %d cost %.4f receipts %d movements %d", stock, cost, n, m)
	}
	shown := get(owner, rec.Header().Get("Location"))
	for _, want := range []string{"Received <b class=\"num\">48</b> can (2 × Case of 24)", "ref INV-77", "$1.00 → <b>$1.10</b>",
		"Sales already made keep the cost", "Still at or below the reorder level of 62", "2 × Case (24 each) · Ref INV-77 · $26.88 per Case"} {
		if !strings.Contains(shown, want) {
			t.Errorf("receipt page missing %q", want)
		}
	}

	// The same form sent again (a double tap or a retry) adds nothing.
	again := send(owner, first)
	if again.Code != http.StatusSeeOther || !strings.Contains(again.Header().Get("Location"), "msg=received-again") {
		t.Fatalf("retry: %d %s", again.Code, again.Header().Get("Location"))
	}
	if stock, cost, n, m := state(); stock != 60 || cost != 1.096 || n != 1 || m != 1 {
		t.Fatalf("retry changed stock: %d %.4f %d %d", stock, cost, n, m)
	}
	if !strings.Contains(get(owner, again.Header().Get("Location")), "already recorded") {
		t.Fatal("retry should say the delivery was already recorded")
	}

	// Staff can receive, but not set a cost.
	withCost := url.Values{"reason": {"received"}, "quantity": {"5"}, "packCost": {"0.50"}, "receiptKey": {"receipt-key-0002"}}
	if rec := send(member, withCost); rec.Code != http.StatusForbidden {
		t.Fatalf("member cost: %d", rec.Code)
	}
	if stock, _, _, _ := state(); stock != 60 {
		t.Fatalf("refused receipt changed stock: %d", stock)
	}
	// The rest of the delivery, in single cans, without a cost.
	withCost.Del("packCost")
	rec = send(member, withCost)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("member receive: %d %s", rec.Code, rec.Body.String())
	}
	if stock, cost, n, m := state(); stock != 65 || cost != 1.096 || n != 2 || m != 2 {
		t.Fatalf("after second receipt: %d %.4f %d %d", stock, cost, n, m)
	}
	// 65 is above the reorder level, so it leaves the reorder list; staff
	// see the receipt without the cost.
	shown = get(member, rec.Header().Get("Location"))
	if !strings.Contains(shown, "Above the reorder level of 62") || strings.Contains(shown, "Cost per can:") {
		t.Fatal("member receipt notice wrong")
	}
	if got, err := repo.Get(ctx, ws, p.ID); err != nil || got.NeedsReorder() {
		t.Fatalf("still on the reorder list: %v", err)
	}

	// Bad input changes nothing.
	for name, form := range map[string]url.Values{
		"zero":       {"reason": {"received"}, "quantity": {"0"}, "receiptKey": {"receipt-key-0003"}},
		"other pack": {"reason": {"received"}, "quantity": {"1"}, "pack": {"999999"}, "receiptKey": {"receipt-key-0004"}},
		"cost":       {"reason": {"received"}, "quantity": {"1"}, "packCost": {"abc"}, "receiptKey": {"receipt-key-0005"}},
		"too many":   {"reason": {"received"}, "quantity": {"9999999"}, "pack": {itoa(cs.ID)}, "receiptKey": {"receipt-key-0006"}},
	} {
		if rec := send(owner, form); rec.Code < 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if stock, _, n, _ := state(); stock != 65 || n != 2 {
		t.Fatalf("bad input changed stock: %d %d", stock, n)
	}

	// Another workspace cannot receive into this product or read its receipt.
	if rec := send(other, url.Values{"reason": {"received"}, "quantity": {"1"}, "receiptKey": {"receipt-key-0007"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("other workspace: %d", rec.Code)
	}
	if _, err := repository.ReceiveStock(ctx, pool, other.Workspace.ID, p.ID, repository.ReceiptInput{Packs: 1, Key: "receipt-key-0008"}, other.User); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("other workspace repo: %v", err)
	}
	if _, err := repository.ReceiptByKey(ctx, pool, other.Workspace.ID, "receipt-key-0001"); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("other workspace read: %v", err)
	}
	colaFirst, err := repository.ReceiptByKey(ctx, pool, ws, "receipt-key-0001")
	if err != nil || colaFirst.ProductID != p.ID {
		t.Fatalf("first receipt by key: %+v %v", colaFirst, err)
	}
	if _, err := repository.ReceiptByID(ctx, pool, other.Workspace.ID, p.ID, colaFirst.ID); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("other workspace read by id: %v", err)
	}

	// A form key already used for Cola cannot receive another product: it
	// is refused, nothing is added to either product, and Cola's receipt is
	// never shown as the other product's.
	tea, err := svc.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, Name: "Tea", SKU: "TEA-R", Unit: "box", Price: 3, Cost: 2, StockQuantity: 5, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	teaPath := "/products/" + itoa(tea.ID)
	teaState := func() (stock int, cost float64, receipts int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT p.stock_quantity, p.cost::float8, (SELECT count(*) FROM stock_receipts r WHERE r.product_id = p.id)
			FROM products p WHERE p.id = $1`, tea.ID).Scan(&stock, &cost, &receipts); err != nil {
			t.Fatal(err)
		}
		return
	}
	reuse := url.Values{"reason": {"received"}, "quantity": {"4"}, "packCost": {"9.00"}, "receiptKey": {"receipt-key-0001"}}
	req := httptest.NewRequest(http.MethodPost, teaPath+"/stock", strings.NewReader(reuse.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reused := httptest.NewRecorder()
	asAccount(owner, h).ServeHTTP(reused, req)
	if reused.Code != http.StatusConflict || !strings.Contains(reused.Body.String(), "already used to receive another product") ||
		strings.Contains(reused.Body.String(), "Delivery received") {
		t.Fatalf("key reused on another product: %d %s", reused.Code, reused.Header().Get("Location"))
	}
	cents4 := int64(900)
	if _, err := repository.ReceiveStock(ctx, pool, ws, tea.ID, repository.ReceiptInput{Packs: 4, PackCostCents: &cents4, Key: "receipt-key-0001"}, owner.User); !errors.Is(err, repository.ErrReceiptKeyUsed) {
		t.Fatalf("repo key reused on another product: %v", err)
	}
	if stock, cost, n := teaState(); stock != 5 || cost != 2 || n != 0 {
		t.Fatalf("reused key changed Tea: stock %d cost %.2f receipts %d", stock, cost, n)
	}
	if stock, cost, n, m := state(); stock != 65 || cost != 1.096 || n != 2 || m != 2 {
		t.Fatalf("reused key changed Cola: %d %.4f %d %d", stock, cost, n, m)
	}
	// "Delivery received" shows only when the receipt is this product's.
	for _, target := range []string{
		teaPath + "?msg=received&receipt=" + itoa(int(colaFirst.ID)),
		teaPath + "?msg=received-again&receipt=" + itoa(int(colaFirst.ID)),
		path + "?msg=received&receipt=0",
		path + "?msg=received&receipt=abc",
		path + "?msg=received",
	} {
		if page := get(owner, target); strings.Contains(page, "Delivery received") || strings.Contains(page, `id="receipt"`) {
			t.Errorf("%s claims a delivery was received", target)
		}
	}
	if page := get(owner, path+"?msg=received&receipt="+itoa(int(colaFirst.ID))); !strings.Contains(page, "Delivery received") {
		t.Error("Cola's own receipt should still show")
	}
	// Another workspace's page for its own product never shows Cola's receipt.
	otherProduct, err := svc.CreateProductAs(ctx, domain.Product{WorkspaceID: other.Workspace.ID, Name: "Other", SKU: "OTHER-R", Unit: "unit", Price: 1, StockQuantity: 1, Status: "active"}, other.User)
	if err != nil {
		t.Fatal(err)
	}
	if page := get(other, "/products/"+itoa(otherProduct.ID)+"?msg=received&receipt="+itoa(int(colaFirst.ID))); strings.Contains(page, "Delivery received") || strings.Contains(page, "INV-77") {
		t.Error("another workspace was shown Cola's receipt")
	}

	if _, err := repository.ReceiveStock(ctx, pool, ws, p.ID, repository.ReceiptInput{Packs: 1, Key: "short"}, owner.User); !errors.Is(err, repository.ErrReceiptKey) {
		t.Fatalf("short key: %v", err)
	}

	// Concurrent submissions of one form receive once.
	var wg sync.WaitGroup
	ids := make([]int64, 8)
	errs := make([]error, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rc, err := repository.ReceiveStock(ctx, pool, ws, p.ID, repository.ReceiptInput{Packs: 3, Key: "receipt-key-race"}, owner.User)
			ids[i], errs[i] = rc.ID, err
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("race %d: id %d vs %d, %v", i, ids[i], ids[0], errs[i])
		}
	}
	if stock, _, n, m := state(); stock != 68 || n != 3 || m != 3 {
		t.Fatalf("race received more than once: %d %d %d", stock, n, m)
	}

	// The average is exact before its one rounding to 4 decimals (#578). 68
	// on hand at $1.096 plus a case of 24 at $9.62: (74.528 + 9.62) / 92 =
	// $0.914652…, which rounds to $0.9147. Rebuilding the delivery from the
	// rounded per-unit cost ($9.62 / 24 = $0.4008) loses a sliver and would
	// round to $0.9146.
	cents := int64(962)
	half, err := repository.ReceiveStock(ctx, pool, ws, p.ID, repository.ReceiptInput{PackID: cs.ID, Packs: 1, PackCostCents: &cents, Key: "receipt-key-halfcent"}, owner.User)
	if err != nil || half.Duplicate || half.CostBefore != 1.096 || half.CostAfter != 0.9147 || half.UnitCost == nil || *half.UnitCost != 0.4008 {
		t.Fatalf("half-cent average: %+v %v", half, err)
	}
	if stock, cost, n, m := state(); stock != 92 || cost != 0.9147 || n != 4 || m != 4 {
		t.Fatalf("after half-cent receipt: stock %d cost %.4f receipts %d movements %d", stock, cost, n, m)
	}
	// Retrying it neither adds stock nor averages the cost a second time.
	if rc, err := repository.ReceiveStock(ctx, pool, ws, p.ID, repository.ReceiptInput{PackID: cs.ID, Packs: 1, PackCostCents: &cents, Key: "receipt-key-halfcent"}, owner.User); err != nil || !rc.Duplicate || rc.ID != half.ID {
		t.Fatalf("half-cent retry: %+v %v", rc, err)
	}
	if stock, cost, n, m := state(); stock != 92 || cost != 0.9147 || n != 4 || m != 4 {
		t.Fatalf("half-cent retry changed state: stock %d cost %.4f receipts %d movements %d", stock, cost, n, m)
	}

	// Every receipt has its movement, and the movement matches the units.
	var mismatched int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM stock_receipts r LEFT JOIN stock_movements m ON m.id = r.movement_id
		WHERE r.product_id = $1 AND (m.id IS NULL OR m.change <> r.units OR m.balance <> r.stock_before + r.units)`, p.ID).Scan(&mismatched); err != nil || mismatched != 0 {
		t.Fatalf("receipts without a matching movement: %d %v", mismatched, err)
	}

	// One key sent for two products at once receives exactly one of them;
	// the other is refused, never reported as received.
	colaBefore, _, _, _ := state()
	teaBefore, _, _ := teaState()
	crossErrs := make([]error, 2)
	for i, pid := range []int{p.ID, tea.ID} {
		wg.Add(1)
		go func(i, pid int) {
			defer wg.Done()
			_, crossErrs[i] = repository.ReceiveStock(ctx, pool, ws, pid, repository.ReceiptInput{Packs: 1, Key: "receipt-key-crossrace"}, owner.User)
		}(i, pid)
	}
	wg.Wait()
	ok, used := 0, 0
	for _, err := range crossErrs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, repository.ErrReceiptKeyUsed):
			used++
		default:
			t.Fatalf("cross-product race: %v", err)
		}
	}
	colaAfter, _, _, _ := state()
	teaAfter, _, _ := teaState()
	if ok != 1 || used != 1 || (colaAfter-colaBefore)+(teaAfter-teaBefore) != 1 {
		t.Fatalf("cross-product race: ok %d refused %d, Cola %d→%d, Tea %d→%d", ok, used, colaBefore, colaAfter, teaBefore, teaAfter)
	}
}

// A member's product page shows no cost after a delivery with a cost (#781):
// not in the stock history note and not in the History list. Owners still
// see both.
func TestProductPageHidesDeliveryCostFromMembers(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dsn, "e2e_member_no_cost")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "member-no-cost@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	ws := owner.Workspace.ID
	repo := repository.NewProductRepository(repository.New(pool))
	svc := services.NewProductService(repo)
	p, err := svc.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, Name: "Cola", SKU: "COLA-N", Unit: "can", Price: 1.5, Cost: 1, StockQuantity: 12, ReorderLevel: 62, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := repo.SavePack(ctx, ws, p.ID, domain.Pack{Name: "Case", Units: 24, Price: 30, Active: true}, owner.User, "Added Case")
	if err != nil {
		t.Fatal(err)
	}
	h := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), svc)
	h.Locations = pool
	path := "/products/" + itoa(p.ID)

	form := url.Values{"reason": {"received"}, "quantity": {"2"}, "pack": {itoa(cs.ID)}, "packCost": {"26.88"},
		"vendorRef": {"INV-77"}, "note": {"left at back door"}, "receiptKey": {"receipt-key-0101"}}
	req := httptest.NewRequest(http.MethodPost, path+"/stock", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	asAccount(owner, h).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("receive: %d %s", rec.Code, rec.Body.String())
	}
	get := func(acct domain.Account) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	ownerPage := get(owner)
	for _, want := range []string{"$26.88 per Case", "Cost $"} {
		if !strings.Contains(ownerPage, want) {
			t.Errorf("owner page missing %q", want)
		}
	}
	memberPage := get(member)
	for _, bad := range []string{"$26.88", "per Case", "Cost $", "from a delivery"} {
		if strings.Contains(memberPage, bad) {
			t.Errorf("member page shows %q", bad)
		}
	}
	for _, want := range []string{"2 × Case (24 each) · Ref INV-77 · left at back door"} {
		if !strings.Contains(memberPage, want) {
			t.Errorf("member page missing %q", want)
		}
	}
}
