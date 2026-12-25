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
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// TestPurchasingQuickActions (#1730) ties the three purchasing pages
// together as an owner meets them: the overview opens with links to what is
// owed and to the suppliers, a supplier's page leads to its statement, and
// every link goes to a page that answers. It also pins the order page's
// wording once a bill can be settled by a supplier credit (#1732): a bill
// with nothing left says "Nothing owed", never "Paid", because no money may
// have moved.
func TestPurchasingQuickActions(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_purchasing_quick")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	a := newAccount(t, ctx, pool, "quick-actions@example.test")
	ws := a.Workspace.ID
	tok := strings.Repeat("q", 43)
	if err := repository.NewAccountRepository(repos).CreateSession(ctx, a.User.ID, scheduleTokenHash(tok), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	owner := &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: tok}}

	overview := owner.page("/purchasing")
	for _, link := range []string{"/purchasing/payables", "/purchasing/suppliers"} {
		if !strings.Contains(overview, `href="`+link+`"`) {
			t.Errorf("the purchasing page has no link to %s", link)
		}
		if rec := owner.do(http.MethodGet, link, nil); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200: a quick action must lead to a page", link, rec.Code)
		}
	}
	if !strings.Contains(overview, "Pay suppliers") {
		t.Error("an owner should be offered Pay suppliers")
	}

	// A made-up supplier with one received and billed order of 10 at $2.00.
	sup, err := repository.CreateSupplier(ctx, pool, ws, repository.SupplierInput{Name: "Hill Leaf Wholesale"}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	p, err := repository.NewProductRepository(repos).Create(ctx, domain.Product{
		WorkspaceID: ws, SKU: "CUPS", Name: "Fountain cups", Unit: "each", Price: 5, Cost: 2,
		StockQuantity: 0, ReorderLevel: 4, Status: domain.ProductStatusActive,
	}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	key := func(n string) string { return "quick-actions-key-" + n }
	po, err := repository.CreatePurchaseOrder(ctx, pool, ws, repository.PurchaseOrderInput{
		SupplierID: sup.ID, Lines: []repository.POLineInput{{ProductID: p.ID, Units: 10, UnitCostCents: 200}}, Key: key("po"),
	}, a.User)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ApprovePurchaseOrder(ctx, pool, ws, po.ID, a.User); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.ReceivePurchaseOrder(ctx, pool, ws, po.ID, repository.POReceiveInput{
		Lines: []repository.POReceiveLine{{LineID: po.Lines[0].ID, Units: 10}}, Key: key("rcv"),
	}, a.User); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.RecordSupplierBill(ctx, pool, ws, po.ID, repository.POBillInput{
		Cents: 2000, InvoiceRef: "HL-1", Key: key("bill"),
	}, a.User); err != nil {
		t.Fatal(err)
	}

	supplierPath := fmt.Sprintf("/purchasing/suppliers/%d", sup.ID)
	supplierPage := owner.page(supplierPath)
	for _, link := range []string{supplierPath + "/statement", "/purchasing/payables"} {
		if !strings.Contains(supplierPage, `href="`+link+`"`) {
			t.Errorf("the supplier's page has no link to %s", link)
		}
		if rec := owner.do(http.MethodGet, link, nil); rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", link, rec.Code)
		}
	}

	// Settle the whole bill with a supplier credit, as the owner would on
	// What you owe: no money moved.
	var bill int64
	if err := pool.QueryRow(ctx, `SELECT id FROM purchase_order_bills WHERE workspace_id = $1 AND po_id = $2`, ws, po.ID).Scan(&bill); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)action="/purchasing/payables/credit".*?name="token" value="([0-9a-f]{32})"`).FindStringSubmatch(owner.page("/purchasing/payables"))
	if m == nil {
		t.Fatal("What you owe has no credit form for the open bill")
	}
	rec := owner.do(http.MethodPost, "/purchasing/payables/credit", url.Values{
		"token": {m[1]}, "bill": {fmt.Sprint(bill)}, "amount": {"20.00"}, "reason": {"allowance"}, "number": {"CN-9"},
	})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=credited") {
		t.Fatalf("recording the credit: %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	order := owner.page(fmt.Sprintf("/purchasing/orders/%d", po.ID))
	if !strings.Contains(order, "Nothing owed") {
		t.Error("an order whose bill was settled by a credit should say Nothing owed")
	}
	if !strings.Contains(order, "paid or credited") {
		t.Error("the order page adds payments and credits together, so it must say so")
	}
	if strings.Contains(order, ">Paid<") || strings.Contains(order, "}}Paid") || strings.Contains(order, "<br>Paid") {
		t.Error("the order page says Paid for a bill no money was paid on")
	}
}

// TestPurchasingQuickActionsForAnAccountant renders the overview for someone
// who only reads: the two reading links, and no offer to pay.
func TestPurchasingQuickActionsForAnAccountant(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	r.RenderStatus(rec, http.StatusOK, "purchasing", &render.RenderData{
		Account: render.AccountBar{Email: "books@example.test", WorkspaceName: "Lakeside Fuel & Food", Accountant: true},
		Title:   "Purchasing", Page: "products",
	})
	body := rec.Body.String()
	for _, link := range []string{"/purchasing/payables", "/purchasing/suppliers"} {
		if !strings.Contains(body, `href="`+link+`"`) {
			t.Errorf("an accountant should get the reading link to %s", link)
		}
	}
	if !strings.Contains(body, "What is owed") {
		t.Error("an accountant's link should read What is owed")
	}
	if strings.Contains(body, "Pay suppliers") {
		t.Error("an accountant only reads, but the overview offers Pay suppliers")
	}
}
