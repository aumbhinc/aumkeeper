package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TestRoleMatrix drives the real router (buildRoutes) with one session per
// role and checks every sensitive route against the release matrix in
// docs/tenant-isolation-audit.md (#547, #140). Keep the two in step.
//
// Roles: the owner, an admin and a member of business A, a staff member
// signed in with a PIN on A's store device, the owner of business B using
// A's record IDs, and AumKeeper staff (ADMIN_EMAILS). The same checks run
// again after A's trial ends: on Free (#730) reads and downloads stay open
// and owners and admins keep saving their manual work.
// Every refused save is also checked in the database.
func TestRoleMatrix(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("STORE_PIN_KEY", "test-store-pin-key-0123456789abcdef")
	t.Setenv("ADMIN_EMAILS", "platform@matrix.test")
	// Invitation links need a base URL, and a captured mailer lets an
	// invitation really be sent, so a refused invite can't pass as "mail".
	t.Setenv("BASE_URL", "https://app.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_role_matrix")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	newID := func(sql string, args ...any) string {
		t.Helper()
		return strconv.Itoa(count(sql, args...))
	}

	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "owner@matrix.test")
	other := newAccount(t, ctx, pool, "other@matrix.test")
	platform := newAccount(t, ctx, pool, "platform@matrix.test")
	ws := owner.Workspace.ID
	join := func(email, role string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role)
		return u
	}
	admin := join("admin@matrix.test", domain.RoleAdmin)
	member := join("member@matrix.test", domain.RoleMember)

	// Business A's records. B's owner guesses these IDs.
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Matrixson", Email: "carl@client.test"})
	if err != nil {
		t.Fatal(err)
	}
	saffron, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "SAF", Name: "Saffron Matrix", Price: 10, Cost: 4, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	order, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: saffron.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, order.ID)
	if err != nil {
		t.Fatal(err)
	}
	customerID, productID, orderID, invoiceID := itoa(carl.ID), itoa(saffron.ID), itoa(order.ID), itoa(inv.ID)
	paymentID := newID(`INSERT INTO invoice_payments (workspace_id, invoice_id, paid_on, amount, method) VALUES ($1, $2, CURRENT_DATE, 5, 'cash') RETURNING id`, ws, inv.ID)
	ledgerID := newID(`INSERT INTO ledger_entries (workspace_id, entry_date, kind, category, description, amount) VALUES ($1, CURRENT_DATE, 'expense', 'Rent', 'Matrix rent', 50) RETURNING id`, ws)
	samID := newID(`INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status) VALUES ($1, 'Sam', 'Lee', 'Clerk', 'sam@matrix.test', 'active') RETURNING id`, ws)

	// Sessions are made directly, as the email link would.
	sessions := 0
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)
	signedIn := func(u domain.User) *browser {
		t.Helper()
		sessions++
		raw := sha256.Sum256([]byte(u.Email + "matrix" + strconv.Itoa(sessions)))
		token := base64.RawURLEncoding.EncodeToString(raw[:])
		hash := sha256.Sum256([]byte(token))
		if err := accounts.CreateSession(ctx, u.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}
	}
	ownerB, adminB, memberB := signedIn(owner.User), signedIn(admin), signedIn(member)
	otherB, platformB := signedIn(other.User), signedIn(platform.User)

	// A store device for A, with Sam signed in by PIN.
	ownerB.expect(http.MethodPost, "/store/pins/"+samID, url.Values{"pin": {"4831"}}, "/store/setup", "msg", "pin_set")
	storeB := signedIn(owner.User)
	storeB.expect(http.MethodPost, "/store/setup", url.Values{"name": {"Front till"}}, "/store", "msg", "ready")
	storeB.expect(http.MethodPost, "/store/signin", url.Values{"pin": {"4831"}}, "/myday", "msg", "store_hi")

	// check sends one request and compares the outcome with want: a status
	// code ("200"), or "->" and the start of the redirect target.
	check := func(who string, b *browser, method, path string, form url.Values, want string) {
		t.Helper()
		rec := b.do(method, path, form)
		got := strconv.Itoa(rec.Code)
		if rec.Code == http.StatusSeeOther || rec.Code == http.StatusFound {
			got = "->" + rec.Header().Get("Location")
		}
		if target, redirect := strings.CutPrefix(want, "->"); redirect {
			if !strings.HasPrefix(got, "->"+target) {
				t.Errorf("%s %s %s: got %s, want a redirect to %s", who, method, path, got, target)
			}
			return
		}
		if got != want {
			t.Errorf("%s %s %s: got %s, want %s", who, method, path, got, want)
		}
	}
	unchanged := func(what string, before int, sql string, args ...any) {
		t.Helper()
		if after := count(sql, args...); after != before {
			t.Errorf("%s changed: %d before, %d after", what, before, after)
		}
	}

	// Staff navigation uses the same role predicates as the guarded routes.
	for _, role := range []struct {
		name   string
		client *browser
		manage bool
	}{
		{"owner", ownerB, true},
		{"admin", adminB, true},
		{"member", memberB, false},
	} {
		page := role.client.page("/staffs")
		for _, path := range []string{"/staff/review", "/payroll", "/store/setup"} {
			if got := strings.Contains(page, `href="`+path+`"`); got != role.manage {
				t.Errorf("%s staff page shows %s = %v, want %v", role.name, path, got, role.manage)
			}
		}
	}

	today := time.Now()
	period := "from=" + today.AddDate(0, 0, -30).Format(time.DateOnly) + "&to=" + today.AddDate(0, 0, 1).Format(time.DateOnly)

	// Reads and downloads inside business A, by role. The store PIN
	// sign-in is sent back to My Day from every one of them.
	const (
		ok        = "200"
		forbidden = "403"
		notFound  = "404"
	)
	reads := []struct{ path, owner, admin, member string }{
		{"/ledger", ok, ok, forbidden},
		{"/ledger?format=csv&" + period, ok, ok, forbidden},
		{"/ledger/trial-balance", ok, ok, forbidden},
		{"/payroll", ok, ok, forbidden},
		{"/timesheet", ok, ok, ok}, // hours only, no pay
		{"/timesheet?format=csv", ok, ok, ok},
		{"/timesheet/review", ok, ok, forbidden},
		{"/staff/review", ok, ok, forbidden},
		{"/cash-drawer", ok, ok, forbidden},
		{"/data", ok, ok, ok},
		{"/data/export.zip", ok, ok, forbidden},
		{"/data/audit", ok, forbidden, forbidden},
		{"/settings/business", ok, forbidden, forbidden}, // an admin only once an owner allows them
		{"/settings/business/tax-categories", ok, forbidden, forbidden},
		{"/settings/business/summary", ok, forbidden, forbidden},
		{"/settings/business/summary.csv", ok, forbidden, forbidden},
		{"/executive", ok, ok, forbidden},
		{"/executive/products?" + period, ok, ok, forbidden},
		{"/executive/products?format=csv&" + period, ok, ok, forbidden},
		{"/register-report", ok, ok, forbidden},
		{"/register-report/sample.csv", ok, ok, forbidden},
		{"/register-report/summary", ok, ok, forbidden},
		{"/register-report/kept", ok, ok, forbidden},
		{"/advice", ok, forbidden, forbidden},
		{"/brief", ok, forbidden, forbidden},
		{"/executive/tax", ok, ok, forbidden},
		{"/executive/export.csv?kind=sales&" + period, ok, ok, forbidden},
		{"/products/catalog.pdf", ok, ok, ok},
		{"/products/import", ok, ok, forbidden},
		{"/products/import/1", notFound, notFound, forbidden},
		{"/team", ok, ok, ok},
		{"/assignments", ok, ok, notFound},
		{"/billing", ok, ok, ok},
		{"/invoices", ok, ok, ok},
		{"/invoices/" + invoiceID + ".pdf", ok, ok, ok},
		{"/customers/" + customerID + "/statement", ok, ok, forbidden},
		{"/orders/" + orderID + "/receipt", ok, ok, ok},
		{"/admin", notFound, notFound, notFound},
		{"/admin/users", notFound, notFound, notFound},
		{"/admin/growth", notFound, notFound, notFound},
		{"/admin/success", notFound, notFound, notFound},
		{"/admin/ai-economics", notFound, notFound, notFound},
		{"/admin/hq", notFound, notFound, notFound},
		{"/admin/businesses.csv", notFound, notFound, notFound},
		{"/admin/stores/live.json", notFound, notFound, notFound},
		{"/admin/billing", notFound, notFound, notFound},
		{"/admin/pricing-notice", notFound, notFound, notFound},
		{"/admin/clean-slate", notFound, notFound, notFound},
		{"/admin/feedback", notFound, notFound, notFound},
	}
	readAll := func(when string) {
		t.Helper()
		for _, r := range reads {
			check(when+" owner", ownerB, http.MethodGet, r.path, nil, r.owner)
			check(when+" admin", adminB, http.MethodGet, r.path, nil, r.admin)
			check(when+" member", memberB, http.MethodGet, r.path, nil, r.member)
			check(when+" store PIN", storeB, http.MethodGet, r.path, nil, "->/myday")
		}
	}
	readAll("trial")

	// Only AumKeeper staff reach the platform pages.
	for _, path := range []string{"/admin", "/admin/users", "/admin/growth", "/admin/ai-economics", "/admin/hq", "/admin/businesses.csv", "/admin/stores/live.json", "/admin/billing", "/admin/pricing-notice", "/admin/feedback", "/admin/clean-slate"} {
		check("platform admin", platformB, http.MethodGet, path, nil, ok)
	}

	// Business B's owner with A's record IDs: nothing to read...
	for _, path := range []string{
		"/invoices/" + invoiceID + ".pdf",
		"/customers/" + customerID + "/statement",
		"/customers/" + customerID,
		"/orders/" + orderID + "/receipt",
		"/products/" + productID,
	} {
		check("other business", otherB, http.MethodGet, path, nil, notFound)
	}
	for _, path := range []string{"/executive?" + period, "/executive/products?" + period, "/executive/products?format=csv&" + period, "/ledger", "/invoices", "/customers", "/products"} {
		if body := otherB.page(path); strings.Contains(body, "Saffron Matrix") || strings.Contains(body, "Matrixson") || strings.Contains(body, "Matrix rent") {
			t.Errorf("other business GET %s shows business A's records", path)
		}
	}
	// ...and nothing to change.
	payments := `SELECT count(*) FROM invoice_payments WHERE invoice_id = $1`
	paid := count(payments, inv.ID)
	otherB.do(http.MethodPost, "/invoices/"+invoiceID+"/payments", url.Values{"amount": {"1.00"}, "method": {"cash"}, "requestKey": {"matrix-other-business"}})
	otherB.do(http.MethodPost, "/invoices/"+invoiceID+"/payments/"+paymentID+"/delete", nil)
	unchanged("A's invoice payments, from business B", paid, payments, inv.ID)
	invoiceOpen := `SELECT count(*) FROM invoices WHERE id = $1 AND status = 'unpaid'`
	otherB.do(http.MethodPost, "/invoices/"+invoiceID+"/status", url.Values{"status": {"void"}})
	unchanged("A's invoice status, from business B", 1, invoiceOpen, inv.ID)
	ledgerRows := `SELECT count(*) FROM ledger_entries WHERE workspace_id = $1`
	otherB.do(http.MethodPost, "/ledger/"+ledgerID+"/delete", nil)
	unchanged("A's ledger, from business B", 1, ledgerRows, ws)
	roles := `SELECT count(*) FROM workspace_members WHERE workspace_id = $1 AND ((user_id = $2 AND role = 'admin') OR (user_id = $3 AND role = 'member'))`
	check("other business", otherB, http.MethodPost, "/team/remove", url.Values{"user": {itoa(member.ID)}}, "->/team?err=")
	check("other business", otherB, http.MethodPost, "/team/role", url.Values{"user": {itoa(admin.ID)}, "role": {"member"}}, "->/team?err=")
	unchanged("A's team, from business B", 2, roles, ws, admin.ID, member.ID)

	// Members can't manage the team, billing, money or the business.
	invites := `SELECT count(*) FROM invitations WHERE workspace_id = $1`
	check("member", memberB, http.MethodPost, "/team/invite", url.Values{"email": {"new@matrix.test"}, "role": {"member"}}, "->/team?err=forbidden")
	check("member", memberB, http.MethodPost, "/team/role", url.Values{"user": {itoa(admin.ID)}, "role": {"member"}}, "->/team?err=forbidden")
	check("member", memberB, http.MethodPost, "/team/remove", url.Values{"user": {itoa(admin.ID)}}, "->/team?err=forbidden")
	check("member", memberB, http.MethodPost, "/billing/portal", nil, "->/billing?err=forbidden")
	check("member", memberB, http.MethodPost, "/billing/order/cancel", url.Values{"id": {"1"}}, "->/billing?err=forbidden")
	check("member", memberB, http.MethodPost, "/ledger", url.Values{"kind": {"expense"}, "category": {"Rent"}, "amount": {"9"}}, forbidden)
	check("member", memberB, http.MethodPost, "/ledger/"+ledgerID+"/delete", nil, forbidden)
	check("member", memberB, http.MethodPost, "/cash-drawer", url.Values{"action": {"open"}}, forbidden)
	check("member", memberB, http.MethodPost, "/payroll", nil, forbidden)
	check("member", memberB, http.MethodPost, "/invoices/reminders", url.Values{"on": {"1"}}, forbidden)
	check("member", memberB, http.MethodPost, "/data/delete", url.Values{"confirm": {owner.Workspace.Name}}, forbidden)
	unchanged("invitations after member attempts", 0, invites, ws)
	unchanged("team after member attempts", 2, roles, ws, admin.ID, member.ID)
	unchanged("ledger after member attempts", 1, ledgerRows, ws)

	// Admins manage the team but can't change the owner or delete the business.
	ownerRole := `SELECT count(*) FROM workspace_members WHERE workspace_id = $1 AND user_id = $2 AND role = 'owner'`
	check("admin", adminB, http.MethodPost, "/team/role", url.Values{"user": {itoa(owner.User.ID)}, "role": {"member"}}, "->/team?err=")
	check("admin", adminB, http.MethodPost, "/team/remove", url.Values{"user": {itoa(owner.User.ID)}}, "->/team?err=")
	check("admin", adminB, http.MethodPost, "/data/delete", url.Values{"confirm": {owner.Workspace.Name}}, forbidden)
	unchanged("owner after admin attempts", 1, ownerRole, ws, owner.User.ID)
	unchanged("business after admin attempts", 1, `SELECT count(*) FROM workspaces WHERE id = $1`, ws)

	// The store PIN sign-in can't save anything outside its own day.
	for _, path := range []string{"/ledger", "/team/invite", "/data/delete", "/billing/portal", "/invoices/" + invoiceID + "/payments", "/addcustomer"} {
		check("store PIN", storeB, http.MethodPost, path, url.Values{"amount": {"1"}, "email": {"pin@matrix.test"}, "firstName": {"Pin"}}, forbidden)
	}
	unchanged("A's invoice payments after store attempts", paid, payments, inv.ID)
	unchanged("invitations after store attempts", 0, invites, ws)

	// A's trial ends. On Free forever (#730, superseding #639's read-only
	// state) reads and downloads stay open for everyone (members still
	// can't see money), and owners and admins keep saving manual work: no
	// save is sent to /dashboard?plan=ended. Roles still apply.
	exec(`UPDATE subscriptions SET status = 'trialing', trial_ends_at = NOW() - INTERVAL '1 minute' WHERE workspace_id = $1`, ws)
	exec(`UPDATE entitlement_grants SET starts_at = NOW() - INTERVAL '40 days', ends_at = NOW() - INTERVAL '1 second' WHERE workspace_id = $1`, ws)
	readAll("ended trial")
	// Each save gets the same answer it gets during the trial, and the
	// database shows it landed. A 403, a 500 or a plan=ended redirect fails.
	saved := func(who string, b *browser, path string, form url.Values, want string) {
		t.Helper()
		check("ended trial "+who, b, http.MethodPost, path, form, want)
	}
	lastID := func(sql string, args ...any) string {
		t.Helper()
		return newID(`SELECT COALESCE(max(id), 0) FROM `+sql, args...)
	}

	// Ledger: each adds an entry; the owner deletes the original, the
	// admin deletes the owner's new one.
	expense := url.Values{"kind": {"expense"}, "category": {"Rent"}, "amount": {"9"}, "date": {today.Format(time.DateOnly)}}
	saved("owner", ownerB, "/ledger", expense, "->/ledger?done=added")
	ownerEntry := lastID(`ledger_entries WHERE workspace_id = $1`, ws)
	saved("admin", adminB, "/ledger", expense, "->/ledger?done=added")
	unchanged("ledger after ended-trial adds", 3, ledgerRows, ws)
	saved("owner", ownerB, "/ledger/"+ledgerID+"/delete", nil, "->/ledger?done=deleted")
	saved("admin", adminB, "/ledger/"+ownerEntry+"/delete", nil, "->/ledger?done=deleted")
	unchanged("ledger after ended-trial deletes", 1, ledgerRows, ws)

	// Team: each sends an invitation.
	saved("owner", ownerB, "/team/invite", url.Values{"email": {"late-owner@matrix.test"}, "role": {"member"}}, "->/team?msg=sent")
	saved("admin", adminB, "/team/invite", url.Values{"email": {"late-admin@matrix.test"}, "role": {"member"}}, "->/team?msg=sent")
	unchanged("invitations after the trial ended", 2, invites, ws)

	// Customers: each adds one.
	customerRows := `SELECT count(*) FROM customers WHERE workspace_id = $1`
	customersBefore := count(customerRows, ws)
	saved("owner", ownerB, "/addcustomer", url.Values{"firstName": {"Late"}, "lastName": {"Owner"}}, "->/customers?customer=")
	saved("admin", adminB, "/addcustomer", url.Values{"firstName": {"Late"}, "lastName": {"Admin"}}, "->/customers?customer=")
	unchanged("customers after the trial ended", customersBefore+2, customerRows, ws)

	// Invoice payments: each records one; the owner removes the original,
	// the admin removes the owner's new one.
	cash := func(key string) url.Values {
		return url.Values{"amount": {"1.00"}, "method": {"cash"}, "requestKey": {key}}
	}
	saved("owner", ownerB, "/invoices/"+invoiceID+"/payments", cash("matrix-owner-payment"), "->/invoices?id="+invoiceID+"&done=payment")
	ownerPayment := lastID(`invoice_payments WHERE invoice_id = $1`, inv.ID)
	saved("admin", adminB, "/invoices/"+invoiceID+"/payments", cash("matrix-admin-payment"), "->/invoices?id="+invoiceID+"&done=payment")
	unchanged("invoice payments after ended-trial payments", paid+2, payments, inv.ID)
	saved("owner", ownerB, "/invoices/"+invoiceID+"/payments/"+paymentID+"/delete", nil, "->/invoices?id="+invoiceID+"&done=payment_removed")
	saved("admin", adminB, "/invoices/"+invoiceID+"/payments/"+ownerPayment+"/delete", nil, "->/invoices?id="+invoiceID+"&done=payment_removed")
	unchanged("invoice payments after ended-trial removals", paid, payments, inv.ID)

	// Invoice status: each voids an invoice of its own.
	order2, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: saffron.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	inv2, err := invoices.CreateInvoice(ctx, ws, order2.ID)
	if err != nil {
		t.Fatal(err)
	}
	invoice2ID := itoa(inv2.ID)
	void := url.Values{"status": {"void"}}
	saved("owner", ownerB, "/invoices/"+invoiceID+"/status", void, "->/invoices?id="+invoiceID+"&done=void")
	saved("admin", adminB, "/invoices/"+invoice2ID+"/status", void, "->/invoices?id="+invoice2ID+"&done=void")
	unchanged("voided invoices after the trial ended", 2, `SELECT count(*) FROM invoices WHERE workspace_id = $1 AND id IN ($2, $3) AND status = 'void'`, ws, inv.ID, inv2.ID)

	// Cash drawer: the owner opens yesterday's drawer, the admin pays in.
	day := time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly)
	saved("owner", ownerB, "/cash-drawer", url.Values{"action": {"open"}, "date": {day}, "token": {"late-open"}, "amount": {"100"}}, "->/cash-drawer?date="+day)
	saved("admin", adminB, "/cash-drawer", url.Values{"action": {"paid_in"}, "date": {day}, "token": {"late-in"}, "amount": {"5"}, "note": {"Float top-up"}}, "->/cash-drawer?date="+day)
	unchanged("cash drawer days after the trial ended", 1, `SELECT count(*) FROM cash_drawer_days WHERE workspace_id = $1`, ws)
	unchanged("cash drawer movements after the trial ended", 1, `SELECT count(*) FROM cash_drawer_movements WHERE workspace_id = $1`, ws)

	// Payroll: each saves a pay run for a different past week.
	monday := today.UTC().AddDate(0, 0, -((int(today.UTC().Weekday()) + 6) % 7))
	payRuns := `SELECT count(*) FROM payroll_runs WHERE workspace_id = $1`
	runsBefore := count(payRuns, ws)
	saved("owner", ownerB, "/payroll", url.Values{"start": {monday.AddDate(0, 0, -21).Format(time.DateOnly)}, "weeks": {"1"}}, "->/payroll?id=")
	saved("admin", adminB, "/payroll", url.Values{"start": {monday.AddDate(0, 0, -28).Format(time.DateOnly)}, "weeks": {"1"}}, "->/payroll?id=")
	unchanged("pay runs after the trial ended", runsBefore+2, payRuns, ws)

	// Members still can't touch money on Free.
	check("ended trial member", memberB, http.MethodPost, "/ledger", url.Values{"kind": {"expense"}, "category": {"Rent"}, "amount": {"9"}}, forbidden)
	check("ended trial member", memberB, http.MethodPost, "/cash-drawer", url.Values{"action": {"open"}}, forbidden)
	unchanged("ledger after ended-trial member attempts", 1, ledgerRows, ws)
	// Billing stays reachable so the owner can subscribe, and the owner
	// can still delete the business (here with the wrong name, so it stays).
	check("ended trial owner", ownerB, http.MethodPost, "/billing/portal", nil, "->/billing")
	check("ended trial owner", ownerB, http.MethodPost, "/data/delete", url.Values{"confirm": {"not the name"}}, "422")
	unchanged("business after the trial ended", 1, `SELECT count(*) FROM workspaces WHERE id = $1`, ws)
}
