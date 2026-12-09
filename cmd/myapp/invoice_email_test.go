package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

type captureMail struct{ sent []mail.Message }

func (c *captureMail) Send(_ context.Context, m mail.Message) error {
	c.sent = append(c.sent, m)
	return nil
}

// Invoices are emailed with the PDF attached, reminders only for unpaid
// ones, the page shows the last send, and automatic reminders go out once
// for businesses that turn them on.
func TestEmailInvoices(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_invoice_email")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	store := repository.NewInvoiceEmailStore(repos)
	box := &captureMail{}
	mailer := &invoicemail.Mailer{Store: store, Invoices: services.InvoiceMailSource{InvoiceService: invoices}, Mail: box}
	renderer := render.NewRenderer(loadTemplates(t), false)

	alice := newAccount(t, ctx, pool, "alice@example.com")
	alice.Role = domain.RoleOwner
	ws := alice.Workspace.ID
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client", Email: "carl@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	order, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, order.ID)
	if err != nil {
		t.Fatal(err)
	}

	handler := func(acct domain.Account) http.Handler {
		return asAccount(acct, handlers.NewInvoicesHandler(renderer, invoices).WithEmail(mailer, store))
	}
	post := func(acct domain.Account, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler(acct).ServeHTTP(rec, req)
		return rec
	}
	idPath := "/invoices/" + strconv.Itoa(inv.ID)

	rec := post(alice, idPath+"/email", url.Values{"message": {"Thanks, Carl!"}})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "done=emailed") {
		t.Fatalf("email: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if len(box.sent) != 1 || box.sent[0].To != "carl@example.com" || box.sent[0].ReplyTo != "alice@example.com" ||
		!strings.Contains(box.sent[0].Body, "Thanks, Carl!") || len(box.sent[0].Attachments) != 1 ||
		!strings.HasPrefix(string(box.sent[0].Attachments[0].Data), "%PDF") {
		t.Fatalf("sent %+v", box.sent)
	}

	rec = post(alice, idPath+"/email", url.Values{"kind": {"reminder"}})
	if !strings.Contains(rec.Header().Get("Location"), "done=reminded") || len(box.sent) != 2 ||
		!strings.HasPrefix(box.sent[1].Subject, "Reminder: invoice "+inv.Code()) {
		t.Fatalf("reminder: %s %+v", rec.Header().Get("Location"), box.sent)
	}

	// The page shows the last send.
	get := httptest.NewRecorder()
	handler(alice).ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/invoices?id="+strconv.Itoa(inv.ID), nil))
	if body := get.Body.String(); !strings.Contains(body, "Reminder emailed") || !strings.Contains(body, "Email invoice to carl@example.com") {
		t.Errorf("page should show the last send and the email form")
	}

	// Another workspace can't email Alice's invoice.
	bob := newAccount(t, ctx, pool, "bob@example.com")
	bob.Role = domain.RoleOwner
	if rec := post(bob, idPath+"/email", nil); rec.Code != http.StatusNotFound || len(box.sent) != 2 {
		t.Fatalf("cross-workspace email: %d, %d sent", rec.Code, len(box.sent))
	}

	// Members can't change the reminder setting; owners can.
	member := alice
	member.Role = domain.RoleMember
	if rec := post(member, "/invoices/reminders", url.Values{"on": {"1"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("member toggle: %d", rec.Code)
	}
	if rec := post(alice, "/invoices/reminders", url.Values{"on": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("owner toggle: %d", rec.Code)
	}
	if on, _ := store.RemindersOn(ctx, ws); !on {
		t.Fatal("reminders should be on")
	}

	// Two days overdue: one automatic reminder, then none on the next run.
	if _, err := pool.Exec(ctx, `UPDATE invoices SET issue_date = CURRENT_DATE - 32, due_date = CURRENT_DATE - 2 WHERE id = $1`, inv.ID); err != nil {
		t.Fatal(err)
	}
	mailer.Now = func() time.Time { return time.Now() }
	if n, err := mailer.RunReminders(ctx); err != nil || n != 1 {
		t.Fatalf("first reminder run: %d %v", n, err)
	}
	if n, _ := mailer.RunReminders(ctx); n != 0 {
		t.Fatalf("second run sent %d", n)
	}
	if last := box.sent[len(box.sent)-1]; last.ReplyTo != "alice@example.com" || !strings.Contains(last.Subject, "is overdue") {
		t.Errorf("automatic reminder %+v", last)
	}
}
