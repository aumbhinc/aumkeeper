package main

// #1339, part 2: a business whose prices already include VAT, from the
// setting to the customer's email.

import (
	"context"
	"encoding/csv"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestPricesThatIncludeVAT(t *testing.T) {
	ctx := context.Background()
	t.Setenv("BASE_URL", "https://app.test")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("STOREFRONT_ORDERS_ENABLED", "true")
	t.Setenv("CHECKOUT_SIGNING_KEY", strings.Repeat("k", 32))
	b, acct, pool := currencyOwner(t, ctx, "e2e_tax_inclusive", "NP", "NPR")
	mails := &sentMail{}
	b.app = secureHandler(buildRoutesWithMailer(nprRenderer(t), pool, mails), false)
	ws := acct.Workspace.ID
	settings := func(inclusive bool) {
		t.Helper()
		form := taxForm("13", "", "301234567")
		if inclusive {
			form.Set("inclusive", "1")
		}
		b.expect(http.MethodPost, "/addorder/tax", form, "/addorder/tax", "saved", "1")
	}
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

	settings(true)
	has("settings", b.page("/addorder/tax"), `name="inclusive" value="1" checked`, "My prices already include VAT")
	repos := repository.New(pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	p, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "SHAWL", Name: "Shawl", Price: 113, Cost: 50, StockQuantity: 50})
	if err != nil {
		t.Fatal(err)
	}

	// The counter charges the shelf price.
	receipt := counterSale(t, b, p.ID, 113)
	has("receipt", b.page(receipt), "<span>Total</span><span class=\"num\">Rs 113.00</span>", "Includes VAT (13%)", "Rs 13.00", "PAN/VAT no. 301234567")
	lacks("receipt", b.page(receipt), "Subtotal")
	has("orders", b.page("/orders"), "Includes VAT (13%)")
	has("invoices", b.page("/invoices"), "Includes VAT (13%)")
	has("New sale", b.page("/addorder"), `data-tax-included="Includes VAT"`, "The price stays the same.")
	// The export says which orders had the tax inside, and whose number each
	// invoice carried.
	files := exportFiles(t, []byte(b.page("/data/export.zip")))
	has("orders.csv", files["orders.csv"], ",tax_inclusive,currency\n", ",true,NPR\n")
	has("invoices.csv", files["invoices.csv"], ",seller_tax_number,currency\n", ",301234567,NPR\n")
	report := b.page("/executive")
	has("report", report, "Rs 100.00", "Rs 13.00", "Net VAT recorded")

	// Margins compare the cost with what is left of the price: 100, not 113.
	has("product", b.page("/products/"+strconv.Itoa(p.ID)), "50% margin")
	has("products", b.page("/products"), `data-margin="50"`)
	low := url.Values{"sku": {"LOW"}, "name": {"Scarf"}, "unit": {"each"}, "price": {"113"}, "cost": {"105"}, "stockQuantity": {"1"}, "reorderLevel": {"0"}, "status": {"active"}}
	if rec := b.do(http.MethodPost, "/addproduct", low); rec.Code == http.StatusSeeOther || !strings.Contains(rec.Body.String(), "below what you pay") {
		t.Errorf("a price below cost once VAT is out was saved without asking: %d", rec.Code)
	}

	// An assistant draft is priced the same way.
	orders := services.NewOrderService(repository.NewOrderRepository(repos), time.UTC)
	drafts := &services.SaleDrafts{Drafts: repository.NewAssistantDrafts(repos), Orders: orders, Products: products}
	pv, err := drafts.Save(ctx, ws, acct.User, assistant.SaleDraft{Payment: "cash", Lines: []assistant.SaleLine{{ProductID: p.ID, Name: "Shawl", Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Subtotal != 22600 || pv.Tax != 2600 || pv.Total != 22600 || !pv.TaxIncluded {
		t.Errorf("draft preview: %+v", pv)
	}
	done, err := drafts.Confirm(ctx, ws, pv.ID, services.Approval{Version: pv.Version, Quote: pv.Quote, By: acct.User})
	if err != nil {
		t.Fatal(err)
	}
	if o, err := orders.GetOrder(ctx, ws, done.OrderID); err != nil || o.Total != 226 || o.Tax != 26 || !o.TaxInclusive {
		t.Errorf("confirmed draft: %+v %v", o, err)
	}

	// The online store: the shelf price is what the customer owes.
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 11300, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "shawls", DisplayName: "Shawls", PickupAddress: "1 Main St", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	shopper := &browser{t: t, app: b.app, cookies: map[string]string{}}
	shopper.do(http.MethodPost, "/shop/shawls/cart", url.Values{"qty_" + strconv.Itoa(p.ID): {"1"}})
	cart := shopper.page("/shop/shawls/cart")
	has("cart", cart, "Prices include VAT.")
	lacks("cart", cart, "added at checkout")
	checkout := shopper.page("/shop/shawls/cart/checkout")
	has("checkout", checkout, "<dt>Includes VAT</dt><dd>Rs 13.00</dd>", "Place pickup order · Rs 113.00")
	submit := func(page string) string {
		t.Helper()
		m := regexp.MustCompile(`name="quote" value="([^"]+)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatal("no quote")
		}
		return shopper.do(http.MethodPost, "/shop/shawls/cart/checkout", url.Values{"quote": {html.UnescapeString(m[1])},
			"name": {"Ana Lee"}, "email": {"ana@example.test"}, "phone": {"555-0100"}}).Body.String()
	}

	// The owner switches to adding VAT while the customer is checking out:
	// the order is refused and the new total shown, never charged silently.
	settings(false)
	has("changed at checkout", submit(checkout), "A price or the VAT changed", "Your total was Rs 113.00", "Rs 127.69")
	settings(true)
	placed := submit(shopper.page("/shop/shawls/cart/checkout"))
	has("order placed", placed, "Rs 113.00", "<dt>Includes VAT</dt><dd>Rs 13.00</dd>")
	link := regexp.MustCompile(`href="(/shop/shawls/order\?t=[^"]+)"`).FindStringSubmatch(placed)
	if link == nil {
		t.Fatal("no status link")
	}
	has("order status", shopper.page(html.UnescapeString(link[1])), "<dt>Includes VAT</dt><dd>Rs 13.00</dd>")
	if len(*mails) == 0 {
		t.Error("no order emails")
	}
	for _, m := range *mails {
		has("email "+m.Subject, m.Body, "Total due: Rs 113.00\nIncludes VAT: Rs 13.00\n")
	}

	// The invoice email, as issued, after the setting has changed again.
	settings(false)
	invoices, err := repository.NewInvoiceRepository(repos).List(ctx, ws, 10)
	if err != nil {
		t.Fatal(err)
	}
	first := invoices[len(invoices)-1]
	has("invoice email", invoicemail.Compose(first, invoicemail.KindInvoice, "Shawls", "", "", time.Now()).Body, "The total includes VAT of Rs 13.00.")
	has("old receipt", b.page(receipt), "Includes VAT (13%)", "Rs 113.00")
	counterSale(t, b, p.ID, 127.69)

	// The accountant's file says which rows had VAT inside, and each adds up.
	day := time.Now().Format("2006")
	body := b.do(http.MethodGet, "/executive/export.csv?kind=sales&from="+day+"-01-01&to="+day+"-12-31", nil).Body.String()
	r := csv.NewReader(strings.NewReader(body))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	h := map[string]int{}
	for i, name := range rows[0] {
		h[name] = i
	}
	if h["Currency"] != len(rows[0])-1 || h["Prices include tax"] != len(rows[0])-2 {
		t.Fatalf("header: %v", rows[0])
	}
	cents := func(s string) int64 { v, _ := strconv.ParseFloat(s, 64); return domain.Cents(v) }
	seen := map[string]int{}
	for _, row := range rows[1:] {
		if len(row) != len(rows[0]) {
			t.Fatalf("row %q does not match the header", row)
		}
		if row[h["Type"]] != "Sale" {
			continue
		}
		inside := row[h["Prices include tax"]]
		seen[inside]++
		charged, net, tax := cents(row[h["Subtotal"]])-cents(row[h["Discount"]]), cents(row[h["Net sales"]]), cents(row[h["Tax"]])
		if (inside == "Yes" && charged != net+tax) || (inside == "No" && charged != net) {
			t.Errorf("row does not add up: %q", row)
		}
	}
	if seen["Yes"] != 2 || seen["No"] != 1 {
		t.Errorf("rows by pricing: %v\n%s", seen, body)
	}
}

// nprRenderer renders pages in rupees, as main.go sets it up.
func nprRenderer(t *testing.T) *render.Renderer {
	t.Helper()
	tmpl := loadTemplates(t)
	sets, err := api.CurrencyTemplates(tmpl)
	if err != nil {
		t.Fatal(err)
	}
	r := render.NewRenderer(tmpl, false)
	for code, set := range sets {
		r.AddCurrency(code, set)
	}
	return r
}
