package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func (d *delegEnv) review(acct domain.Account, method, path string, form url.Values) *httptest.ResponseRecorder {
	h := NewOwnerActivationHandler(d.pool)
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req = req.WithContext(WithAccount(req.Context(), acct))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestOwnerReviewPricesAndActivation(t *testing.T) {
	d := newDelegEnv(t)
	var other int
	d.pool.QueryRow(d.ctx, `SELECT product_id FROM prospect_menu_items WHERE workspace_id=$1 AND product_id<>$2 ORDER BY product_id LIMIT 1`, d.ws, d.item).Scan(&other)

	// Reference prices never became selling prices.
	var priced int
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1 AND (price<>0 OR online_price IS NOT NULL OR online_published)`, d.ws).Scan(&priced)
	if priced != 0 {
		t.Fatalf("%d items priced or published by the claim", priced)
	}
	if w := d.review(d.owner, "GET", "/review-business", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "reference $") {
		t.Fatalf("review page: %d", w.Code)
	} else if !strings.Contains(w.Body.String(), "Your price in dollars") {
		t.Error("the US page no longer asks for dollars")
	}
	// The same page in a business that uses rupees (#1335).
	rupees, npr := d.owner, *d.owner.Workspace
	npr.Currency = "NPR"
	rupees.Workspace = &npr
	if body := d.review(rupees, "GET", "/review-business", nil).Body.String(); !strings.Contains(body, "reference Rs ") ||
		!strings.Contains(body, "Your price in NPR") || strings.Contains(body, "$") || strings.Contains(body, "dollars") {
		t.Errorf("review page in rupees: %s", body)
	}

	// Only the owner, with the confirm box, and only with a price set.
	for _, role := range []string{domain.RoleMember, domain.RoleAdmin} {
		acct := d.owner
		acct.Role = role
		for _, c := range [][2]string{{"GET", "/review-business"}, {"POST", "/review-business/prices"}, {"POST", "/review-business/activate"}} {
			if w := d.review(acct, c[0], c[1], url.Values{"confirm": {"yes"}}); w.Code != http.StatusNotFound {
				t.Errorf("%s %s %s: %d, want 404", role, c[0], c[1], w.Code)
			}
		}
	}
	if w := d.review(d.owner, "POST", "/review-business/activate", url.Values{}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Tick the box to confirm") || !strings.Contains(w.Body.String(), `action="/review-business/activate"`) {
		t.Fatalf("activate without confirm: %d %s", w.Code, w.Body.String())
	}
	if w := d.review(d.owner, "POST", "/review-business/activate", url.Values{"confirm": {"yes"}}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Type a price for at least one item") {
		t.Fatalf("activate with no prices: %d, want 409 on the page: %s", w.Code, w.Body.String())
	}
	// One bad price: every typed price comes back, that one is marked, and
	// nothing is saved (#1363).
	for _, wrong := range []string{"abc", "12,50", "12.505", "0", "9999999"} {
		w := d.review(d.owner, "POST", "/review-business/prices", url.Values{fmt.Sprintf("price-%d", d.item): {wrong}, fmt.Sprintf("price-%d", other): {"7.25"}})
		body := w.Body.String()
		if w.Code != http.StatusBadRequest || !strings.Contains(body, `value="`+wrong+`"`) || !strings.Contains(body, `value="7.25"`) ||
			strings.Count(body, `aria-invalid="true"`) != 1 || !strings.Contains(body, fmt.Sprintf(`id="price-%d-error"`, d.item)) || !strings.Contains(body, "aren&#39;t saved yet") {
			t.Fatalf("bad price %q: %d %s", wrong, w.Code, body)
		}
	}
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1 AND price<>0`, d.ws).Scan(&priced)
	if priced != 0 {
		t.Fatalf("a refused form saved %d prices", priced)
	}
	// Success codes read as sentences; any other code shows nothing.
	if body := d.review(d.owner, "GET", "/review-business?msg=prices-saved", nil).Body.String(); !strings.Contains(body, "Your prices are saved.") || strings.Contains(body, "prices-saved") {
		t.Error("the saved message should be a plain sentence")
	}
	if body := d.review(d.owner, "GET", "/review-business?msg=call-this-number", nil).Body.String(); strings.Contains(body, "call-this-number") {
		t.Error("the page printed text from its address")
	}
	// The admin (even with delegation) has no way in.
	d.grant(t, "info", "catalog")
	adminAcct := domain.Account{User: domain.User{ID: 1, Email: prospectAdmin}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
	for _, c := range [][2]string{{"GET", "/review-business"}, {"POST", "/review-business/prices"}, {"POST", "/review-business/activate"}} {
		if w := d.review(adminAcct, c[0], c[1], url.Values{"confirm": {"yes"}, fmt.Sprintf("price-%d", d.item): {"5"}}); w.Code != http.StatusNotFound {
			t.Errorf("admin %s %s: %d, want 404", c[0], c[1], w.Code)
		}
	}

	// Owner prices one item; the other stays unpriced.
	if w := d.review(d.owner, "POST", "/review-business/prices", url.Values{fmt.Sprintf("price-%d", d.item): {"9.99"}, fmt.Sprintf("price-%d", other): {""}}); w.Code != http.StatusSeeOther {
		t.Fatalf("save prices: %d %s", w.Code, w.Body.String())
	}
	var price, online float64
	d.pool.QueryRow(d.ctx, `SELECT price::float8, online_price::float8 FROM products WHERE id=$1`, d.item).Scan(&price, &online)
	var otherPrice float64
	d.pool.QueryRow(d.ctx, `SELECT price::float8 FROM products WHERE id=$1`, other).Scan(&otherPrice)
	if price != 9.99 || online != 9.99 || otherPrice != 0 {
		t.Fatalf("price=%v online=%v other=%v", price, online, otherPrice)
	}
	// A foreign product id is ignored.
	var foreign int
	d.pool.QueryRow(d.ctx, `SELECT id FROM products WHERE workspace_id<>$1 ORDER BY id LIMIT 1`, d.ws).Scan(&foreign)
	if foreign != 0 {
		// Other tests leave products behind, some already priced at 1, so
		// compare with the price before.
		const read = `SELECT price::text FROM products WHERE id=$1`
		var before, after string
		if err := d.pool.QueryRow(d.ctx, read, foreign).Scan(&before); err != nil {
			t.Fatal(err)
		}
		d.review(d.owner, "POST", "/review-business/prices", url.Values{fmt.Sprintf("price-%d", foreign): {"73.19"}})
		if err := d.pool.QueryRow(d.ctx, read, foreign).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != before {
			t.Fatalf("owner priced another business's product: %s, was %s", after, before)
		}
	}

	// Without a pickup address, the page says so and links to it (#1363).
	var address string
	if err := d.pool.QueryRow(d.ctx, `SELECT pickup_address FROM storefronts WHERE workspace_id=$1`, d.ws).Scan(&address); err != nil {
		t.Fatal(err)
	}
	if _, err := d.pool.Exec(d.ctx, `UPDATE storefronts SET pickup_address='' WHERE workspace_id=$1`, d.ws); err != nil {
		t.Fatal(err)
	}
	if w := d.review(d.owner, "POST", "/review-business/activate", url.Values{"confirm": {"yes"}}); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `href="/online-store#store-details"`) {
		t.Fatalf("activate without a pickup address: %d %s", w.Code, w.Body.String())
	}
	if _, err := d.pool.Exec(d.ctx, `UPDATE storefronts SET pickup_address=$2 WHERE workspace_id=$1`, d.ws, address); err != nil {
		t.Fatal(err)
	}

	// Activation publishes only the priced item and turns the store on.
	if w := d.review(d.owner, "POST", "/review-business/activate", url.Values{"confirm": {"yes"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("activate: %d %s", w.Code, w.Body.String())
	}
	var published, enabled int
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM products WHERE workspace_id=$1 AND online_published`, d.ws).Scan(&published)
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM storefronts WHERE workspace_id=$1 AND enabled`, d.ws).Scan(&enabled)
	var live bool
	d.pool.QueryRow(d.ctx, `SELECT online_published FROM products WHERE id=$1`, d.item).Scan(&live)
	if published != 1 || !live || enabled != 1 {
		t.Fatalf("published=%d live=%v enabled=%d", published, live, enabled)
	}
	var audited int
	d.pool.QueryRow(d.ctx, `SELECT count(*) FROM prospect_audit WHERE id > $3 AND workspace_id=$1 AND admin_email=$2 AND action='activated' AND detail->>'published'='1'`, d.ws, strings.ToLower(d.owner.User.Email), d.auditStart).Scan(&audited)
	if audited != 1 {
		t.Fatalf("activation audit rows = %d", audited)
	}

	// The public store serves only the priced item.
	var slug, itemName, otherName string
	d.pool.QueryRow(d.ctx, `SELECT slug FROM storefronts WHERE workspace_id=$1`, d.ws).Scan(&slug)
	d.pool.QueryRow(d.ctx, `SELECT name FROM products WHERE id=$1`, d.item).Scan(&itemName)
	d.pool.QueryRow(d.ctx, `SELECT name FROM products WHERE id=$1`, other).Scan(&otherName)
	shop := http.NewServeMux()
	shop.Handle("GET /shop/{slug}", NewPublicStorefrontHandler(d.pool, true))
	rr := httptest.NewRecorder()
	shop.ServeHTTP(rr, httptest.NewRequest("GET", "/shop/"+slug, nil))
	body := rr.Body.String()
	if rr.Code != http.StatusOK || !strings.Contains(body, htmlEscape(itemName)) || (otherName != itemName && strings.Contains(body, htmlEscape(otherName))) {
		t.Fatalf("public store: %d, has priced=%v has unpriced=%v", rr.Code, strings.Contains(body, htmlEscape(itemName)), strings.Contains(body, htmlEscape(otherName)))
	}

	// Under delegation, staff cannot remove a live item, but can remove an unpublished one.
	if code := d.admin("POST", fmt.Sprintf("/items/%d/remove", d.item)); code != http.StatusNotFound {
		t.Errorf("delegated remove of live item: %d, want 404", code)
	}
	if code := d.admin("POST", fmt.Sprintf("/items/%d/remove", other)); code != http.StatusSeeOther {
		t.Errorf("delegated remove of unpublished item: %d, want 303", code)
	}
	var status string
	d.pool.QueryRow(d.ctx, `SELECT status FROM products WHERE id=$1`, d.item).Scan(&status)
	if status != "active" {
		t.Fatalf("live item status = %q", status)
	}

	// Another tenant is unaffected and cannot use the page.
	accounts := repository.NewAccountRepository(repository.New(d.pool))
	u, err := accounts.UpsertUser(d.ctx, uniqueEmail("tenant"))
	if err != nil {
		t.Fatal(err)
	}
	ow, err := accounts.CreateWorkspace(d.ctx, u.ID, "T", domain.Workspace{Name: "Tenant"})
	if err != nil {
		t.Fatal(err)
	}
	ta := domain.Account{User: u, Workspace: &ow, Role: domain.RoleOwner}
	for _, c := range [][2]string{{"GET", "/review-business"}, {"POST", "/review-business/activate"}} {
		if w := d.review(ta, c[0], c[1], url.Values{"confirm": {"yes"}}); w.Code != http.StatusNotFound {
			t.Errorf("other tenant %s %s: %d, want 404", c[0], c[1], w.Code)
		}
	}
	if repository.ReviewNeeded(d.ctx, d.pool, ow.ID) {
		t.Error("review banner for a business that was never claimed")
	}
	if repository.ReviewNeeded(d.ctx, d.pool, d.ws) {
		t.Error("review banner after the store is on")
	}
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "'", "&#39;", `"`, "&#34;").Replace(s)
}
