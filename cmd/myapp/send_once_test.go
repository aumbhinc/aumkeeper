package main

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/invoicemail"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// waitingMail takes a moment to send, as a mail server does, and fails when
// told to, or when the request behind it is gone.
type waitingMail struct {
	mu    sync.Mutex
	sent  int
	down  bool
	begun func()
}

func (m *waitingMail) Send(ctx context.Context, _ mail.Message) error {
	if m.begun != nil {
		m.begun()
	}
	time.Sleep(50 * time.Millisecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.down {
		return errors.New("mail server down")
	}
	m.sent++
	return nil
}

// #1519: a double tap sends one email, a browser that goes away still
// leaves the email and its record, and a failed send can be tried at once.
func TestInvitationAndInvoiceEmailAreSentOnce(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_send_once")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	owner := newAccount(t, ctx, pool, "send-owner@example.test")
	owner.Role = domain.RoleOwner
	ws := owner.Workspace.ID

	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)
	carl, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Carl", LastName: "Client", Email: "carl@example.test"})
	if err != nil {
		t.Fatal(err)
	}
	rice, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 10, StockQuantity: 10})
	if err != nil {
		t.Fatal(err)
	}
	order, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: carl.ID, Items: []domain.OrderItem{{ProductID: rice.ID, Quantity: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := invoices.CreateInvoice(ctx, ws, order.ID)
	if err != nil {
		t.Fatal(err)
	}

	box := &waitingMail{}
	onboarding := services.NewOnboardingService(repository.NewAccountRepository(repos), box)
	team := services.NewTeamService(repository.NewTeamRepository(repos), onboarding, box)
	mailer := &invoicemail.Mailer{Store: repository.NewInvoiceEmailStore(repos), Invoices: services.InvoiceMailSource{InvoiceService: invoices}, Mail: box}

	for _, tc := range []struct {
		name     string
		send     func(context.Context) error
		justSent error
		records  string // counts what the page shows as sent
		age      string // makes the last send older than the repeat window
	}{
		{"invitation",
			func(ctx context.Context) error {
				return team.Invite(ctx, owner, "New@Example.test", domain.RoleMember, "https://app.test/invite")
			},
			services.ErrInviteJustSent,
			`SELECT count(*) FROM invitations WHERE workspace_id = $1`,
			`UPDATE invitations SET created_at = created_at - interval '2 minutes' WHERE workspace_id = $1`},
		{"invoice email",
			func(ctx context.Context) error {
				_, err := mailer.Send(ctx, invoicemail.Request{WorkspaceID: ws, InvoiceID: inv.ID, Business: "Shop"})
				return err
			},
			invoicemail.ErrJustSent,
			`SELECT count(*) FROM invoice_emails WHERE workspace_id = $1`,
			`UPDATE invoice_emails SET sent_at = sent_at - interval '2 minutes' WHERE workspace_id = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := func() int { box.mu.Lock(); defer box.mu.Unlock(); return box.sent }
			records := func() (n int) {
				t.Helper()
				if err := pool.QueryRow(ctx, tc.records, ws).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			// The mail server is down: nothing is shown as sent.
			box.down = true
			if err := tc.send(ctx); err == nil || errors.Is(err, tc.justSent) {
				t.Fatalf("mail down: %v", err)
			}
			if n := records(); n != 0 {
				t.Errorf("a failed send left %d records", n)
			}

			// It can be tried again at once. Five taps together send one.
			box.down = false
			before := sent()
			errs := make([]error, 5)
			var wg sync.WaitGroup
			for i := range errs {
				wg.Add(1)
				go func() { defer wg.Done(); errs[i] = tc.send(ctx) }()
			}
			wg.Wait()
			ok := 0
			for _, err := range errs {
				switch {
				case err == nil:
					ok++
				case !errors.Is(err, tc.justSent):
					t.Errorf("a repeated tap: %v", err)
				}
			}
			if ok != 1 || sent()-before != 1 || records() != 1 {
				t.Errorf("five taps: %d succeeded, %d emails, %d records; want 1 of each", ok, sent()-before, records())
			}

			// Later it is a new send. The browser goes away while the mail
			// server works: the email and its record are still completed.
			if _, err := pool.Exec(ctx, tc.age, ws); err != nil {
				t.Fatal(err)
			}
			before, had := sent(), records()
			gone, leave := context.WithCancel(ctx)
			box.begun = leave
			err := tc.send(gone)
			box.begun = nil
			if err != nil || sent()-before != 1 {
				t.Errorf("browser gone: %v, %d emails; want 1", err, sent()-before)
			}
			want := had + 1
			if tc.name == "invitation" {
				want = 1 // the new invitation replaces the open one
			}
			if records() != want {
				t.Errorf("browser gone: %d records, want %d", records(), want)
			}
		})
	}

	// A corrected address isn't a repeat: it is sent within the same minute.
	carl.Email = "carl.client@example.test"
	if _, err := customers.UpdateCustomer(ctx, carl); err != nil {
		t.Fatal(err)
	}
	if to, err := mailer.Send(ctx, invoicemail.Request{WorkspaceID: ws, InvoiceID: inv.ID, Business: "Shop"}); err != nil || to != carl.Email {
		t.Errorf("corrected address: %q %v", to, err)
	}
}
