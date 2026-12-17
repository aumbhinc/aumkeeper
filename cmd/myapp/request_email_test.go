package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/alerts"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// slowMail takes delay to send and notes how long it was allowed to take.
type slowMail struct {
	delay   time.Duration
	allowed []time.Duration
}

func (m *slowMail) Send(ctx context.Context, _ mail.Message) error {
	deadline, _ := ctx.Deadline()
	m.allowed = append(m.allowed, time.Until(deadline))
	time.Sleep(m.delay)
	return nil
}

// Failure drill (#190): email sent while someone waits must not outlast the
// server's write deadline, which would leave them with no page at all.
func TestSlowEmailStillAnswers(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_slow_email")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	productRepo := repository.NewProductRepository(repos)
	products := services.NewProductService(productRepo)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	renderer := render.NewRenderer(loadTemplates(t), false)

	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	// Notices to AumKeeper's own team follow a saved record, so they give
	// up quickly: well inside the server's 10s write deadline.
	notices := &slowMail{}
	billingSvc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil,
		services.BillingConfig{SalesEmail: "sales@example.com"}).WithMailer(notices)
	if _, err := billingSvc.PlaceOrder(ctx, owner, services.OrderInput{Plan: "standard", Locations: 1, ContactName: "Ann"}); err != nil {
		t.Fatal(err)
	}
	feedback := services.NewFeedbackService(repository.NewFeedbackRepository(repos), notices, "team@example.com", nil, "https://app.test")
	if _, err := feedback.Submit(ctx, owner, "idea", "More reports", "/reports", "test"); err != nil {
		t.Fatal(err)
	}
	if len(notices.allowed) != 3 { // sales notice, owner invoice, feedback
		t.Fatalf("sent %d notices, want 3", len(notices.allowed))
	}
	for i, d := range notices.allowed {
		if d <= 0 || d > 5*time.Second {
			t.Errorf("notice %d may block for %s", i, d)
		}
	}

	// Emails the customer asked for carry a PDF, so instead of cutting them
	// short the response gets longer than usual.
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client", Email: "carl@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 10, Status: "active"})
	if err != nil {
		t.Fatal(err)
	}
	order, err := services.NewOrderService(repository.NewOrderRepository(repos), nil).
		CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, order.ID)
	if err != nil {
		t.Fatal(err)
	}

	const writeLimit = 500 * time.Millisecond
	slow := &slowMail{delay: 2 * writeLimit}
	store := repository.NewInvoiceEmailStore(repos)
	mux := http.NewServeMux()
	mux.Handle("/invoices/", handlers.NewInvoicesHandler(renderer, invoices).WithEmail(
		&invoicemail.Mailer{Store: store, Invoices: services.InvoiceMailSource{InvoiceService: invoices}, Mail: slow}, store))
	mux.Handle("/products/catalog/", handlers.NewCatalogHandler(renderer,
		services.NewCatalogService(productRepo, customers, slow, nil), customers, products))

	// The production wrappers, which must pass the longer deadline through.
	app := httptest.NewUnstartedServer(httpsec.RequestID(httpsec.AccessLog(
		alerts.Middleware(nil, secureHandler(asAccount(owner, mux), true)))))
	app.Config.WriteTimeout = writeLimit
	app.Start()
	t.Cleanup(app.Close)
	browser := app.Client()
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	for path, want := range map[string]string{
		"/invoices/" + itoa(inv.ID) + "/email": "done=emailed",
		"/products/catalog/send":               "sent=" + itoa(carl.ID),
	} {
		form := url.Values{"customer": {itoa(carl.ID)}}
		resp, err := browser.Post(app.URL+path, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
		if err != nil {
			t.Errorf("%s got no answer: %v", path, err)
			continue
		}
		resp.Body.Close()
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || !strings.Contains(loc, want) {
			t.Errorf("%s: %d %q", path, resp.StatusCode, loc)
		}
	}
}
