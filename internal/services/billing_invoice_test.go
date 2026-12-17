package services

import (
	"context"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// invoiceRepo saves orders in memory; every other method panics if used.
type invoiceRepo struct {
	repository.SubscriptionRepository
	launch bool
}

func (r *invoiceRepo) CreateOrder(_ context.Context, o domain.PlanOrder) (domain.PlanOrder, error) {
	o.ID, o.Status = 42, "pending"
	o.CreatedAt = time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)
	if o.LaunchOffer && r.launch {
		o.StartFeeCents = domain.SignupFeeCents
	} else {
		o.LaunchOffer, o.StartFeeCents = false, 0
	}
	return o, nil
}

type invoiceMail struct{ sent []mailer.Message }

func (m *invoiceMail) Send(_ context.Context, msg mailer.Message) error {
	m.sent = append(m.sent, msg)
	return nil
}

// #937: ordering a paid plan sends the owner an invoice with the plan's
// amount, the period it covers and the recipient, and charges nothing.
func TestPlaceOrderSendsInvoice(t *testing.T) {
	acct := domain.Account{
		User:      domain.User{ID: 7, Email: "owner@shop.test"},
		Workspace: &domain.Workspace{ID: 3, Name: "G Mart"},
		Role:      domain.RoleOwner,
	}
	cases := []struct {
		name, plan     string
		locations      int
		launch         bool
		amount, covers string
	}{
		{"monthly Intelligent", domain.PlanStandard, 1, false, "$69.00", "1 month"},
		{"first-year offer", domain.PlanStandard, 1, true, "$69.00", "the first 12 months"},
		{"weekly Specialist, two locations", domain.PlanSpecialist, 2, false, "$1,380.00", "1 week"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, ok := domain.PlanByKey(tc.plan)
			if !ok {
				t.Fatalf("no plan %q", tc.plan)
			}
			if !plan.Available() {
				t.Skipf("%s is not orderable yet", plan.Name)
			}
			box := &invoiceMail{}
			// No Stripe client: nothing can be charged.
			svc := NewBillingService(&invoiceRepo{launch: tc.launch}, nil,
				BillingConfig{BaseURL: "https://app.test", SalesEmail: "sales@aumkeeper.test"}).WithMailer(box)
			o, err := svc.PlaceOrder(context.Background(), acct, OrderInput{Plan: tc.plan, Locations: tc.locations, ContactName: "Gita"})
			if err != nil {
				t.Fatal(err)
			}
			var inv *mailer.Message
			for i := range box.sent {
				if box.sent[i].To == "owner@shop.test" {
					inv = &box.sent[i]
				}
			}
			if inv == nil {
				t.Fatalf("no invoice to the owner; sent %+v", box.sent)
			}
			for _, want := range []string{"Invoice:     AK-000042", "Business:    G Mart", plan.Name,
				"Amount due:  " + tc.amount, "Covers:      " + tc.covers, "No card has been charged", "https://app.test/billing"} {
				if !strings.Contains(inv.Body, want) {
					t.Errorf("invoice body lacks %q:\n%s", want, inv.Body)
				}
			}
			if !strings.Contains(inv.Subject, "AK-000042") || !strings.Contains(inv.Subject, tc.amount) {
				t.Errorf("subject = %q", inv.Subject)
			}
			if inv.ReplyTo != "sales@aumkeeper.test" {
				t.Errorf("reply-to = %q", inv.ReplyTo)
			}
			if got := render2(InvoiceAmountCents(o)); got != tc.amount {
				t.Errorf("InvoiceAmountCents = %s, want %s", got, tc.amount)
			}
		})
	}
}

func render2(cents int) string {
	return render.USD(domain.Dollars(int64(cents)))
}
