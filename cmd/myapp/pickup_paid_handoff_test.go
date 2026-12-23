package main

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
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

// TestPickupPaidHandoff: a customer who pays at the counter is paid and
// handed over in one tap from the pickup queue (#1262). The payment goes
// through the invoice code (invoice, payment, books once), a repeat submit
// records nothing more, a stale page takes no money, and another business
// can't touch the order.
func TestPickupPaidHandoff(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_paid_handoff")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "paid-handoff-owner@example.test")
	ws := owner.Workspace.ID
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx,
		domain.Product{WorkspaceID: ws, Name: "Cold brew", SKU: "CB", Price: 5, Cost: 2, StockQuantity: 10, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 500, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "paid-handoff", DisplayName: "Paid Handoff", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &sentMail{}), false)

	// place puts one guest pickup order of qty cold brews and returns its ID.
	placed := 0
	place := func(qty int) int {
		t.Helper()
		shopper := &browser{t: t, app: app, cookies: map[string]string{}}
		if rec := shopper.do(http.MethodPost, "/shop/paid-handoff/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {strconv.Itoa(qty)}}); rec.Code != http.StatusOK {
			t.Fatalf("add to cart: status %d", rec.Code)
		}
		match := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page("/shop/paid-handoff/cart/checkout"))
		if match == nil {
			t.Fatal("checkout has no quote")
		}
		placed++
		form := url.Values{"quote": {html.UnescapeString(match[1])}, "name": {"Guest " + strconv.Itoa(placed)},
			"email": {"guest" + strconv.Itoa(placed) + "@example.test"}, "phone": {"555-0100"}}
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/paid-handoff/cart/checkout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("place order: status %d %s", rec.Code, rec.Body)
		}
		var id int
		if err := pool.QueryRow(ctx, "SELECT max(id) FROM orders WHERE workspace_id = $1", ws).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	accounts := repository.NewAccountRepository(repository.New(pool))
	signedIn := func(acct domain.Account, token string) *browser {
		t.Helper()
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	office := signedIn(owner, strings.Repeat("p", 43))
	outsider := signedIn(newAccount(t, ctx, pool, "paid-handoff-neighbor@example.test"), strings.Repeat("q", 43))
	const queue = handlers.PickupQueuePath
	version := func(id int) int {
		t.Helper()
		var v int
		if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT version FROM pickup_workflows WHERE order_id = $1), 0)`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	events := 0
	send := func(b *browser, id int, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return b.do(http.MethodPost, queue+"/"+strconv.Itoa(id), form)
	}
	step := func(id int, action string, extra ...string) {
		t.Helper()
		events++
		form := url.Values{"action": {action}, "version": {strconv.Itoa(version(id))}, "event": {"paid-handoff-ev-" + strconv.Itoa(1000+events)}}
		for i := 0; i+1 < len(extra); i += 2 {
			form.Set(extra[i], extra[i+1])
		}
		office.expect(http.MethodPost, queue+"/"+strconv.Itoa(id), form, queue, "notice", "")
	}
	ready := func(id int) {
		t.Helper()
		step(id, "accept", "estimate", "10")
		step(id, "prepare")
		step(id, "ready")
	}
	type money struct {
		invoices, payments, journals int
		status, method, stage        string
		paid                         float64
	}
	read := func(id int) money {
		t.Helper()
		var m money
		if err := pool.QueryRow(ctx, `
			SELECT (SELECT count(*) FROM invoices WHERE order_id = $1)::int,
			       (SELECT count(*) FROM invoice_payments ip JOIN invoices i ON i.id = ip.invoice_id WHERE i.order_id = $1)::int,
			       (SELECT count(*) FROM accounting_journals j JOIN invoices i ON j.source_key IN ('invoice-issue:' || i.id, 'invoice-payment:' || i.id)
			          WHERE i.order_id = $1)::int,
			       o.status, COALESCE((SELECT string_agg(ip.method, ',') FROM invoice_payments ip JOIN invoices i ON i.id = ip.invoice_id WHERE i.order_id = $1), ''),
			       COALESCE((SELECT stage FROM pickup_workflows WHERE order_id = $1), ''),
			       COALESCE((SELECT amount_paid::float8 FROM invoices WHERE order_id = $1 AND status <> 'void'), 0)
			FROM orders o WHERE o.id = $1`, id).Scan(&m.invoices, &m.payments, &m.journals, &m.status, &m.method, &m.stage, &m.paid); err != nil {
			t.Fatal(err)
		}
		return m
	}

	// 1. One tap at the counter: invoice, cash payment, handoff, books once.
	first := place(2) // 2 × $5.00, no sales tax on a new test workspace
	if body := office.page(queue); strings.Contains(body, `value="paid"`) {
		t.Fatal("a new order offered a paid handoff before it was ready")
	}
	ready(first)
	body := office.page(queue)
	for _, want := range []string{`name="action" value="paid"`, `name="due" value="1000"`, `name="method" value="cash" checked`, `name="method" value="card"`, "Paid $10.00, hand over", "Hand over unpaid ($10.00 owed)"} {
		if !strings.Contains(body, want) {
			t.Fatalf("ready order is missing %q", want)
		}
	}
	paid := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(first))}, "event": {"paid-handoff-first-0001"}, "method": {"cash"}, "due": {"1000"}}
	if strings.Contains(outsider.page(queue), "Guest 1") || send(outsider, first, paid).Code != http.StatusNotFound {
		t.Fatal("another business could see or pay this pickup")
	}
	if m := read(first); m.invoices != 0 || m.payments != 0 {
		t.Fatalf("the neighbor's submit wrote money records: %+v", m)
	}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(first), paid, queue, "notice", "paid")
	m := read(first)
	if m.invoices != 1 || m.payments != 1 || m.method != domain.PayCash || m.paid != 10 || m.status != domain.OrderStatusFulfilled || m.stage != "collected" || m.journals != 2 {
		t.Fatalf("after the paid handoff: %+v", m)
	}
	if !strings.Contains(office.page(queue+"?notice=paid"), "Payment recorded and order handed over.") {
		t.Fatal("the queue did not confirm the paid handoff")
	}
	// A repeat (double tap, Back and resubmit) records nothing more.
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(first), paid, queue, "notice", "done")
	if again := read(first); again != m {
		t.Fatalf("repeat submit changed money records: %+v, was %+v", again, m)
	}

	// 2. A stale page takes no money and hands nothing over.
	second := place(1)
	ready(second)
	stale := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(second) - 1)}, "event": {"paid-handoff-second-001"}, "method": {"card"}, "due": {"500"}}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(second), stale, queue, "notice", "changed")
	if m := read(second); m.invoices != 0 || m.payments != 0 || m.stage != "ready" {
		t.Fatalf("a stale page wrote money records: %+v", m)
	}
	// Only cash or card is taken at the counter.
	bad := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(second))}, "event": {"paid-handoff-second-002"}, "method": {"crypto"}, "due": {"500"}}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(second), bad, queue, "notice", "method")
	if m := read(second); m.invoices != 0 || m.payments != 0 {
		t.Fatalf("an unknown method wrote money records: %+v", m)
	}

	// 3. Part already paid on the invoice: the counter takes only the rest, by card.
	office.do(http.MethodPost, "/invoices", url.Values{"order": {strconv.Itoa(second)}})
	var invoiceID int
	if err := pool.QueryRow(ctx, "SELECT id FROM invoices WHERE order_id = $1", second).Scan(&invoiceID); err != nil {
		t.Fatalf("invoice for the second order: %v", err)
	}
	if rec := office.do(http.MethodPost, "/invoices/"+strconv.Itoa(invoiceID)+"/payments",
		url.Values{"amount": {"2.00"}, "method": {"cash"}, "requestKey": {"paid-handoff-part-0001"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("part payment: %d", rec.Code)
	}
	if body := office.page(queue); !strings.Contains(body, "Paid $3.00, hand over") {
		t.Fatal("the counter should offer only the remaining $3.00")
	}
	rest := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(second))}, "event": {"paid-handoff-second-003"}, "method": {"card"}, "due": {"300"}}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(second), rest, queue, "notice", "paid")
	if m := read(second); m.invoices != 1 || m.payments != 2 || m.method != "cash,card" && m.method != "card,cash" || m.paid != 5 || m.stage != "collected" {
		t.Fatalf("after paying the rest: %+v", m)
	}

	// 4. Review cases (#1264): each refused submit writes nothing at all.
	fourth := place(1)
	ready(fourth)
	nothing := func(id int, why string) {
		t.Helper()
		if m := read(id); m.invoices != 0 || m.payments != 0 || m.journals != 0 || m.stage != "ready" || m.status != domain.OrderStatusOpen {
			t.Fatalf("%s wrote records: %+v", why, m)
		}
	}
	// A malformed event key.
	short := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(fourth))}, "event": {"short"}, "method": {"cash"}, "due": {"500"}}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(fourth), short, queue, "notice", "changed")
	nothing(fourth, "a malformed event key")
	// The event key already spent on "ready" (an old page's form).
	var readyKey string
	if err := pool.QueryRow(ctx, `SELECT event_key FROM pickup_events WHERE order_id = $1 AND action = 'ready'`, fourth).Scan(&readyKey); err != nil {
		t.Fatal(err)
	}
	reused := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(fourth))}, "event": {readyKey}, "method": {"cash"}, "due": {"500"}}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(fourth), reused, queue, "notice", "reused")
	nothing(fourth, "a reused event key")
	// A form without the balance it showed.
	noDue := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(fourth))}, "event": {"paid-handoff-fourth-01"}, "method": {"cash"}}
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(fourth), noDue, queue, "notice", "method")
	nothing(fourth, "a form without its balance")
	// The page showed $3.00 after a $2.00 payment, then the payment was
	// removed: the stale form must not take $5.00 or hand over.
	office.do(http.MethodPost, "/invoices", url.Values{"order": {strconv.Itoa(fourth)}})
	var inv4 int
	if err := pool.QueryRow(ctx, "SELECT id FROM invoices WHERE order_id = $1", fourth).Scan(&inv4); err != nil {
		t.Fatal(err)
	}
	if rec := office.do(http.MethodPost, "/invoices/"+strconv.Itoa(inv4)+"/payments",
		url.Values{"amount": {"2.00"}, "method": {"cash"}, "requestKey": {"paid-handoff-part-0004"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("part payment: %d", rec.Code)
	}
	staleRest := url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(fourth))}, "event": {"paid-handoff-fourth-02"}, "method": {"cash"}, "due": {"300"}}
	var payID int
	if err := pool.QueryRow(ctx, "SELECT id FROM invoice_payments WHERE invoice_id = $1", inv4).Scan(&payID); err != nil {
		t.Fatal(err)
	}
	if rec := office.do(http.MethodPost, "/invoices/"+strconv.Itoa(inv4)+"/payments/"+strconv.Itoa(payID)+"/delete", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("remove payment: %d", rec.Code)
	}
	before := read(fourth)
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(fourth), staleRest, queue, "notice", "balance")
	if after := read(fourth); after != before || after.stage != "ready" || after.paid != 0 {
		t.Fatalf("a stale balance changed records: %+v, was %+v", after, before)
	}
	// The same form with the balance the page now shows works.
	staleRest.Set("due", "500")
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(fourth), staleRest, queue, "notice", "paid")
	if m := read(fourth); m.paid != 5 || m.stage != "collected" || m.status != domain.OrderStatusFulfilled {
		t.Fatalf("after paying the current balance: %+v", m)
	}

	// 5. Hand over unpaid still works as the exception, with a reason.
	third := place(1)
	ready(third)
	step(third, "collect", "unpaid", "1", "reason", "Paying on account")
	if m := read(third); m.invoices != 1 || m.payments != 0 || m.paid != 0 || m.stage != "collected" {
		t.Fatalf("unpaid handoff: %+v", m)
	}
	// Its invoice is in the books (#1108).
	var issues int
	if err := pool.QueryRow(ctx, `SELECT count(*)::int FROM accounting_journals j JOIN invoices i ON j.source_key = 'invoice-issue:' || i.id AND j.workspace_id = i.workspace_id
		WHERE i.order_id = $1 AND j.posted`, third).Scan(&issues); err != nil || issues != 1 {
		t.Fatalf("unpaid handoff posted %d invoice journals, want 1 (%v)", issues, err)
	}

	// 6. A paid handoff the books can't take is refused in plain words, with
	// a next step that works, and writes nothing (#1369).
	records := func(t *testing.T) string {
		t.Helper()
		var out string
		if err := pool.QueryRow(ctx, `
			SELECT concat_ws(' ',
			  'invoices', (SELECT count(*) FROM invoices WHERE workspace_id = $1),
			  'payments', (SELECT count(*) FROM invoice_payments WHERE workspace_id = $1),
			  'paid', (SELECT sum(amount_paid) FROM invoices WHERE workspace_id = $1),
			  'journals', (SELECT count(*) FROM accounting_journals WHERE workspace_id = $1),
			  'lines', (SELECT count(*) FROM accounting_lines WHERE workspace_id = $1),
			  'drawer', (SELECT count(*) FROM cash_drawer_movements WHERE workspace_id = $1),
			  'stock', (SELECT sum(stock_quantity) FROM products WHERE workspace_id = $1),
			  'stock moves', (SELECT count(*) FROM stock_movements WHERE workspace_id = $1),
			  'pickup steps', (SELECT count(*) FROM pickup_events WHERE workspace_id = $1),
			  'emails', (SELECT count(*) FROM pickup_notifications WHERE workspace_id = $1),
			  'open orders', (SELECT count(*) FROM orders WHERE workspace_id = $1 AND status = 'open'))`, ws).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	payForm := func(id int, method, event string) url.Values {
		t.Helper()
		return url.Values{"action": {"paid"}, "version": {strconv.Itoa(version(id))}, "event": {event}, "method": {method}, "due": {"500"}}
	}
	// refused submits form and checks the answer, the message and that no
	// record changed. It reports every miss, so one run shows them all.
	refused := func(t *testing.T, id int, form url.Values, notice string, says ...string) {
		t.Helper()
		before := records(t)
		rec := send(office, id, form)
		if after := records(t); after != before {
			t.Errorf("the refusal changed records:\n was %s\n now %s", before, after)
		}
		if m := read(id); m.stage != "ready" || m.status != domain.OrderStatusOpen {
			t.Errorf("the refusal moved the order: %+v", m)
		}
		want := queue + "?notice=" + notice + "#pickup-" + strconv.Itoa(id)
		if got := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || got != want {
			t.Errorf("paid handoff: got %d %q %q, want a redirect to %s", rec.Code, got, strings.TrimSpace(rec.Body.String()), want)
		}
		page := html.UnescapeString(office.page(queue + "?notice=" + notice))
		for _, text := range says {
			if !strings.Contains(page, text) {
				t.Errorf("the queue does not say %q", text)
			}
		}
	}
	invoice := func(id int) string {
		t.Helper()
		office.do(http.MethodPost, "/invoices", url.Values{"order": {strconv.Itoa(id)}})
		var inv int
		if err := pool.QueryRow(ctx, "SELECT id FROM invoices WHERE order_id = $1", id).Scan(&inv); err != nil {
			t.Fatalf("invoice for order %d: %v", id, err)
		}
		return strconv.Itoa(inv)
	}

	// The order's only invoice was voided.
	voided := place(1)
	ready(voided)
	office.expect(http.MethodPost, "/invoices/"+invoice(voided)+"/status", url.Values{"status": {"void"}}, "/invoices", "done", "void")
	t.Run("voided invoice", func(t *testing.T) {
		refused(t, voided, payForm(voided, "cash", "paid-handoff-voided-01"), "invoicevoided",
			"This order's invoice was voided", "can't have a second one", "Nothing changed.", "tick \"Hand over unpaid\"")
	})
	// The next step it names works: nothing is paid or posted.
	posted := read(voided)
	step(voided, "collect", "unpaid", "1", "reason", "Paid $5.00 cash, invoice voided")
	if m := read(voided); m.stage != "collected" || m.invoices != 1 || m.payments != 0 || m.journals != posted.journals {
		t.Fatalf("handover after the voided-invoice refusal: %+v", m)
	}

	// The books are closed for today: an order with no invoice yet, and one
	// already invoiced.
	fresh, billed := place(1), place(1)
	ready(fresh)
	ready(billed)
	invoice(billed)
	if err := repository.NewBooksLock(repository.New(pool)).Close(ctx, ws, owner.User.ID, time.Now().AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	closedSays := []string{"The books are closed for today's date", "Nothing changed.", "The owner can reopen the books on the Ledger page"}
	freshForm, billedForm := payForm(fresh, "cash", "paid-handoff-closed-01"), payForm(billed, "card", "paid-handoff-closed-02")
	t.Run("books closed, no invoice", func(t *testing.T) { refused(t, fresh, freshForm, "booksclosed", closedSays...) })
	t.Run("books closed, invoiced", func(t *testing.T) { refused(t, billed, billedForm, "booksclosed", closedSays...) })
	// The next step it names works: reopen, then the same submit goes through.
	office.expect(http.MethodPost, "/ledger/reopen-books", url.Values{"reason": {"Finish today's pickups"}}, "/ledger", "done", "reopened")
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(fresh), freshForm, queue, "notice", "paid")
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(billed), billedForm, queue, "notice", "paid")
	for _, id := range []int{fresh, billed} {
		if m := read(id); m.invoices != 1 || m.payments != 1 || m.paid != 5 || m.stage != "collected" {
			t.Fatalf("after reopening the books: %+v", m)
		}
	}
}
