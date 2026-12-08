package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type testMailer struct{ sent []mail.Message }

func (m *testMailer) Send(_ context.Context, msg mail.Message) error {
	m.sent = append(m.sent, msg)
	return nil
}

func TestCatalogWithoutDB(t *testing.T) {
	h := handlers.NewCatalogHandler(render.NewRenderer(loadTemplates(t), false), nil, nil, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products/catalog", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "catalog is unavailable") {
		t.Errorf("catalog page without DB: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products/catalog.pdf", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("PDF without DB: want 503, got %d", rec.Code)
	}
}

func TestCatalogFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_catalog")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	productRepo := repository.NewProductRepository(repos)
	products := services.NewProductService(productRepo)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	mailer := &testMailer{}
	catalog := services.NewCatalogService(productRepo, customers, mailer, nil)
	h := handlers.NewCatalogHandler(render.NewRenderer(loadTemplates(t), false), catalog, customers, products)

	owner := newAccount(t, ctx, pool, "owner@rivera.example")
	other := newAccount(t, ctx, pool, "other@example.com")
	ws := owner.Workspace.ID

	latte, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "LAT", Name: "Oat Latte", Category: "Drinks", Price: 4.5, StockQuantity: 20, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := products.SetProductImage(ctx, ws, latte.ID, pngBytes(t, 300, 200)); err != nil {
		t.Fatal(err)
	}
	if _, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "BRD", Name: "Loaf", Category: "Bakery", Price: 8, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	ann, _ := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Ann", LastName: "Lee", Email: "ann@example.com"})
	noMail, _ := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, Company: "Walk-in"})
	theirs, _ := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: other.Workspace.ID, Company: "Theirs", Email: "t@example.com"})

	do := func(acct domain.Account, method, target string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if form != nil {
			req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}

	// The page lists categories and only customers with an email.
	page := do(owner, http.MethodGet, "/products/catalog?customer="+itoa(ann.ID), nil).Body.String()
	for _, want := range []string{"Bakery", "Drinks", "Ann Lee (ann@example.com)", `value="` + itoa(ann.ID) + `" selected`, "1 active customer isn't listed"} {
		if !strings.Contains(page, want) {
			t.Errorf("catalog page missing %q", want)
		}
	}
	if strings.Contains(page, "Theirs") {
		t.Error("another workspace's customer is listed")
	}

	// Download.
	rec := do(owner, http.MethodGet, "/products/catalog.pdf?outofstock=1&stock=1", nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/pdf" || !bytes.HasPrefix(rec.Body.Bytes(), []byte("%PDF-")) {
		t.Fatalf("download: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "-catalog-") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if cd := do(owner, http.MethodGet, "/products/catalog.pdf?view=1", nil).Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "inline;") {
		t.Errorf("preview should be inline: %q", cd)
	}
	// Nothing matches: back to the page with an explanation.
	if rec := do(owner, http.MethodGet, "/products/catalog.pdf?category=Toys", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("empty catalog: want redirect, got %d", rec.Code)
	} else if b := do(owner, http.MethodGet, rec.Header().Get("Location"), nil).Body.String(); !strings.Contains(b, "No products match") {
		t.Error("empty catalog should be explained")
	}
	// Another workspace gets an empty catalog, never this one's products.
	if rec := do(other, http.MethodGet, "/products/catalog.pdf?outofstock=1", nil); rec.Code != http.StatusSeeOther {
		t.Errorf("other workspace PDF: want redirect (empty), got %d", rec.Code)
	}

	// Email.
	rec = do(owner, http.MethodPost, "/products/catalog/send", url.Values{
		"customer": {itoa(ann.ID)}, "message": {"Winter menu is out!"}, "category": {"Drinks"},
	})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/products/catalog?sent="+itoa(ann.ID) {
		t.Fatalf("send: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	if len(mailer.sent) != 1 {
		t.Fatalf("sent %d emails", len(mailer.sent))
	}
	msg := mailer.sent[0]
	if msg.To != "ann@example.com" || msg.ReplyTo != "owner@rivera.example" || !strings.Contains(msg.Body, "Winter menu is out!") ||
		len(msg.Attachments) != 1 || !bytes.HasPrefix(msg.Attachments[0].Data, []byte("%PDF-")) {
		t.Errorf("email: %+v", msg)
	}
	if b := do(owner, http.MethodGet, "/products/catalog?sent="+itoa(ann.ID), nil).Body.String(); !strings.Contains(b, "The catalog was emailed to Ann Lee (ann@example.com).") {
		t.Error("confirmation missing")
	}

	// Refused: no customer, no email, another workspace's customer, long note.
	for name, form := range map[string]url.Values{
		"none":     {"customer": {""}},
		"no email": {"customer": {itoa(noMail.ID)}},
		"theirs":   {"customer": {itoa(theirs.ID)}},
		"long":     {"customer": {itoa(ann.ID)}, "message": {strings.Repeat("a", 1001)}},
	} {
		if rec := do(owner, http.MethodPost, "/products/catalog/send", form); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: want 422, got %d", name, rec.Code)
		}
	}
	if len(mailer.sent) != 1 {
		t.Errorf("refused sends must not email: %d sent", len(mailer.sent))
	}
}
