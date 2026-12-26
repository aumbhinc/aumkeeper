package main

// #1536: products with their own tax, from the settings page to the sale,
// the store, the documents and the report.

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

const categoriesPath = "/settings/business/tax-categories"

// categoryNow is a category's id, and how the page would send it back.
func categoryNow(t *testing.T, repos *repository.Repositories, ws int, name string) domain.TaxCategory {
	t.Helper()
	list, err := repository.NewFinanceRepository(repos).TaxCategories(context.Background(), ws)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(c domain.TaxCategory) bool { return c.Name == name })
	if i < 0 {
		t.Fatalf("no category %q", name)
	}
	return list[i]
}

func TestTaxCategoriesFromSettingsToReport(t *testing.T) {
	ctx := context.Background()
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	b, acct, pool := currencyOwner(t, ctx, "e2e_tax_categories", "NP", "NPR")
	mails := &sentMail{}
	b.app = secureHandler(buildRoutesWithMailer(nprRenderer(t), pool, mails), false)
	ws, repos := acct.Workspace.ID, repository.New(pool)
	has := func(what, page string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: missing %q", what, w)
			}
		}
	}
	lacks := func(what, page string, not ...string) {
		t.Helper()
		for _, w := range not {
			if strings.Contains(page, w) {
				t.Errorf("%s: should not say %q", what, w)
			}
		}
	}
	saveSettings(b, "rate", "13", "inclusive", "0")
	products := services.NewProductService(repository.NewProductRepository(repos))
	var ids []int
	for _, p := range []domain.Product{{SKU: "SHAWL", Name: "Shawl", Price: 100}, {SKU: "BOOK", Name: "Book", Price: 200}, {SKU: "RICE", Name: "Rice", Price: 50}} {
		p.WorkspaceID, p.StockQuantity = ws, 500
		made, err := products.CreateProduct(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, made.ID)
	}
	shawl, book, rice := ids[0], ids[1], ids[2]

	// Nothing about categories until there is one.
	lacks("product", b.page("/products/"+strconv.Itoa(book)), `name="taxCategory"`)
	lacks("add product", b.page("/addproduct"), `name="taxCategory"`)
	lacks("report", b.page("/executive"), "/executive/tax")
	lacks("New sale", b.page("/addorder"), "&#34;x&#34;:")

	add := func(name, kind, rate string) *httptest.ResponseRecorder {
		return b.do(http.MethodPost, categoriesPath, url.Values{"step": {"save"}, "name": {name}, "kind": {kind}, "rate": {rate}})
	}
	for _, bad := range [][3]string{{"", "taxable", "5"}, {"R", "", ""}, {"R", "taxable", ""}, {"R", "taxable", "0"}, {"R", "taxable", "31"}, {"R", "levy", "5"}} {
		if rec := add(bad[0], bad[1], bad[2]); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Nothing was saved") {
			t.Errorf("%v: %d", bad, rec.Code)
		}
	}
	for _, ok := range [][3]string{{"Reduced", "taxable", "5"}, {"Zero-rated", "zero_rated", ""}, {"Exempt", "exempt", "9"}} {
		if rec := add(ok[0], ok[1], ok[2]); rec.Code != http.StatusSeeOther {
			t.Fatalf("%v: %d %s", ok, rec.Code, rec.Body)
		}
	}
	if rec := add("reduced", "taxable", "6"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "already have a category") {
		t.Errorf("a second Reduced: %d", rec.Code)
	}
	reduced, exempt := categoryNow(t, repos, ws, "Reduced"), categoryNow(t, repos, ws, "Exempt")
	if exempt.Rate != 0 {
		t.Errorf("an exempt category has a rate: %+v", exempt)
	}

	// Choose one on the product page, as the page's form sends it.
	give := func(id, category int) {
		t.Helper()
		page := b.page("/products/" + strconv.Itoa(id))
		has("product", page, `name="taxCategory"`, "Standard rate (13%)", ">Exempt</option>")
		p, err := products.GetProduct(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		b.expect(http.MethodPost, "/products/"+strconv.Itoa(id), url.Values{"version": {p.UpdatedAt.UTC().Format(time.RFC3339Nano)},
			"name": {p.Name}, "sku": {p.SKU}, "unit": {"each"}, "status": {"active"}, "price": {fmt.Sprint(p.Price)}, "cost": {"0"}, "reorderLevel": {"0"},
			"taxCategory": {strconv.Itoa(category)}}, "/products/"+strconv.Itoa(id), "msg", "saved")
	}
	give(book, reduced.ID)
	give(rice, exempt.ID)
	has("product history", b.page("/products/"+strconv.Itoa(book)), "Tax standard rate → “Reduced” (5%)")
	if rec := b.do(http.MethodPost, "/addproduct", url.Values{"name": {"Flour"}, "sku": {"FLOUR"}, "unit": {"each"}, "price": {"10"}, "stockQuantity": {"5"}, "status": {"active"},
		"taxCategory": {strconv.Itoa(exempt.ID)}}); rec.Code != http.StatusSeeOther || categoryNow(t, repos, ws, "Exempt").Products != 2 {
		t.Errorf("adding an exempt product: %d", rec.Code)
	}
	if rec := b.do(http.MethodPost, "/addproduct", url.Values{"name": {"Salt"}, "unit": {"each"}, "price": {"10"}, "status": {"active"}, "taxCategory": {"999999"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a category that isn't ours: %d", rec.Code)
	}
	has("New sale", b.page("/addorder"), html.EscapeString(`"x":{"k":"taxable","r":5000}`), html.EscapeString(`"x":{"k":"exempt","r":0}`))

	// A mixed counter sale: 100 at 13%, 200 at 5%, 50 exempt: 13 + 10.
	sell := func(paid string) *httptest.ResponseRecorder {
		token := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(b.page("/addorder"))[1]
		return b.do(http.MethodPost, "/addorder", url.Values{"token": {token}, "customer": {"walkin"}, "action": {"charge"},
			"product": {strconv.Itoa(shawl), strconv.Itoa(book), strconv.Itoa(rice)}, "quantity": {"1", "1", "1"}, "lineDiscount": {"", "", ""}, "pack": {"0", "0", "0"},
			"payMethod": {"cash"}, "payAmount": {paid}, "tendered": {paid}})
	}
	rec := sell("373.00")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("mixed sale: %d %s", rec.Code, regexp.MustCompile(`(?s)role="alert".{0,300}`).FindString(rec.Body.String()))
	}
	receiptURL := rec.Header().Get("Location")
	receipt := b.page(receiptURL)
	has("receipt", receipt, "VAT (13%) on Rs 100.00</span><span class=\"num\">Rs 13.00", "VAT (5%) on Rs 200.00</span><span class=\"num\">Rs 10.00",
		"Exempt</span><span class=\"num\">Rs 50.00", "Rs 373.00")
	for name, page := range map[string]string{"orders": b.page("/orders"), "invoices": b.page("/invoices")} {
		has(name, page, "VAT (13%) on Rs 100.00", "VAT (5%) on Rs 200.00", "Exempt")
	}
	invoices, err := repository.NewInvoiceRepository(repos).List(ctx, ws, 1)
	if err != nil {
		t.Fatal(err)
	}
	pdf := b.do(http.MethodGet, fmt.Sprintf("/invoices/%d.pdf", invoices[0].ID), nil)
	if pdf.Code != http.StatusOK || !bytes.HasPrefix(pdf.Body.Bytes(), []byte("%PDF")) {
		t.Errorf("invoice PDF: %d", pdf.Code)
	}
	if dir := os.Getenv("SCREENSHOT_DIR"); dir != "" {
		if err := os.WriteFile(dir+"/invoice-mixed.pdf", pdf.Body.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Aum prices the same basket the same way.
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	drafts := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos), Orders: orders, Products: products}
	draft, err := drafts.Save(ctx, ws, acct.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{
		{ProductID: rice, Name: "Rice", Quantity: 1}, {ProductID: book, Name: "Book", Quantity: 1}, {ProductID: shawl, Name: "Shawl", Quantity: 1}}})
	if err != nil || draft.Tax != 2300 || draft.Total != 37300 {
		t.Fatalf("draft: %+v %v", draft, err)
	}

	// The online store shows the tax by rate.
	for _, id := range ids {
		p, _ := products.GetProduct(ctx, ws, id)
		if err := repository.SaveOnlinePublishing(ctx, pool, ws, id, repository.OnlinePublishing{Published: true, PriceCents: domain.Cents(p.Price), Pickup: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "patan-shop", DisplayName: "Shop", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	shopper := &browser{t: t, app: b.app, cookies: map[string]string{}}
	fill := func() {
		shopper.do(http.MethodPost, "/shop/patan-shop/cart?replace=1", url.Values{"qty_" + strconv.Itoa(shawl): {"1"}, "qty_" + strconv.Itoa(book): {"1"}, "qty_" + strconv.Itoa(rice): {"1"}})
	}
	fill()
	checkout := shopper.page("/shop/patan-shop/cart/checkout")
	has("checkout", checkout, "<dt>VAT (13%) on Rs 100.00</dt><dd>Rs 13.00</dd>", "<dt>VAT (5%) on Rs 200.00</dt><dd>Rs 10.00</dd>", "<dt>Exempt</dt><dd>Rs 50.00</dd>", "Rs 373.00")
	submit := func(page string) *httptest.ResponseRecorder {
		t.Helper()
		m := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatal("no quote")
		}
		return shopper.do(http.MethodPost, "/shop/patan-shop/cart/checkout", url.Values{"quote": {html.UnescapeString(m[1])},
			"name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}})
	}

	// The owner changes the rate meanwhile. First they are shown what it
	// does and nothing is saved; then everything quoted before is refused.
	change := url.Values{"step": {"save"}, "id": {strconv.Itoa(reduced.ID)}, "was": {reduced.String()}, "name": {"Reduced"}, "kind": {"taxable"}, "rate": {"8"}}
	asked := b.do(http.MethodPost, categoriesPath, change).Body.String()
	has("asking", asked, "1 product in Reduced: 5% becomes 8%.", "customers will pay Rs 108.00 instead of Rs 105.00", "Your online store uses this too.", "Yes, change it")
	if categoryNow(t, repos, ws, "Reduced").Rate != 5 {
		t.Fatal("the rate changed before it was confirmed")
	}
	change.Set("step", "confirm")
	b.expect(http.MethodPost, categoriesPath, change, categoriesPath, "saved", "1")
	if rec := submit(checkout); rec.Code != http.StatusConflict {
		t.Errorf("checkout after the rate changed: %d", rec.Code)
	} else {
		has("refused checkout", rec.Body.String(), "changed since you opened checkout", "Your total was Rs 373.00", "Rs 379.00")
	}
	if _, err := drafts.Confirm(ctx, ws, draft.ID, services.Approval{Version: draft.Version, Quote: draft.Quote, By: acct.User}); err == nil || !strings.Contains(err.Error(), "379.00") {
		t.Errorf("a draft approved at the old rate: %v", err)
	}
	if rec := sell("373.00"); rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "The total is now Rs 379.00") {
		t.Errorf("a sale, parked or on an old page, paid at the old rate: %d", rec.Code)
	}
	has("receipt from before", b.page(receiptURL), "VAT (5%) on Rs 200.00")

	// From zero-rated to exempt the total stays, but the quote still goes.
	zero := categoryNow(t, repos, ws, "Zero-rated")
	page := shopper.page("/shop/patan-shop/cart/checkout")
	give(rice, zero.ID)
	if rec := submit(page); rec.Code != http.StatusConflict {
		t.Errorf("checkout after an exempt item became zero-rated: %d", rec.Code)
	}
	placed := submit(shopper.page("/shop/patan-shop/cart/checkout"))
	has("order placed", placed.Body.String(), "<dt>VAT (8%) on Rs 200.00</dt><dd>Rs 16.00</dd>", "<dt>Zero-rated</dt><dd>Rs 50.00</dd>", "Rs 379.00")
	for _, m := range *mails {
		has("email "+m.Subject, m.Body, "VAT: Rs 29.00\n")
	}

	// The report by rate, against the account.
	report := b.page("/executive/tax")
	has("tax report", report, "<td>13%</td><td>Rs 100.00</td><td>Rs 13.00</td>", "<td>5%</td><td>Rs 200.00</td><td>Rs 10.00</td>", "<td>Exempt</td><td>Rs 50.00</td><td>Rs 0.00</td>",
		"<td>Total</td><td>Rs 350.00</td><td>Rs 23.00</td>", "Sales tax payable (2130) changed by Rs 23.00, the same as the total above")
	lacks("tax report", report, "don&#39;t add up")
	has("executive", b.page("/executive"), "/executive/tax?from=")
	if rec := b.do(http.MethodGet, "/executive/tax?from=2026-02-01&to=2026-01-01", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("backwards dates: %d", rec.Code)
	}

	// The accountant's file splits each sale, and the parts add up.
	year := time.Now().Format("2006")
	r := csv.NewReader(strings.NewReader(b.do(http.MethodGet, "/executive/export.csv?kind=sales&from="+year+"-01-01&to="+year+"-12-31", nil).Body.String()))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Net at 13%", "Tax at 13%", "Net at 5%", "Tax at 5%", "Exempt sales", "Currency"}
	if h := rows[0]; !slices.Equal(h[len(h)-6:], want) {
		t.Fatalf("header %q", h)
	}
	if row := rows[1]; !slices.Equal(row[len(row)-6:], []string{"100.00", "13.00", "200.00", "10.00", "50.00", "NPR"}) || !slices.Contains(row, "Mixed") {
		t.Errorf("mixed sale row %q", row)
	}
	for _, row := range rows {
		if len(row) != len(rows[0]) {
			t.Errorf("row %q does not match the header", row)
		}
	}
	files := businessExport(t, b)
	has("tax_categories.csv", files["tax_categories.csv"], "Reduced,taxable,8.000", "Exempt,exempt,0.000")
	has("order_items.csv", files["order_items.csv"], "tax_category,tax_kind,tax_rate,net_cents,tax_cents", "Reduced,taxable,5.000,20000,1000")

	// History, the page for the accountant, and retiring.
	has("settings", b.page("/settings/business"), "Tax category: Reduced", "Reduced: 5% → Reduced: 8%", "none → Reduced: 5%")
	has("summary", b.page("/settings/business/summary"), "Tax category: Zero-rated")
	now := categoryNow(t, repos, ws, "Reduced")
	rec = b.do(http.MethodPost, categoriesPath, url.Values{"step": {"retire"}, "id": {strconv.Itoa(now.ID)}, "was": {now.String()}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "still used by 1 product") {
		t.Errorf("retiring one in use: %d", rec.Code)
	}
	give(book, 0)
	b.expect(http.MethodPost, categoriesPath, url.Values{"step": {"retire"}, "id": {strconv.Itoa(now.ID)}, "was": {now.String()}}, categoriesPath, "saved", "1")
	lacks("product", b.page("/products/"+strconv.Itoa(book)), "Reduced (")
	rec = b.do(http.MethodPost, categoriesPath, url.Values{"step": {"save"}, "id": {strconv.Itoa(now.ID)}, "was": {now.String()}, "name": {"Reduced"}, "kind": {"taxable"}, "rate": {"9"}})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Someone changed this category") {
		t.Errorf("a stale change: %d", rec.Code)
	}

	// A member sells but can't choose what is taxed.
	member := memberBrowser(t, b.app, pool, ws, domain.RoleMember)
	lacks("member's product page", member.page("/products/"+strconv.Itoa(book)), `name="taxCategory"`)
	p, _ := products.GetProduct(ctx, ws, book)
	member.do(http.MethodPost, "/products/"+strconv.Itoa(book), url.Values{"version": {p.UpdatedAt.UTC().Format(time.RFC3339Nano)}, "name": {"Book"}, "sku": {"BOOK"},
		"unit": {"each"}, "reorderLevel": {"0"}, "taxCategory": {strconv.Itoa(exempt.ID)}})
	if after, err := products.GetProduct(ctx, ws, book); err != nil || after.TaxCategoryID != 0 {
		t.Errorf("a member made a product exempt: %+v %v", after.Tax, err)
	}
	if rec := member.do(http.MethodPost, categoriesPath, url.Values{"step": {"save"}, "name": {"Mine"}, "kind": {"exempt"}}); rec.Code != http.StatusForbidden {
		t.Errorf("a member added a category: %d", rec.Code)
	}
}

// The New sale page works its totals out itself. Its own code, run in the
// page on random baskets, must agree with the server to the cent; then a
// mixed sale is rung up on it.
func TestNewSaleMixedRatesInBrowser(t *testing.T) {
	dbURL, chrome := needBrowser(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	t.Setenv("BASE_URL", base)
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_tax_mixed_browser")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "mixed@browser.test")
	ws, repos := owner.Workspace.ID, repository.New(pool)
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = 'NP', currency = 'NPR' WHERE id = $1`, ws); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("m", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	finance := repository.NewFinanceRepository(repos)
	products := services.NewProductService(repository.NewProductRepository(repos))
	var made []domain.Product
	for i, c := range []*domain.TaxCategory{nil, nil, {Name: "Reduced", Kind: domain.TaxTaxable, Rate: 5}, {Name: "Zero-rated", Kind: domain.TaxZeroRated}, {Name: "Exempt", Kind: domain.TaxExempt}, {Name: "Odd", Kind: domain.TaxTaxable, Rate: 7.375}} {
		p := domain.Product{WorkspaceID: ws, SKU: fmt.Sprint("P", i), Name: []string{"Shawl", "Tea", "Book", "Rice", "Bus pass", "Lamp"}[i],
			Price: []float64{1130, 3.33, 199.99, 0.07, 21.5, 48123.45}[i], StockQuantity: 100000}
		if c != nil {
			if err := finance.SaveTaxCategory(ctx, ws, owner.User.ID, "", *c); err != nil {
				t.Fatal(err)
			}
			p.TaxCategoryID = categoryNow(t, repos, ws, c.Name).ID
		}
		saved, err := products.CreateProduct(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if saved, err = products.GetProduct(ctx, ws, saved.ID); err != nil {
			t.Fatal(err)
		}
		made = append(made, saved)
	}
	r := nprRenderer(t)
	t.Chdir("../..")
	srv := httptest.NewUnstartedServer(secureHandler(buildRoutes(r, pool), true))
	srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	allocCtx, cancelAlloc := chromeAllocator(ctx, chrome)
	defer cancelAlloc()
	bctx, cancel := newChrome(t, allocCtx)
	defer cancel()
	bctx, cancelT := context.WithTimeout(bctx, 120*time.Second)
	defer cancelT()
	shot := func(name string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			dir := os.Getenv("SCREENSHOT_DIR")
			if dir == "" {
				return nil
			}
			var png []byte
			if err := chromedp.FullScreenshot(&png, 90).Do(ctx); err != nil {
				return err
			}
			return os.WriteFile(dir+"/"+name, png, 0o644)
		})
	}
	if err := chromedp.Run(bctx, network.SetCookie("aumkeeper_session", token).WithDomain("127.0.0.1").WithPath("/").WithHTTPOnly(true)); err != nil {
		t.Fatal(err)
	}

	type line struct {
		ID   string `json:"id"`
		Pack int    `json:"pack"`
		Qty  int    `json:"qty"`
		Disc string `json:"disc"`
	}
	type cart struct {
		Lines  []line `json:"lines"`
		Disc   string `json:"orderDisc"`
		Exempt bool   `json:"exempt"`
	}
	rnd := rand.New(rand.NewSource(1536))
	for _, tax := range []domain.SaleTax{{Rate: 13}, {Rate: 13, Inclusive: true}, {Rate: 8.25, Inclusive: true, NoTaxReduces: true}, {}} {
		set, err := finance.Get(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		set.SaleTax = tax
		if err := finance.Save(ctx, ws, owner.User.ID, set); err != nil {
			t.Fatal(err)
		}
		var carts []cart
		var want []domain.SaleTotals
		for range 2500 {
			var c cart
			var lines []domain.PriceLine
			disc := func(most float64) (string, domain.Discount) {
				var d domain.Discount
				switch rnd.Intn(3) {
				case 0:
					d.Percent = float64(rnd.Intn(100001)) / 1000
				case 1:
					d.Amount = domain.Dollars(rnd.Int63n(domain.Cents(most) + 1))
				}
				return d.String(), d
			}
			for _, i := range rnd.Perm(len(made))[:1+rnd.Intn(len(made))] {
				p, l := made[i], domain.PriceLine{Quantity: 1 + rnd.Intn(200)}
				l.UnitCents, l.Tax = domain.Cents(p.Price), p.Tax
				text, d := disc(p.Price)
				l.Discount = d
				lines = append(lines, l)
				c.Lines = append(c.Lines, line{ID: strconv.Itoa(p.ID), Qty: l.Quantity, Disc: text})
			}
			_, plain, err := domain.PriceSale(lines, domain.Discount{}, tax)
			if err != nil {
				t.Fatal(err)
			}
			text, d := disc(domain.Dollars(plain.Subtotal))
			sale := tax
			c.Disc, c.Exempt, sale.Exempt = text, rnd.Intn(6) == 0, false
			sale.Exempt = c.Exempt
			_, totals, err := domain.PriceSale(lines, d, sale)
			if err != nil {
				t.Fatal(err)
			}
			carts, want = append(carts, c), append(want, totals)
		}
		input, _ := json.Marshal(carts)
		var script string
		var got [][5]int64
		if err := chromedp.Run(bctx, chromedp.Navigate(base+"/addorder"),
			chromedp.Evaluate(`[...document.scripts].map(s => s.text).find(s => s.includes("const taxByRate"))`, &script)); err != nil {
			t.Fatal(err)
		}
		from, to := strings.Index(script, "const CUR = "), strings.Index(script, "const saveDraft = ")
		if from < 0 || to < from {
			t.Fatal("the page's pricing code moved")
		}
		if err := chromedp.Run(bctx, chromedp.Evaluate(`(() => { const $ = id => document.getElementById(id), form = $("orderForm");
			`+script[from:to]+`
			return `+string(input)+`.map(c => { Object.assign(S, c); const P = price(); return [P.sub, P.disc, P.tax, P.removed, P.total]; }); })()`, &got)); err != nil {
			t.Fatal(err)
		}
		for i, w := range want {
			if got[i] != [5]int64{w.Subtotal, w.OrderDiscount, w.Tax, w.TaxRemoved, w.Total} {
				t.Fatalf("%+v basket %+v: page says %v, server %+v", tax, carts[i], got[i], w)
			}
		}
	}

	// Ring one up: 1130 at 13% and 199.99 at 5% and 21.50 exempt, all
	// inside the prices.
	set, err := finance.Get(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	set.SaleTax, set.Number = domain.SaleTax{Rate: 13, Inclusive: true}, "301234567"
	if err := finance.Save(ctx, ws, owner.User.ID, set); err != nil {
		t.Fatal(err)
	}
	var label, tax, total string
	if err := chromedp.Run(bctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/addorder"),
		chromedp.Click(`.tile[data-name="Shawl"]`, chromedp.ByQuery),
		chromedp.Click(`.tile[data-name="Book"]`, chromedp.ByQuery),
		chromedp.Click(`.tile[data-name="Bus pass"]`, chromedp.ByQuery),
		chromedp.WaitVisible("#sTotal", chromedp.ByQuery),
		chromedp.TextContent("#lTaxSum", &label, chromedp.ByQuery),
		chromedp.TextContent("#sTaxSum", &tax, chromedp.ByQuery),
		chromedp.TextContent("#sTotal", &total, chromedp.ByQuery),
		shot("new-sale-mixed.png"),
		chromedp.Click("#charge", chromedp.ByQuery),
		chromedp.Click("#quick button", chromedp.ByQuery),
		chromedp.Click("#complete", chromedp.ByQuery),
		chromedp.WaitVisible(".paper", chromedp.ByQuery),
		chromedp.EmulateViewport(390, 844),
		shot("receipt-two-rates-390.png"),
		chromedp.Navigate(base+"/settings/business/tax-categories"),
		shot("tax-categories-390.png"),
		chromedp.Navigate(base+"/products/"+strconv.Itoa(made[2].ID)),
		chromedp.WaitVisible("#taxCategory", chromedp.ByQuery),
		shot("product-390.png"),
		chromedp.Navigate(base+"/addproduct"),
		chromedp.WaitVisible("#taxCategory", chromedp.ByQuery),
		shot("add-product-390.png"),
		chromedp.Navigate(base+"/executive/tax"),
		shot("tax-report-390.png"),
		chromedp.Navigate(base+"/invoices"),
		shot("invoices-390.png"),
	); err != nil {
		t.Fatal(err)
	}
	number := func(s string) string { return strings.TrimLeft(s, "$Rs ") }
	if label != "Includes VAT (13%, 5%)" || number(tax) != "139.52" || number(total) != "1,351.49" {
		t.Errorf("page shows %q %s, total %s", label, tax, total)
	}
	var charged, chargedTax float64
	if err := pool.QueryRow(ctx, `SELECT total::float8, tax::float8 FROM orders WHERE workspace_id = $1`, ws).Scan(&charged, &chargedTax); err != nil {
		t.Fatal(err)
	}
	if charged != 1351.49 || chargedTax != 139.52 {
		t.Errorf("the server charged %.2f with %.2f VAT", charged, chargedTax)
	}
}

// Two categories of one kind in one order share a column and lose their
// names there; the accountant's file must still split the sale by rate.
func TestAccountantFileSplitsCategoriesThatShareARate(t *testing.T) {
	ctx := context.Background()
	t.Setenv("BASE_URL", "https://app.test")
	for _, c := range []struct {
		schema        string
		first, second string // the categories' kinds, "" for none
		columns       []string
		cells         []string // the sale's amounts in those columns
		totals        []string // label, net, rate, tax, total
		paid          string
	}{
		{"e2e_tax_two_exempt", "exempt", "exempt",
			[]string{"Net at 13%", "Tax at 13%", "Exempt sales"}, []string{"100.00", "13.00", "200.00"},
			[]string{"Tax at rate,100.00,13.000,13.00,113.00", "Exempt sales,200.00,,0.00,200.00"}, "313.00"},
		{"e2e_tax_two_zero", "zero_rated", "zero_rated",
			[]string{"Net at 13%", "Tax at 13%", "Zero-rated sales"}, []string{"100.00", "13.00", "200.00"},
			[]string{"Tax at rate,100.00,13.000,13.00,113.00", "Zero-rated sales,200.00,,0.00,200.00"}, "313.00"},
		{"e2e_tax_zero_exempt", "zero_rated", "exempt",
			[]string{"Net at 13%", "Tax at 13%", "Zero-rated sales", "Exempt sales"}, []string{"100.00", "13.00", "100.00", "100.00"},
			[]string{"Tax at rate,100.00,13.000,13.00,113.00", "Zero-rated sales,100.00,,0.00,100.00", "Exempt sales,100.00,,0.00,100.00"}, "313.00"},
		{"e2e_tax_no_category", "", "",
			nil, nil, []string{"Tax at rate,300.00,13.000,39.00,339.00"}, "339.00"},
	} {
		t.Run(c.schema, func(t *testing.T) {
			b, acct, pool := currencyOwner(t, ctx, c.schema, "NP", "NPR")
			b.app = secureHandler(buildRoutesWithMailer(nprRenderer(t), pool, &sentMail{}), false)
			ws, repos := acct.Workspace.ID, repository.New(pool)
			saveSettings(b, "rate", "13", "inclusive", "0")
			var ids []string
			for i, p := range []struct{ name, kind string }{{"Shawl", ""}, {"Groceries", c.first}, {"Medicine", c.second}} {
				form := url.Values{"name": {p.name}, "sku": {p.name}, "unit": {"each"}, "price": {"100"}, "stockQuantity": {"5"}, "status": {"active"}}
				if p.kind != "" {
					b.do(http.MethodPost, categoriesPath, url.Values{"step": {"save"}, "name": {p.name}, "kind": {p.kind}})
					form.Set("taxCategory", strconv.Itoa(categoryNow(t, repos, ws, p.name).ID))
				}
				if rec := b.do(http.MethodPost, "/addproduct", form); rec.Code != http.StatusSeeOther {
					t.Fatalf("product %d: %d %s", i, rec.Code, rec.Body)
				}
				var id int
				if err := pool.QueryRow(ctx, `SELECT id FROM products WHERE workspace_id = $1 AND name = $2`, ws, p.name).Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, strconv.Itoa(id))
			}
			token := regexp.MustCompile(`name="token" id="token" value="([^"]+)"`).FindStringSubmatch(b.page("/addorder"))[1]
			if rec := b.do(http.MethodPost, "/addorder", url.Values{"token": {token}, "customer": {"walkin"}, "action": {"charge"},
				"product": ids, "quantity": {"1", "1", "1"}, "lineDiscount": {"", "", ""}, "pack": {"0", "0", "0"},
				"payMethod": {"cash"}, "payAmount": {c.paid}, "tendered": {c.paid}}); rec.Code != http.StatusSeeOther {
				t.Fatalf("sale: %d", rec.Code)
			}

			year := time.Now().Format("2006")
			r := csv.NewReader(strings.NewReader(b.do(http.MethodGet, "/executive/export.csv?kind=sales&from="+year+"-01-01&to="+year+"-12-31", nil).Body.String()))
			r.FieldsPerRecord = -1
			rows, err := r.ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			header := slices.Concat([]string{"Date", "Type", "Order", "Invoice", "Subtotal", "Discount", "Net sales", "Tax rate (%)", "Tax", "Total", "Paid by"}, c.columns, []string{"Currency"})
			if len(rows) != 3+len(c.totals) || !slices.Equal(rows[0], header) {
				t.Fatalf("file %q", rows)
			}
			rate, tax, total := "Mixed", "13.00", "313.00"
			if c.columns == nil {
				rate, tax, total = "13.000", "39.00", "339.00"
			}
			sale := slices.Concat([]string{"300.00", "0.00", "300.00", rate, tax, total, "Cash"}, c.cells, []string{"NPR"})
			if !slices.Equal(rows[1][4:], sale) {
				t.Errorf("sale %q, want %q", rows[1][4:], sale)
			}
			for i, row := range rows[3:] {
				if got := strings.Join([]string{row[1], row[6], row[7], row[8], row[9]}, ","); got != c.totals[i] {
					t.Errorf("total %q, want %q", got, c.totals[i])
				}
			}
		})
	}
}
