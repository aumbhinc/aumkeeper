package main

import (
	"context"
	"fmt"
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
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type sentMail []mail.Message

func (s *sentMail) Send(_ context.Context, m mail.Message) error {
	*s = append(*s, m)
	return nil
}

// A placed pickup order shows a confirmation and emails both sides once.
func TestPickupOrderConfirmation(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_pickup_confirmation")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "pickup-owner@example.test")
	ws := owner.Workspace.ID
	// Store alerts go only to a verified owner email (#1281).
	if _, err := pool.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, owner.User.ID); err != nil {
		t.Fatal(err)
	}
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx,
		domain.Product{WorkspaceID: ws, Name: "Coffee", SKU: "COF", Price: 12, StockQuantity: 5, Status: "active"}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 1000, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	// The store alert goes to the owner's verified sign-in email.
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "coffee-shop", DisplayName: "Coffee Shop", PickupAddress: "12 Old Main St", ArrivalInstructions: "Use the east door", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	sent := &sentMail{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, sent), false)
	shopper := &browser{t: t, app: app, cookies: map[string]string{}}
	if rec := shopper.do(http.MethodPost, "/shop/coffee-shop/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"2"}}); rec.Code != http.StatusOK {
		t.Fatalf("add to cart: status %d", rec.Code)
	}
	match := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(shopper.page("/shop/coffee-shop/cart/checkout"))
	if match == nil {
		t.Fatal("checkout has no quote")
	}
	form := url.Values{"quote": {html.UnescapeString(match[1])}, "name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}}
	submit := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "https://app.test/shop/coffee-shop/cart/checkout", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://app.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	rec := submit()
	if rec.Code != http.StatusCreated {
		t.Fatalf("place order: status %d %s", rec.Code, rec.Body)
	}
	for _, want := range []string{"Order received", "ORD-", "$20.00", "We sent a confirmation to ana@example.test", "Wait for the store to confirm it’s ready before traveling."} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("confirmation should show %q", want)
		}
	}
	if len(*sent) != 2 {
		t.Fatalf("sent %d emails, want 2", len(*sent))
	}
	alert, receipt := (*sent)[0], (*sent)[1]
	if alert.To != owner.User.Email || !strings.Contains(alert.Body, "555-0100") {
		t.Fatalf("store alert: %+v", alert)
	}
	if receipt.To != "ana@example.test" || !strings.Contains(receipt.Body, "12 Old Main St") || !strings.Contains(receipt.Body, "Coffee") || strings.Contains(receipt.Body, "Ana Lee") {
		t.Fatalf("customer copy: %+v", receipt)
	}

	rec = submit()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already placed") || len(*sent) != 2 {
		t.Fatalf("repeat submit: status %d, %d emails", rec.Code, len(*sent))
	}

	// The same page sent again after its 15 minutes still finds its order
	// (#1513). An expired page that placed nothing asks to review again.
	fresh := form.Get("quote")
	placedOrders := func() (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM orders WHERE workspace_id = $1", ws).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	form.Set("quote", expiredQuote(t, fresh, strings.Repeat("k", 32), ""))
	rec = submit()
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "already placed") || len(*sent) != 2 || placedOrders() != 1 {
		t.Fatalf("repeat submit of an expired page: status %d, %d emails, %d orders\n%s", rec.Code, len(*sent), placedOrders(), rec.Body)
	}
	form.Set("quote", expiredQuote(t, fresh, strings.Repeat("k", 32), strings.Repeat("ab", 24)))
	rec = submit()
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "already placed") || placedOrders() != 1 {
		t.Fatalf("expired page without an order: status %d, %d orders\n%s", rec.Code, placedOrders(), rec.Body)
	}
	form.Set("quote", fresh)

	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	signedIn := func(acct domain.Account, token string) *browser {
		t.Helper()
		if err := accounts.CreateSession(ctx, acct.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	office := signedIn(owner, strings.Repeat("o", 43))
	outsider := signedIn(newAccount(t, ctx, pool, "neighbor@example.test"), strings.Repeat("n", 43))
	const queue = handlers.PickupQueuePath
	var first int
	if err := pool.QueryRow(ctx, "SELECT id FROM orders WHERE workspace_id = $1", ws).Scan(&first); err != nil {
		t.Fatal(err)
	}
	events := 0
	// apply sends an action the way the queue page does: with the order's
	// current version and a new event ID (#524).
	apply := func(b *browser, id int, action, outcome string, extra ...string) {
		t.Helper()
		var version int
		if err := pool.QueryRow(ctx, `SELECT COALESCE((SELECT version FROM pickup_workflows WHERE order_id = $1), 0)`, id).Scan(&version); err != nil {
			t.Fatal(err)
		}
		events++
		form := url.Values{"action": {action}, "version": {strconv.Itoa(version)}, "event": {fmt.Sprintf("confirm-event-%06d", events)}}
		for i := 0; i+1 < len(extra); i += 2 {
			form.Set(extra[i], extra[i+1])
		}
		b.expect(http.MethodPost, queue+"/"+strconv.Itoa(id), form, queue, "notice", outcome)
	}
	requireQueue := func(want ...string) string {
		t.Helper()
		body := office.page(queue)
		for _, value := range want {
			if !strings.Contains(body, value) {
				t.Fatalf("queue missing %q", value)
			}
		}
		return body
	}
	store, err := repository.OwnerStorefront(ctx, pool, ws)
	if err != nil {
		t.Fatal(err)
	}
	store.PickupAddress, store.ArrivalInstructions = "90 New Main St", "Use the west door"
	if err := repository.SaveStorefrontDetails(ctx, pool, ws, store); err != nil {
		t.Fatal(err)
	}
	body := requireQueue("Ana Lee", "Accept", "Decline", "$20.00 due", "12 Old Main St", "Use the east door", "Email a pickup correction")
	if strings.Contains(body, "90 New Main St") {
		t.Fatal("store edit changed the original pickup location")
	}
	var taskID int
	if err := pool.QueryRow(ctx, "SELECT id FROM tasks WHERE workspace_id = $1 AND pickup_order_id = $2", ws, first).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	taskAnchor := "task-" + strconv.Itoa(taskID)
	taskLink := "/tasks?status=all#" + taskAnchor
	requireQueue("Ana Lee", "Accept", "$20.00 due", `href="`+taskLink+`"`)
	if body := office.page("/tasks?status=all"); !strings.Contains(body, `id="`+taskAnchor+`"`) || !strings.Contains(body, "Pick 2 × Coffee") {
		t.Fatal("fulfillment link did not lead to the order’s checklist")
	}
	if strings.Contains(outsider.page(queue), "Ana Lee") || strings.Contains(outsider.page("/tasks?status=all"), `id="`+taskAnchor+`"`) ||
		outsider.do(http.MethodPost, queue+"/"+strconv.Itoa(first), url.Values{"action": {"prepare"}}).Code != http.StatusNotFound {
		t.Fatal("neighbor could see or update another workspace's pickup")
	}
	member := owner
	member.Role = domain.RoleMember
	noAccess := asAccount(member, handlers.NewPickupQueueHandler(render.NewRenderer(loadTemplates(t), false),
		repository.NewPickupWorkflowRepository(repos), sent, time.UTC))
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		r := httptest.NewRecorder()
		noAccess.ServeHTTP(r, httptest.NewRequest(method, queue, nil))
		if r.Code != http.StatusForbidden {
			t.Fatalf("member %s pickup queue: %d, want 403", method, r.Code)
		}
	}

	statusPath := "/orders/" + strconv.Itoa(first) + "/status"
	if bypass := office.do(http.MethodPost, statusPath, url.Values{"status": {"fulfilled"}}); bypass.Code != http.StatusSeeOther ||
		bypass.Header().Get("Location") != queue+"#pickup-"+strconv.Itoa(first) {
		t.Fatalf("general Orders fulfillment did not route to the pickup queue: %d %s", bypass.Code, bypass.Header().Get("Location"))
	}
	requireQueue("Ana Lee", "Accept")
	apply(office, first, "collect", "changed")
	apply(office, first, "prepare", "changed") // must be accepted first
	apply(office, first, "accept", "", "estimate", "30")
	// The same row's forms share one event ID. Submitting Accept again is a
	// true replay ("done"); Decline from the stale page (Back button) with
	// that ID is refused, and the order stays accepted.
	stale := url.Values{"version": {"0"}, "event": {fmt.Sprintf("confirm-event-%06d", events)}, "estimate": {"30"}, "reason": {"Out of stock"}}
	stale.Set("action", "accept")
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(first), stale, queue, "notice", "done")
	stale.Set("action", "decline")
	office.expect(http.MethodPost, queue+"/"+strconv.Itoa(first), stale, queue, "notice", "reused")
	if body := requireQueue("Accepted", "Start preparing", "<dt>Ready about</dt>"); strings.Contains(body, "Out of stock") {
		t.Fatal("a refused decline left its reason on the order")
	}
	apply(office, first, "prepare", "")
	requireQueue("Preparing", "Mark ready", "<dt>Started</dt>")
	apply(office, first, "ready", "")
	requireQueue("Mark collected", "Send ready email", "<dt>Marked ready</dt>", "$20.00 due")
	if len(*sent) != 2 {
		t.Fatal("marking ready sent an email automatically")
	}
	apply(office, first, "notify", "sent")
	if len(*sent) != 3 || (*sent)[2].To != "ana@example.test" || !strings.Contains((*sent)[2].Subject, "Pickup ready") || !strings.Contains((*sent)[2].Body, "12 Old Main St") || strings.Contains((*sent)[2].Body, "90 New Main St") {
		t.Fatalf("unexpected ready email: %+v", *sent)
	}
	apply(office, first, "prepare", "")
	apply(office, first, "ready", "")
	if strings.Contains(requireQueue("Ready email sent."), "Send ready email") {
		t.Fatal("correcting readiness made the email available again")
	}
	apply(office, first, "notify", "changed")
	if len(*sent) != 3 {
		t.Fatal("duplicate ready email was sent")
	}
	apply(office, first, "collect", "unpaid") // $20.00 still owed
	apply(office, first, "collect", "reason", "unpaid", "1")
	apply(office, first, "collect", "", "unpaid", "1", "reason", "Regular customer, pays Friday")
	requireQueue("No pickups are waiting.", "Handed over unpaid: $20.00 owed.", "<dt>Collected</dt>", "$20.00 due", "View invoice", `href="`+taskLink+`"`)
	timeline := office.page("/orders/" + strconv.Itoa(first) + "/timeline")
	for _, title := range []string{"Pickup preparation started", "Pickup ready", "Pickup collected"} {
		if !strings.Contains(timeline, title) {
			t.Errorf("timeline missing %q", title)
		}
	}

	var status string
	var owed string
	if err := pool.QueryRow(ctx, `SELECT o.status, i.status || ' ' || i.amount || ' ' || i.amount_paid || ' ' || (i.due_date - i.issue_date)
		FROM orders o JOIN invoices i ON i.order_id = o.id WHERE o.id = $1`, first).Scan(&status, &owed); err != nil || status != "fulfilled" || owed != "unpaid 20.00 0.00 30" {
		t.Fatalf("unpaid handoff should leave one unpaid invoice (#1108): status %q, invoice %q, err %v", status, owed, err)
	}

	place := func(token, name, email string) domain.Order {
		t.Helper()
		order, err := repository.CreateGuestPickup(ctx, pool, repository.GuestPickup{
			WorkspaceID: ws, Slug: "coffee-shop", Token: token, Name: name, Email: email, Phone: "555-0100",
			Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}, ExpectedCents: 1000, UnitPrices: []int64{1000},
		})
		if err != nil {
			t.Fatal(err)
		}
		return order
	}
	paid := place(strings.Repeat("p", 32), "Paid buyer", "paid@example.test")
	apply(office, paid.ID, "accept", "", "estimate", "15")
	apply(office, paid.ID, "prepare", "")
	apply(office, paid.ID, "ready", "")
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), time.UTC)
	invoice, err := invoices.CreateInvoice(ctx, ws, paid.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := invoices.SetInvoiceStatus(ctx, ws, invoice.ID, domain.InvoiceStatusPaid); err != nil {
		t.Fatal(err)
	}
	requireQueue("Paid buyer", "No balance due")
	apply(office, paid.ID, "collect", "")
	requireQueue("Paid buyer", "No balance due", "View invoice")

	// Cancelling an online pickup from Orders follows the decline contract
	// (#760): owners and admins only, a reason the customer sees, and a
	// stable event ID so a repeated submit changes nothing.
	cancelled := place(strings.Repeat("c", 32), "Cancelled buyer", "cancelled@example.test")
	apply(office, cancelled.ID, "accept", "", "estimate", "15")
	cancelledPath := "/orders/" + strconv.Itoa(cancelled.ID) + "/status"
	pickupState := func(id int) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, `SELECT o.status || ' ' || p.stage || ' v' || p.version || ' ' ||
			(SELECT count(*) FROM pickup_events e WHERE e.order_id = o.id) || ' ' || (SELECT stock_quantity FROM products WHERE id = $2)
			FROM orders o JOIN pickup_workflows p ON p.order_id = o.id WHERE o.id = $1`, id, p.ID).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	ordersAs := func(acct domain.Account) http.Handler {
		return asAccount(acct, handlers.NewOrdersHandler(render.NewRenderer(loadTemplates(t), false),
			services.NewOrderService(repository.NewOrderRepository(repos), nil), nil, nil, time.UTC).
			WithPickups(repository.NewPickupWorkflowRepository(repos)))
	}
	cancelForm := url.Values{"status": {"cancelled"}, "version": {"1"}, "event": {"orders-cancel-event-0001"}, "reason": {"Out of beans today"}}
	before := pickupState(cancelled.ID) // open accepted v1, 1 event
	memberReq := httptest.NewRequest(http.MethodPost, cancelledPath, strings.NewReader(cancelForm.Encode()))
	memberReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	memberRec := httptest.NewRecorder()
	ordersAs(member).ServeHTTP(memberRec, memberReq)
	if memberRec.Code != http.StatusForbidden || pickupState(cancelled.ID) != before {
		t.Fatalf("member cancel of an online pickup: %d, %s (was %s)", memberRec.Code, pickupState(cancelled.ID), before)
	}
	noReason := url.Values{"status": {"cancelled"}, "version": {"1"}, "event": {"orders-cancel-event-0002"}}
	office.expect(http.MethodPost, cancelledPath, noReason, "/orders", "error", "pickup-reason")
	office.expect(http.MethodPost, cancelledPath, url.Values{"status": {"cancelled"}}, "/orders", "error", "pickup-stage") // no version or event ID: an old page
	if pickupState(cancelled.ID) != before {
		t.Fatalf("refused cancel changed the order: %s (was %s)", pickupState(cancelled.ID), before)
	}
	office.expect(http.MethodPost, cancelledPath, cancelForm, "/orders", "done", "cancelled")
	afterCancel := pickupState(cancelled.ID)
	if !strings.HasPrefix(afterCancel, "cancelled declined v2 2 ") {
		t.Fatalf("after owner cancel: %s", afterCancel)
	}
	var lastAction, lastReason, lastActor string
	if err := pool.QueryRow(ctx, `SELECT action || ' ' || from_stage || '>' || to_stage, reason, actor_label FROM pickup_events WHERE order_id = $1 ORDER BY id DESC LIMIT 1`,
		cancelled.ID).Scan(&lastAction, &lastReason, &lastActor); err != nil || lastAction != "decline accepted>declined" ||
		lastReason != "Out of beans today" || lastActor != owner.User.Email {
		t.Fatalf("decline history: %q %q %q (%v)", lastAction, lastReason, lastActor, err)
	}
	// Replaying the same submit is idempotent: same answer, nothing moves.
	office.expect(http.MethodPost, cancelledPath, cancelForm, "/orders", "done", "cancelled")
	if pickupState(cancelled.ID) != afterCancel {
		t.Fatalf("replayed cancel changed the order: %s (was %s)", pickupState(cancelled.ID), afterCancel)
	}
	statusToken, err := repository.IssuePickupStatusLink(ctx, pool, ws, cancelled.ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	statusPage := shopper.page(handlers.PickupStatusPath("coffee-shop", statusToken))
	if !strings.Contains(statusPage, "Out of beans today") || strings.Contains(statusPage, "Cancelled from Orders") {
		t.Fatal("the customer status page should give the store's reason")
	}
	apply(office, cancelled.ID, "ready", "changed")
	requireQueue("No pickups are waiting.", "Cancelled buyer", "Cancelled")
	storedProduct, err := repository.NewProductRepository(repos).Get(ctx, ws, p.ID)
	if err != nil || storedProduct.StockQuantity != 2 {
		t.Fatalf("stock after two handoffs and a cancellation: %+v, %v", storedProduct, err)
	}

	// No-shows (#530): before the handoff an owner can still decline a
	// preparing or ready order, which puts its stock back exactly once.
	// Members can't; an invoiced or collected order is refused.
	memberCancel := func(id int, form url.Values) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/orders/"+strconv.Itoa(id)+"/status", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		ordersAs(member).ServeHTTP(rec, req)
		return rec.Code
	}
	lastStep := func(id int) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, `SELECT action || ' ' || from_stage || '>' || to_stage || ' ' || reason || ' ' || actor_label
			FROM pickup_events WHERE order_id = $1 ORDER BY id DESC LIMIT 1`, id).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	customerSees := func(id int, reason string) {
		t.Helper()
		token, err := repository.IssuePickupStatusLink(ctx, pool, ws, id, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if page := shopper.page(handlers.PickupStatusPath("coffee-shop", token)); !strings.Contains(page, html.EscapeString(reason)) {
			t.Errorf("order %d: the customer status page should give the reason %q", id, reason)
		}
	}
	const noShow = "Customer didn't collect"

	late := place(strings.Repeat("l", 32), "Late buyer", "late@example.test")
	apply(office, late.ID, "accept", "", "estimate", "15")
	apply(office, late.ID, "prepare", "")
	held := pickupState(late.ID)
	if held != "open preparing v2 2 1" {
		t.Fatalf("preparing order: %s", held)
	}
	latePath := "/orders/" + strconv.Itoa(late.ID) + "/status"
	lateForm := url.Values{"status": {"cancelled"}, "version": {"2"}, "event": {"orders-cancel-event-0003"}, "reason": {noShow}}
	if code := memberCancel(late.ID, lateForm); code != http.StatusForbidden || pickupState(late.ID) != held {
		t.Fatalf("member cancel while preparing: %d, %s (was %s)", code, pickupState(late.ID), held)
	}
	office.expect(http.MethodPost, latePath, lateForm, "/orders", "done", "cancelled")
	if got := pickupState(late.ID); got != "cancelled declined v3 3 2" {
		t.Fatalf("owner decline while preparing: %s, want stock back to 2", got)
	}
	if got := lastStep(late.ID); got != "decline preparing>declined "+noShow+" "+owner.User.Email {
		t.Errorf("history: %q", got)
	}
	customerSees(late.ID, noShow)
	office.expect(http.MethodPost, latePath, lateForm, "/orders", "done", "cancelled") // replay
	if got := pickupState(late.ID); got != "cancelled declined v3 3 2" {
		t.Fatalf("replayed decline changed the order: %s", got)
	}
	// A form ID already spent on another step is "already used", not "changed".
	var prepareKey string
	if err := pool.QueryRow(ctx, `SELECT event_key FROM pickup_events WHERE order_id = $1 AND action = 'prepare'`, late.ID).Scan(&prepareKey); err != nil {
		t.Fatal(err)
	}
	office.expect(http.MethodPost, latePath, url.Values{"status": {"cancelled"}, "version": {"2"}, "event": {prepareKey}, "reason": {noShow}},
		"/orders", "error", "pickup-reused")
	if got := pickupState(late.ID); got != "cancelled declined v3 3 2" {
		t.Fatalf("reused form ID changed the order: %s", got)
	}

	// Ready: declined from the pickup queue, which now offers Decline there.
	readyOrder := place(strings.Repeat("r", 32), "Ready buyer", "ready@example.test")
	apply(office, readyOrder.ID, "accept", "", "estimate", "15")
	apply(office, readyOrder.ID, "prepare", "")
	apply(office, readyOrder.ID, "ready", "")
	if !strings.Contains(requireQueue("Ready buyer", "Customer didn"), `value="decline"`) {
		t.Fatal("the queue should offer Decline for a ready order")
	}
	readyHeld := pickupState(readyOrder.ID)
	if code := memberCancel(readyOrder.ID, url.Values{"status": {"cancelled"}, "version": {"3"}, "event": {"orders-cancel-event-0004"}, "reason": {noShow}}); code != http.StatusForbidden ||
		pickupState(readyOrder.ID) != readyHeld {
		t.Fatalf("member cancel while ready: %d, %s (was %s)", code, pickupState(readyOrder.ID), readyHeld)
	}
	apply(office, readyOrder.ID, "decline", "", "reason", noShow)
	if got := pickupState(readyOrder.ID); got != "cancelled declined v4 4 2" {
		t.Fatalf("owner decline while ready: %s, want stock back to 2", got)
	}
	if got := lastStep(readyOrder.ID); got != "decline ready>declined "+noShow+" "+owner.User.Email {
		t.Errorf("history: %q", got)
	}
	customerSees(readyOrder.ID, noShow)

	// Invoiced: refused, nothing moves (no money moves in a decline).
	billed := place(strings.Repeat("b", 32), "Billed buyer", "billed@example.test")
	apply(office, billed.ID, "accept", "", "estimate", "15")
	apply(office, billed.ID, "prepare", "")
	apply(office, billed.ID, "ready", "")
	if _, err := invoices.CreateInvoice(ctx, ws, billed.ID); err != nil {
		t.Fatal(err)
	}
	billedHeld := pickupState(billed.ID)
	office.expect(http.MethodPost, "/orders/"+strconv.Itoa(billed.ID)+"/status",
		url.Values{"status": {"cancelled"}, "version": {"3"}, "event": {"orders-cancel-event-0005"}, "reason": {noShow}}, "/orders", "error", "invoiced")
	apply(office, billed.ID, "decline", "invoiced", "reason", noShow)
	if got := pickupState(billed.ID); got != billedHeld || got != "open ready v3 3 1" {
		t.Fatalf("invoiced decline changed the order: %s (was %s)", got, billedHeld)
	}

	// Collected is final.
	collected := pickupState(paid.ID)
	office.expect(http.MethodPost, "/orders/"+strconv.Itoa(paid.ID)+"/status",
		url.Values{"status": {"cancelled"}, "version": {"4"}, "event": {"orders-cancel-event-0006"}, "reason": {noShow}}, "/orders", "error", "pickup-stage")
	if got := pickupState(paid.ID); got != collected || !strings.HasPrefix(got, "fulfilled collected v4 4 ") {
		t.Fatalf("collected order changed: %s (was %s)", got, collected)
	}
}
