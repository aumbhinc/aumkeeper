package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
)

func TestNewOwnerFirstCashSale(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_first_cash_sale")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	mailer := &captureMailer{}
	renderer := render.NewRenderer(loadTemplates(t), false)
	newApp := func() http.Handler {
		return secureHandler(buildRoutesWithMailer(renderer, pool, mailer), false)
	}
	app := newApp()
	browser := func(h http.Handler, addr, method, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, strings.NewReader(form.Encode()))
		req.RemoteAddr = addr
		if path == "/addorder/tax" {
			req.Header.Set("Accept", "application/json")
		}
		if method == http.MethodPost {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	get := func(path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		return browser(app, "192.0.2.1:1234", http.MethodGet, path, nil, cookie)
	}
	post := func(path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
		return browser(app, "192.0.2.1:1234", http.MethodPost, path, form, cookie)
	}
	redirect := func(step string, rec *httptest.ResponseRecorder, want string) string {
		t.Helper()
		path := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(path, want) {
			t.Fatalf("%s: status %d, redirect %q, want 303 to %q", step, rec.Code, path, want)
		}
		return path
	}
	redirectParam := func(path, name string) string {
		t.Helper()
		target, err := url.Parse(path)
		if err != nil {
			t.Fatalf("parse redirect %q: %v", path, err)
		}
		value := target.Query().Get(name)
		if value == "" {
			t.Fatalf("redirect %q has no %s", path, name)
		}
		return value
	}
	page := func(step, path string, cookie *http.Cookie, want ...string) string {
		t.Helper()
		rec := get(path, cookie)
		body := rec.Body.String()
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", step, rec.Code)
		}
		for _, text := range want {
			if !strings.Contains(body, text) {
				t.Fatalf("%s: page missing %q", step, text)
			}
		}
		return body
	}
	latestLink := func(recipient, path string) *url.URL {
		t.Helper()
		if len(mailer.sent) == 0 {
			t.Fatal("no email captured")
		}
		m := mailer.sent[len(mailer.sent)-1]
		for _, word := range strings.Fields(m.Body) {
			if m.To == recipient && strings.HasPrefix(word, origin+path+"?token=") {
				u, err := url.Parse(word)
				if err != nil || u.Query().Get("token") == "" {
					t.Fatal("malformed verification or invitation URL")
				}
				return u
			}
		}
		t.Fatalf("expected %s link addressed to %s", path, recipient)
		return nil
	}
	session := func(rec *httptest.ResponseRecorder) *http.Cookie {
		for _, cookie := range rec.Result().Cookies() {
			if cookie.Name == handlers.SessionCookie {
				return cookie
			}
		}
		return nil
	}

	const email = "new-owner@example.test"
	started := time.Now()
	page("signed-out home", "/", nil, "/auth/start")
	check := redirect("request link", post("/auth/start", url.Values{"email": {email}}, nil), "/auth/check-email")
	page("check email", check, nil, email)
	link := latestLink(email, "/auth/verify")
	if rec := get(link.RequestURI(), nil); rec.Code != 200 || session(rec) != nil {
		t.Fatal("opening a verification link must show confirmation without creating a session")
	}

	// Concurrent confirmations use separate responses and no prior session.
	// Exactly one can consume the link and issue an authenticated cookie.
	verify := url.Values{"token": {link.Query().Get("token")}}
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- post("/auth/verify", verify, nil) }()
	}
	var owner *http.Cookie
	rejected := 0
	for range 2 {
		rec := <-results
		if rec.Code == http.StatusBadRequest && session(rec) == nil {
			rejected++
			continue
		}
		redirect("confirm email", rec, "/onboarding")
		owner = session(rec)
	}
	if rejected != 1 || owner == nil || !owner.Secure || !owner.HttpOnly || owner.SameSite != http.SameSiteLaxMode {
		t.Fatal("expected one rejected replay and one secure owner session")
	}
	var sessions int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM sessions").Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("confirmed link created %d sessions, want 1 (error %v)", sessions, err)
	}

	page("workspace setup", "/onboarding", owner, "Set up your workspace")
	setup := url.Values{"fullName": {"Jane Owner"}, "businessName": {"First Sale Shop"}, "state": {"Texas"}}
	setupStep := redirect("create workspace", post("/onboarding", setup, owner), handlers.BusinessSetupPath)
	page("business setup", setupStep, owner, "First Sale Shop", "Where and when are you open?", `href="/dashboard?welcome=1"`)
	page("owner dashboard", "/dashboard?welcome=1", owner, "First Sale Shop")
	page("empty sale", "/addorder", owner, `href="/addproduct?next=order"`)
	page("product form from sale", "/addproduct?next=order", owner, "Product name", `class="record-form product-form"`, `action="/addproduct?next=order"`, "Save and return to sale")
	invalidProduct := post("/addproduct?next=order", url.Values{"name": {"Breakfast Tea"}}, owner)
	if invalidProduct.Code != http.StatusUnprocessableEntity {
		t.Fatalf("sale product form without price and stock: got status %d", invalidProduct.Code)
	}
	invalidPage := invalidProduct.Body.String()
	for _, want := range []string{
		"Enter at least 1 in stock", "Enter the selling price", `value="Breakfast Tea"`,
		`action="/addproduct?next=order"`, `aria-invalid="true" aria-describedby="price-error"`,
		`aria-invalid="true" aria-describedby="stockQuantity-error"`, `class="error-msg form-error" role="alert" tabindex="-1"`,
	} {
		if !strings.Contains(invalidPage, want) {
			t.Fatalf("sale product validation page missing %q", want)
		}
	}
	invalidDetails := post("/addproduct?next=order", url.Values{
		"name": {"Breakfast Tea"}, "sku": {"BREAKFAST TEA"}, "price": {"10.00"}, "cost": {"-1"}, "stockQuantity": {"5"},
	}, owner)
	if invalidDetails.Code != http.StatusUnprocessableEntity {
		t.Fatalf("sale product form with invalid SKU and cost: got status %d", invalidDetails.Code)
	}
	for _, want := range []string{
		`value="BREAKFAST TEA"`, `value="-1"`, `aria-invalid="true" aria-describedby="sku-error"`,
		`aria-invalid="true" aria-describedby="cost-error"`, "contain spaces.", "Enter a cost of zero or more.",
	} {
		if !strings.Contains(invalidDetails.Body.String(), want) {
			t.Fatalf("sale product validation page missing %q", want)
		}
	}
	product := url.Values{"name": {"Breakfast Tea"}, "sku": {"START-TEA"}, "price": {"10.00"}, "cost": {"4.00"}, "stockQuantity": {"5"}}
	salePath := redirect("add product and return to sale", post("/addproduct?next=order", product, owner), "/addorder?product=")
	page("product list", "/products", owner, "Breakfast Tea", "START-TEA")
	invalidTax := post("/addorder/tax", url.Values{"rate": {"31"}}, owner)
	if invalidTax.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid tax rate: got %d", invalidTax.Code)
	}
	if rec := post("/addorder/tax", url.Values{"rate": {"8.25"}}, owner); rec.Code != http.StatusOK {
		t.Fatalf("set sales tax: got %d", rec.Code)
	}
	pos := page("new sale", salePath, owner, "Breakfast Tea", "Walk-in customer", "Product saved.", "data-just-added")
	tile := regexp.MustCompile(`class="tile" data-id="([0-9]+)" data-just-added="true" data-name="Breakfast Tea"`).FindStringSubmatch(pos)
	submissionToken := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`)
	saleToken := submissionToken.FindStringSubmatch(pos)
	if len(tile) != 2 || len(saleToken) != 2 {
		t.Fatal("sale page did not provide the product ID and submission token")
	}
	sale := url.Values{
		"token": {saleToken[1]}, "customer": {"walkin"}, "action": {"charge"},
		"product": {tile[1]}, "quantity": {"1"}, "payMethod": {"cash"},
		"payAmount": {"10.83"}, "tendered": {"11.00"},
	}
	receipt := redirect("complete cash sale", post("/addorder", sale, owner), "/orders/")
	page("receipt", receipt, owner, "Sale complete", "Breakfast Tea", "$10.83", "$0.17",
		"Your first sale is recorded", "It counts in today's sales", `href="/dashboard"`)
	t.Logf("first-sale route verification took %s with captured email and no human entry", time.Since(started).Round(time.Millisecond))
	if repeated := redirect("repeat sale", post("/addorder", sale, owner), receipt); repeated != receipt+"?again=1" {
		t.Fatalf("repeat sale did not return the original receipt: %q", repeated)
	}
	page("remaining stock", "/products/"+tile[1], owner, `<small>On hand</small><b class="num">4</b>`)
	page("sale on dashboard", "/dashboard", owner, "Sales today", "$10.00", "$10.83", "$6.00")

	const staffEmail = "first-member@example.test"
	redirect("invite staff", post("/team/invite", url.Values{"email": {staffEmail}, "role": {"member"}}, owner), "/team?msg=sent")
	invite := latestLink(staffEmail, "/invite")
	page("invitation confirmation", invite.RequestURI(), nil, "First Sale Shop", staffEmail)
	accepted := post("/invite", url.Values{"token": {invite.Query().Get("token")}}, nil)
	redirect("join workspace", accepted, "/myday?msg=joined")
	member := session(accepted)
	if member == nil {
		t.Fatal("accepting invitation did not start a member session")
	}
	page("member dashboard", "/dashboard", member, "First Sale Shop")
	page("owner team roster", "/team", owner, staffEmail)

	// Expire a fresh link through the database clock, then recover by
	// requesting another link for the same recipient.
	const recoveryEmail = "recovery@example.test"
	redirect("request recovery link", post("/auth/start", url.Values{"email": {recoveryEmail}}, nil), "/auth/check-email")
	expired := latestLink(recoveryEmail, "/auth/verify")
	if _, err := pool.Exec(ctx, `
		UPDATE login_tokens SET expires_at = NOW() - interval '1 minute', created_at = NOW() - interval '30 minutes'
		WHERE user_id = (SELECT id FROM users WHERE email = $1)`, recoveryEmail); err != nil {
		t.Fatal(err)
	}
	if rec := post("/auth/verify", url.Values{"token": {expired.Query().Get("token")}}, nil); rec.Code != http.StatusBadRequest || session(rec) != nil {
		t.Fatal("expired link issued a session or did not show a recoverable error")
	}
	redirect("replace expired link", post("/auth/start", url.Values{"email": {recoveryEmail}}, nil), "/auth/check-email")
	replaced := latestLink(recoveryEmail, "/auth/verify")
	recovered := post("/auth/verify", url.Values{"token": {replaced.Query().Get("token")}}, nil)
	redirect("sign in after replacement", recovered, "/onboarding")
	otherOwner := session(recovered)
	if otherOwner == nil {
		t.Fatal("replacement link did not restore access")
	}
	otherSetup := url.Values{"fullName": {"Other Owner"}, "businessName": {"Second Shop"}}
	redirect("create second workspace", post("/onboarding", otherSetup, otherOwner), handlers.BusinessSetupPath)
	if rec := get(receipt, otherOwner); rec.Code != http.StatusNotFound {
		t.Fatalf("other workspace receipt: got %d, want 404", rec.Code)
	}
	if body := get("/products", otherOwner).Body.String(); strings.Contains(body, "START-TEA") {
		t.Fatal("the first workspace's product appeared in the second workspace")
	}

	// The same owner can also place an order for a customer, fulfill it, and
	// collect an invoice in two payments. The second owner stays signed in.
	customer := url.Values{"firstName": {"Release"}, "lastName": {"Buyer"}, "email": {"release-buyer@example.test"}}
	orderForm := redirect("add invoiced customer", post("/addcustomer?next=order", customer, owner), "/addorder?customer=")
	orderToken := submissionToken.FindStringSubmatch(page("invoiced order form", orderForm, owner, "Release Buyer"))
	if len(orderToken) != 2 {
		t.Fatal("order form did not provide a submission token")
	}
	order := url.Values{
		"token": {orderToken[1]}, "customer": {redirectParam(orderForm, "customer")},
		"action": {"save"}, "product": {tile[1]}, "quantity": {"2"},
	}
	placed := redirect("place order", post("/addorder", order, owner), "/orders?id=")
	orderID := redirectParam(placed, "id")
	fulfilled := redirect("fulfill order", post("/orders/"+orderID+"/status", url.Values{"status": {"fulfilled"}}, owner), "/orders?id="+orderID+"&done=fulfilled")
	page("stock after fulfillment", "/products/"+tile[1], owner, `<small>On hand</small><b class="num">2</b>`)

	// Fulfilling the order issued its invoice (#1662): the page says where
	// the sale is, and Create invoice adds no second one.
	var invoiceID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM invoices WHERE order_id = $1::int`, orderID).Scan(&invoiceID); err != nil {
		t.Fatalf("fulfilling issued no invoice: %v", err)
	}
	page("fulfilled order", fulfilled, owner, "was marked fulfilled. Its sale is on INV-")
	redirect("invoice again", post("/invoices", url.Values{"order": {orderID}}, owner), "/orders?id="+orderID)
	var invoices int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM invoices WHERE order_id = $1::int`, orderID).Scan(&invoices); err != nil || invoices != 1 {
		t.Fatalf("invoices for the order: %d, %v; want 1", invoices, err)
	}
	invoice := "/invoices?id=" + invoiceID
	page("issued invoice", invoice, owner, "Release Buyer", "$21.65")
	pdfPath := "/invoices/" + invoiceID + ".pdf"
	pdf := get(pdfPath, owner)
	if pdf.Code != http.StatusOK || pdf.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(pdf.Body.String(), "%PDF-") {
		t.Fatalf("invoice PDF: got status %d with content type %q", pdf.Code, pdf.Header().Get("Content-Type"))
	}
	if rec := get(pdfPath, otherOwner); rec.Code != http.StatusNotFound {
		t.Fatalf("second workspace invoice PDF: got %d, want 404", rec.Code)
	}
	payments := "/invoices/" + invoiceID + "/payments"
	partial := url.Values{"amount": {"8.00"}, "method": {"cash"}, "requestKey": {"first-sale-partial-01"}}
	if rec := post(payments, partial, otherOwner); rec.Code != http.StatusNotFound {
		t.Fatalf("second workspace invoice payment: got %d, want 404", rec.Code)
	}
	paidRedirect := "/invoices?id=" + invoiceID + "&done=payment"
	redirect("record partial payment", post(payments, partial, owner), paidRedirect)
	page("invoice balance", paidRedirect, owner, "Payment recorded. $13.65 still due")
	final := url.Values{"amount": {"13.65"}, "method": {"cash"}, "requestKey": {"first-sale-final-0001"}}
	redirect("record final payment", post(payments, final, owner), paidRedirect)
	page("settled invoice", paidRedirect, owner, "is paid in full.")

	reportRange := url.Values{
		"from": {started.AddDate(0, 0, -1).Format(time.DateOnly)},
		"to":   {time.Now().AddDate(0, 0, 1).Format(time.DateOnly)},
	}
	reportPath := "/executive?" + reportRange.Encode()
	page("owner reconciliation", reportPath, owner,
		`Net sales</div><div class="value">$30.00`,
		`Net collections</div><div class="value">$32.48`,
		`Gross profit</div><div class="value">$18.00`,
		`Outstanding today</div><div class="value">$0.00`)
	page("second workspace reporting", reportPath, otherOwner,
		`Net sales</div><div class="value">$0.00`,
		`Net collections</div><div class="value">$0.00`)

	// A product saved without a cost still sells (issue 401): the receipt
	// reports what was collected, links the stock record, and stock drops.
	// An order saved without payment never claims it was collected.
	noCost := url.Values{"name": {"Loose Leaf Sample"}, "sku": {"NO-COST"}, "price": {"5.00"}, "cost": {""}, "stockQuantity": {"3"}}
	noCostSale := redirect("add product without a cost", post("/addproduct?next=order", noCost, owner), "/addorder?product=")
	noCostPOS := page("sale with a product without a cost", noCostSale, owner, "Loose Leaf Sample")
	noCostTile := regexp.MustCompile(`class="tile" data-id="([0-9]+)" data-just-added="true" data-name="Loose Leaf Sample"`).FindStringSubmatch(noCostPOS)
	noCostToken := submissionToken.FindStringSubmatch(noCostPOS)
	if len(noCostTile) != 2 || len(noCostToken) != 2 {
		t.Fatal("sale page did not provide the no-cost product ID and submission token")
	}
	noCostReceipt := redirect("sell a product without a cost", post("/addorder", url.Values{
		"token": {noCostToken[1]}, "customer": {"walkin"}, "action": {"charge"},
		"product": {noCostTile[1]}, "quantity": {"1"}, "payMethod": {"cash"},
		"payAmount": {"5.41"}, "tendered": {"5.41"},
	}, owner), "/orders/")
	noCostBody := page("receipt without a product cost", noCostReceipt, owner, "Sale complete", "Loose Leaf Sample", "$5.41",
		`href="/products/`+noCostTile[1]+`#stock"`, `href="/addorder"`)
	if strings.Contains(noCostBody, "Your first sale is recorded") {
		t.Fatal("a later sale's receipt repeated the first-sale note")
	}
	if strings.Contains(noCostBody, "still due") || strings.Contains(noCostBody, "not paid") {
		t.Fatal("a fully paid sale of a product without a cost was shown as owing money")
	}
	page("stock after selling a product without a cost", "/products/"+noCostTile[1], owner, `<small>On hand</small><b class="num">2</b>`)

	unpaidToken := submissionToken.FindStringSubmatch(page("order to leave unpaid", "/addorder?customer="+redirectParam(orderForm, "customer"), owner, "Release Buyer"))
	if len(unpaidToken) != 2 {
		t.Fatal("order form did not provide a submission token for the unpaid order")
	}
	unpaid := redirect("save an unpaid order", post("/addorder", url.Values{
		"token": {unpaidToken[1]}, "customer": {redirectParam(orderForm, "customer")},
		"action": {"save"}, "product": {noCostTile[1]}, "quantity": {"1"},
	}, owner), "/orders?id=")
	unpaidBody := page("receipt for an unpaid order", "/orders/"+redirectParam(unpaid, "id")+"/receipt", owner, "placed, not paid")
	if strings.Contains(unpaidBody, "Sale complete") {
		t.Fatal("an unpaid order's receipt claimed the sale was complete")
	}

	// The sign-in IP limit uses a shared store and survives a rebuilt router.
	for n := range 5 {
		form := url.Values{"email": {fmt.Sprintf("rate-%d@example.test", n)}}
		redirect("sign-in request within limit", browser(app, "192.0.2.2:1234", http.MethodPost, "/auth/start", form, nil), "/auth/check-email")
	}
	mailCount := len(mailer.sent)
	limited := browser(newApp(), "192.0.2.2:8765", http.MethodPost, "/auth/start", url.Values{"email": {"rate-extra@example.test"}}, nil)
	redirect("shared IP rate limit", limited, "/?err=busy")
	if len(mailer.sent) != mailCount {
		t.Fatal("rate-limited request sent an email")
	}
}
