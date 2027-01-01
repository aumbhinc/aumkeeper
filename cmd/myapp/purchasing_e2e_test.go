package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestPurchasingEndToEnd drives the #538 procurement scenario through the
// real app routes on Postgres, as an owner would in the browser: add a
// supplier, order ten of a product with two on hand, approve and send,
// receive six then four (a double-submitted delivery and an over-receipt
// change nothing), record the supplier's bill once, pay it in two parts
// (an overpayment is refused), sell nine at the counter, and see the
// product back on the reorder list with three on hand at a level of four.
// At each step stock, stock movements, the averaged cost, the supplier
// balance and the books agree. A second business can neither see nor
// change any of it, and a team member cannot open purchasing. A separate
// order is part received and its remainder cancelled. Synthetic data only.
func TestPurchasingEndToEnd(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_purchasing")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	a := newAccount(t, ctx, pool, "purchasing-a@example.test")
	b := newAccount(t, ctx, pool, "purchasing-b@example.test")
	wsA, wsB := a.Workspace.ID, b.Workspace.ID
	member, err := accounts.UpsertUser(ctx, "purchasing-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, wsA, member.ID); err != nil {
		t.Fatal(err)
	}
	session := func(u domain.User, n string) string {
		t.Helper()
		tok := strings.Repeat("p", 42) + n
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return tok
	}
	tokA, tokB, tokM := session(a.User, "A"), session(b.User, "B"), session(member, "M")
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	owner := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tokA}}
	other := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tokB}}
	staff := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tokM}}

	q := func(dst any, sql string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(dst); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// Two units on hand at $2.00, sold at $5.00, reorder level 4.
	p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: wsA, SKU: "WIDGET", Name: "Synthetic widget", Unit: "each", Price: 5, Cost: 2,
		StockQuantity: 2, ReorderLevel: 4, Status: domain.ProductStatusActive,
	}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	stock := func() (n int) { q(&n, `SELECT stock_quantity FROM products WHERE id = $1`, p.ID); return }
	cost := func() (c float64) { q(&c, `SELECT cost::float8 FROM products WHERE id = $1`, p.ID); return }
	movements := func() (n int) { q(&n, `SELECT count(*) FROM stock_movements WHERE product_id = $1`, p.ID); return }
	journals := func(ws int) (n int) {
		q(&n, `SELECT count(*) FROM accounting_journals WHERE workspace_id = $1`, ws)
		return
	}
	net := func(ws int, code string) (n int64) {
		q(&n, `SELECT COALESCE(SUM(l.debit_cents - l.credit_cents), 0)::bigint
			FROM accounting_lines l
			JOIN accounting_accounts ac ON ac.id = l.account_id AND ac.workspace_id = l.workspace_id
			JOIN accounting_journals j ON j.id = l.journal_id AND j.workspace_id = l.workspace_id
			WHERE l.workspace_id = $1 AND ac.code = $2 AND j.posted`, ws, code)
		return
	}
	// agree: stock is the sum of its movements and every posted journal balances.
	agree := func(when string) {
		t.Helper()
		var bad int
		q(&bad, `SELECT count(*) FROM products WHERE id = $1 AND stock_quantity <> COALESCE((SELECT SUM(change) FROM stock_movements WHERE product_id = $1), 0)`, p.ID)
		if bad != 0 {
			t.Fatalf("%s: stock does not equal the sum of its movements", when)
		}
		q(&bad, `SELECT count(*) FROM (
			SELECT j.id FROM accounting_journals j JOIN accounting_lines l ON l.journal_id = j.id AND l.workspace_id = j.workspace_id
			WHERE j.workspace_id = $1 AND j.posted GROUP BY j.id HAVING SUM(l.debit_cents) <> SUM(l.credit_cents)) x`, wsA)
		if bad != 0 {
			t.Fatalf("%s: %d posted journals do not balance", when, bad)
		}
	}
	balance := func(supplierID int64) repository.SupplierBalance {
		t.Helper()
		bal, err := repository.SupplierBalanceFor(ctx, pool, wsA, supplierID)
		if err != nil {
			t.Fatal(err)
		}
		return bal
	}
	onReorderList := func(body string) bool { return strings.Contains(body, `name="pick" value="`+itoa(p.ID)+`"`) }
	tokenRe := regexp.MustCompile(`name="token" value="([0-9a-f]{32})"`)
	formToken := func(body string) string {
		t.Helper()
		m := tokenRe.FindStringSubmatch(body)
		if m == nil {
			t.Fatal("page has no form token")
		}
		return m[1]
	}
	orderIDRe := regexp.MustCompile(`^/purchasing/orders/([0-9]+)\?done=created$`)
	createdOrder := func(rec interface{ Header() http.Header }) string {
		t.Helper()
		m := orderIDRe.FindStringSubmatch(rec.Header().Get("Location"))
		if m == nil {
			t.Fatalf("new order redirect = %q", rec.Header().Get("Location"))
		}
		return m[1]
	}
	post := func(br *browser, path string, form url.Values, wantCode int) string {
		t.Helper()
		rec := br.do(http.MethodPost, path, form)
		if rec.Code != wantCode {
			t.Fatalf("POST %s %v: got %d %q, want %d\n%s", path, form, rec.Code, rec.Header().Get("Location"), wantCode, snippet(rec.Body.String()))
		}
		return rec.Header().Get("Location")
	}

	// A team member cannot open purchasing; the owner can.
	if rec := staff.do(http.MethodGet, "/purchasing", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("member GET /purchasing: %d, want 403", rec.Code)
	}
	overview := owner.page("/purchasing")
	if !onReorderList(overview) {
		t.Fatal("two on hand at a level of 4 is not on the reorder list")
	}

	// Add the supplier.
	post(owner, "/purchasing/suppliers", url.Values{"name": {"Synthetic Wholesale"}, "terms": {"Net 30"}, "leadDays": {"5"}}, http.StatusSeeOther)
	var supplierID int64
	q(&supplierID, `SELECT id FROM suppliers WHERE workspace_id = $1 AND name = 'Synthetic Wholesale'`, wsA)

	// Order ten at $3.00: a draft moves no stock and posts nothing.
	m0, j0 := movements(), journals(wsA)
	inv0, cogs0, ap0, chk0 := net(wsA, "1160"), net(wsA, "5100"), net(wsA, "2100"), net(wsA, "1110")
	overview = owner.page("/purchasing")
	rec := owner.do(http.MethodPost, "/purchasing/orders", url.Values{
		"token": {formToken(overview)}, "supplier": {fmt.Sprint(supplierID)},
		"product": {itoa(p.ID), "", ""}, "units": {"10", "", ""}, "cost": {"3.00", "", ""},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("create order: %d\n%s", rec.Code, snippet(rec.Body.String()))
	}
	poID := createdOrder(rec)
	orderPath := "/purchasing/orders/" + poID
	if body := owner.page(orderPath + "?done=created"); !strings.Contains(body, "PO-0001") || !strings.Contains(body, "Draft") || !strings.Contains(body, "$30.00") {
		t.Fatalf("order page after create:\n%s", snippet(body))
	}
	if stock() != 2 || movements() != m0 || journals(wsA) != j0 {
		t.Fatalf("a draft moved something: stock %d, movements %d/%d, journals %d/%d", stock(), movements(), m0, journals(wsA), j0)
	}
	// A draft is not on order yet: still suggested. Approved and sent, it is.
	if !onReorderList(owner.page("/purchasing")) {
		t.Fatal("a draft order took the product off the reorder list")
	}
	post(owner, orderPath, url.Values{"action": {"approve"}}, http.StatusSeeOther)
	post(owner, orderPath, url.Values{"action": {"send"}}, http.StatusSeeOther)
	if stock() != 2 || movements() != m0 || journals(wsA) != j0 {
		t.Fatalf("approving and sending moved something: stock %d, movements %d, journals %d", stock(), movements(), journals(wsA))
	}
	if onReorderList(owner.page("/purchasing")) {
		t.Fatal("ten on order covers the level, yet the product is still suggested")
	}
	if bal := balance(supplierID); bal.OnOrderCents != 3000 || bal.OwedCents != 0 {
		t.Fatalf("supplier balance once sent = %+v", bal)
	}

	// The second business sees none of it and cannot act on it.
	if body := other.page("/purchasing"); strings.Contains(body, "Synthetic Wholesale") || strings.Contains(body, "PO-0001") || strings.Contains(body, "Synthetic widget") {
		t.Fatal("business B's purchasing page shows business A's records")
	}
	if rec := other.do(http.MethodGet, orderPath, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("B opening A's order: %d, want 404", rec.Code)
	}
	var lineID int64
	q(&lineID, `SELECT id FROM purchase_order_lines WHERE workspace_id = $1 AND po_id = $2`, wsA, poID)
	for _, action := range []string{"approve", "send", "cancel", "receive", "bill", "pay"} {
		form := url.Values{"action": {action}, "token": {strings.Repeat("b", 32)}, "recv-" + fmt.Sprint(lineID): {"6"}, "amount": {"30.00"}}
		if rec := other.do(http.MethodPost, orderPath, form); rec.Code != http.StatusNotFound {
			t.Fatalf("B %s on A's order: %d, want 404", action, rec.Code)
		}
	}
	if rec := other.do(http.MethodPost, "/purchasing/suppliers/"+fmt.Sprint(supplierID)+"/archive", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("B archiving A's supplier: %d, want 404", rec.Code)
	}
	if stock() != 2 || journals(wsB) != 0 {
		t.Fatalf("B's posts changed something: A stock %d, B journals %d", stock(), journals(wsB))
	}

	// Receive six: 2 at $2.00 and 6 at $3.00 average to $2.75.
	if !strings.Contains(owner.page(orderPath), "receiving sets stock to just this delivery") {
		t.Error("missing guidance for uncounted deliveries")
	}
	receiveSix := url.Values{"action": {"receive"}, "token": {formToken(owner.page(orderPath))}, "recv-" + fmt.Sprint(lineID): {"6"}, "vendorRef": {"SLIP-1"}}
	if loc := post(owner, orderPath, receiveSix, http.StatusSeeOther); loc != orderPath+"?done=received" {
		t.Fatalf("receive six redirect %q", loc)
	}
	if stock() != 8 || cost() != 2.75 {
		t.Fatalf("after six: stock %d cost %.2f, want 8 at 2.75", stock(), cost())
	}
	// The same delivery form posted again receives nothing more.
	if loc := post(owner, orderPath, receiveSix, http.StatusSeeOther); loc != orderPath+"?done=receivedDup" || stock() != 8 {
		t.Fatalf("double-submitted delivery: %q, stock %d", loc, stock())
	}
	// Five when four are expected is refused whole.
	post(owner, orderPath, url.Values{"action": {"receive"}, "token": {formToken(owner.page(orderPath))}, "recv-" + fmt.Sprint(lineID): {"5"}}, http.StatusConflict)
	if stock() != 8 {
		t.Fatalf("an over-receipt changed stock to %d", stock())
	}
	// A product switched to made to order can't be received: the page says
	// why, and nothing is saved (#1158).
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = FALSE WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if rec := owner.do(http.MethodPost, orderPath, url.Values{"action": {"receive"}, "token": {formToken(owner.page(orderPath))}, "recv-" + fmt.Sprint(lineID): {"1"}}); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "is now made to order") {
		t.Fatalf("receiving a made-to-order product: status %d, want 409 with the reason", rec.Code)
	}
	if stock() != 8 {
		t.Fatalf("a refused delivery changed stock to %d", stock())
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET track_stock = TRUE WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	agree("after six")
	if body := owner.page(orderPath); !strings.Contains(body, "Partly received") {
		t.Fatal("order is not shown as partly received")
	}
	// Receive the last four: 8 at $2.75 and 4 at $3.00 average to $2.83.
	post(owner, orderPath, url.Values{"action": {"receive"}, "token": {formToken(owner.page(orderPath))}, "recv-" + fmt.Sprint(lineID): {"4"}}, http.StatusSeeOther)
	if stock() != 12 || cost() != 2.83 {
		t.Fatalf("after ten: stock %d cost %.2f, want 12 at 2.83", stock(), cost())
	}
	var status string
	q(&status, `SELECT status FROM purchase_orders WHERE id = $1`, poID)
	if status != repository.POStatusReceived {
		t.Fatalf("status after ten = %s", status)
	}
	if journals(wsA) != j0 {
		t.Fatalf("receiving posted %d journals; the bill posts the payable", journals(wsA)-j0)
	}
	agree("after ten")
	if bal := balance(supplierID); bal != (repository.SupplierBalance{ReceivedCents: 3000, UnbilledReceivedCents: 3000}) {
		t.Fatalf("supplier balance before the bill = %+v", bal)
	}

	// The supplier's bill posts once: debit inventory, credit payables.
	billForm := url.Values{"action": {"bill"}, "token": {formToken(owner.page(orderPath))}, "amount": {"30.00"}, "invoice": {"INV-100"}}
	if loc := post(owner, orderPath, billForm, http.StatusSeeOther); loc != orderPath+"?done=billed" {
		t.Fatalf("bill redirect %q", loc)
	}
	if loc := post(owner, orderPath, billForm, http.StatusSeeOther); loc != orderPath+"?done=billedDup" {
		t.Fatalf("bill posted twice: %q", loc)
	}
	post(owner, orderPath, url.Values{"action": {"bill"}, "token": {formToken(owner.page(orderPath))}, "amount": {"30.00"}, "invoice": {" inv-100 "}}, http.StatusConflict)
	if journals(wsA) != j0+1 {
		t.Fatalf("one bill, %d journals", journals(wsA)-j0)
	}
	if ap := net(wsA, "2100") - ap0; ap != -3000 {
		t.Fatalf("accounts payable %d after the bill, want -3000", ap)
	}
	if inv := net(wsA, "1160") - inv0; inv != 3000 {
		t.Fatalf("inventory %d after the bill, want 3000", inv)
	}
	if bal := balance(supplierID); bal != (repository.SupplierBalance{ReceivedCents: 3000, BilledCents: 3000, OwedCents: 3000}) {
		t.Fatalf("supplier balance after the bill = %+v", bal)
	}
	agree("after the bill")

	// Pay it: $10.00 now from checking, a replay pays once, more than is
	// owed is refused, another business's account is refused, then $20.00.
	page := owner.page(orderPath)
	if !strings.Contains(page, "$30.00 owed") {
		t.Fatalf("order page does not show $30.00 owed:\n%s", snippet(page))
	}
	var billID, checking, checkingB int64
	q(&billID, `SELECT id FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2`, wsA, poID)
	q(&checking, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1110'`, wsA)
	if _, err := repository.PayAccounts(ctx, pool, wsB); err != nil {
		t.Fatal(err)
	}
	q(&checkingB, `SELECT id FROM accounting_accounts WHERE workspace_id = $1 AND code = '1110'`, wsB)
	pay := func(amount string, account int64) url.Values {
		return url.Values{"action": {"pay"}, "token": {formToken(owner.page(orderPath))}, "bill": {fmt.Sprint(billID)},
			"account": {fmt.Sprint(account)}, "amount": {amount}}
	}
	first := pay("10.00", checking)
	if loc := post(owner, orderPath, first, http.StatusSeeOther); loc != orderPath+"?done=paid" {
		t.Fatalf("pay redirect %q", loc)
	}
	if loc := post(owner, orderPath, first, http.StatusSeeOther); loc != orderPath+"?done=paidDup" {
		t.Fatalf("payment posted twice: %q", loc)
	}
	post(owner, orderPath, pay("25.00", checking), http.StatusConflict)
	post(owner, orderPath, pay("5.00", checkingB), http.StatusBadRequest)
	if bal := balance(supplierID); bal != (repository.SupplierBalance{ReceivedCents: 3000, BilledCents: 3000, OwedCents: 2000, SettledCents: 1000}) {
		t.Fatalf("supplier balance after $10.00 = %+v", bal)
	}
	if ap, chk := net(wsA, "2100")-ap0, net(wsA, "1110")-chk0; ap != -2000 || chk != -1000 {
		t.Fatalf("after $10.00: payables %d checking %d, want -2000 and -1000", ap, chk)
	}
	if net(wsB, "1110") != 0 || journals(wsB) != 0 {
		t.Fatal("business B's books changed")
	}
	post(owner, orderPath, pay("20.00", checking), http.StatusSeeOther)
	if bal := balance(supplierID); bal.OwedCents != 0 || bal.SettledCents != 3000 {
		t.Fatalf("supplier balance once paid = %+v", bal)
	}
	if ap, chk := net(wsA, "2100")-ap0, net(wsA, "1110")-chk0; ap != 0 || chk != -3000 {
		t.Fatalf("once paid: payables %d checking %d, want 0 and -3000", ap, chk)
	}
	if body := owner.page("/purchasing"); !strings.Contains(body, "Nothing owed") {
		t.Fatal("the supplier list does not show the bill as paid")
	}
	agree("after paying")

	// Sell nine at the counter: three left, under the level of four, so
	// the product is back on the reorder list at the averaged cost.
	sale := owner.page("/addorder")
	saleToken := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(sale)
	if saleToken == nil {
		t.Fatal("sale page has no submission token")
	}
	var total float64
	post(owner, "/addorder", url.Values{"token": {saleToken[1]}, "action": {"charge"}, "customer": {"walkin"},
		"product": {itoa(p.ID)}, "quantity": {"9"}, "payMethod": {"cash"}, "payAmount": {"45.00"}}, http.StatusSeeOther)
	q(&total, `SELECT total::float8 FROM orders WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, wsA)
	if stock() != 3 || total != 45 {
		t.Fatalf("after selling nine: stock %d total %.2f, want 3 and 45.00", stock(), total)
	}
	if cogs := net(wsA, "5100") - cogs0; cogs != 9*283 {
		t.Fatalf("cost of goods sold %d, want %d", cogs, 9*283)
	}
	if inv := net(wsA, "1160") - inv0; inv != 3000-9*283 {
		t.Fatalf("inventory %d after the sale, want %d", inv, 3000-9*283)
	}
	overview = owner.page("/purchasing")
	if !onReorderList(overview) || !strings.Contains(overview, "3 on hand, reorder at 4") || !strings.Contains(overview, "Order 5 at $2.83") {
		t.Fatalf("after the sale the reorder list does not suggest 5 at $2.83:\n%s", snippet(overview))
	}
	agree("after the sale")

	// The reorder list makes the next draft order.
	rec = owner.do(http.MethodPost, "/purchasing/orders", url.Values{"token": {formToken(overview)}, "action": {"reorder"},
		"supplier": {fmt.Sprint(supplierID)}, "pick": {itoa(p.ID)}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("draft from reorder list: %d\n%s", rec.Code, snippet(rec.Body.String()))
	}
	second := createdOrder(rec)
	var units int
	var unitCost int64
	q(&units, `SELECT ordered_units FROM purchase_order_lines WHERE po_id = $1`, second)
	q(&unitCost, `SELECT unit_cost_cents FROM purchase_order_lines WHERE po_id = $1`, second)
	if units != 5 || unitCost != 283 {
		t.Fatalf("reorder draft: %d at %d cents, want 5 at 283", units, unitCost)
	}

	// Separately: part receive that order and cancel what hasn't arrived.
	secondPath := "/purchasing/orders/" + second
	post(owner, secondPath, url.Values{"action": {"approve"}}, http.StatusSeeOther)
	var secondLine int64
	q(&secondLine, `SELECT id FROM purchase_order_lines WHERE po_id = $1`, second)
	post(owner, secondPath, url.Values{"action": {"receive"}, "token": {formToken(owner.page(secondPath))}, "recv-" + fmt.Sprint(secondLine): {"2"}}, http.StatusSeeOther)
	post(owner, secondPath, url.Values{"action": {"cancel"}}, http.StatusSeeOther)
	var received, cancelled int
	q(&received, `SELECT received_units FROM purchase_order_lines WHERE id = $1`, secondLine)
	q(&cancelled, `SELECT cancelled_units FROM purchase_order_lines WHERE id = $1`, secondLine)
	q(&status, `SELECT status FROM purchase_orders WHERE id = $1`, second)
	if received != 2 || cancelled != 3 || status != repository.POStatusCancelled || stock() != 5 {
		t.Fatalf("cancel the rest: received %d cancelled %d status %s stock %d, want 2, 3, cancelled, 5", received, cancelled, status, stock())
	}
	// Nothing can arrive on a cancelled order.
	post(owner, secondPath, url.Values{"action": {"receive"}, "token": {formToken(owner.page(secondPath))}, "recv-" + fmt.Sprint(secondLine): {"1"}}, http.StatusConflict)
	if stock() != 5 {
		t.Fatalf("a delivery on a cancelled order changed stock to %d", stock())
	}
	agree("after cancelling the rest")
	if n := movements(); n != m0+4 {
		t.Fatalf("%d stock movements, want %d: three receipts and one sale", n-m0, 4)
	}
}

// snippet trims a page for a failure message.
func snippet(s string) string {
	if i := strings.Index(s, "<main"); i >= 0 {
		s = s[i:]
	}
	if len(s) > 3000 {
		s = s[:3000]
	}
	return s
}
