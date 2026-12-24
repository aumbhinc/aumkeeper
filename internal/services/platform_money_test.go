package services

import (
	"context"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// A plan order from a business that uses another currency is invoiced in
// US dollars, labeled so, for the same amount (#1343).
func TestPlanInvoiceIsInUSDollars(t *testing.T) {
	for _, tc := range []struct{ currency, amount, charge string }{
		{"USD", "$69.00", "$69.00/month"},
		{"NPR", "US$69.00", "US$69.00/month"},
	} {
		box := &invoiceMail{}
		svc := NewBillingService(&invoiceRepo{}, nil,
			BillingConfig{BaseURL: "https://app.test", SalesEmail: "sales@aumkeeper.test"}).WithMailer(box)
		o, err := svc.PlaceOrder(context.Background(), domain.Account{
			User:      domain.User{ID: 7, Email: "owner@shop.test"},
			Workspace: &domain.Workspace{ID: 3, Name: "Shop", Currency: tc.currency},
			Role:      domain.RoleOwner,
		}, OrderInput{Plan: domain.PlanStandard, Locations: 1, ContactName: "Gita"})
		if err != nil {
			t.Fatal(err)
		}
		if o.Rate.UnitCents != 6900 || InvoiceAmountCents(o) != 6900 || OrderCharge(o) != tc.charge {
			t.Errorf("%s: rate %d, charge %q", tc.currency, o.Rate.UnitCents, OrderCharge(o))
		}
		found := 0
		for _, m := range box.sent {
			if strings.Contains(m.Body, "Amount due:  "+tc.amount) || strings.Contains(m.Body, "Collect:    "+tc.charge) {
				found++
			}
		}
		if found != 2 {
			t.Errorf("%s: invoice and sales email should state %s: %+v", tc.currency, tc.amount, box.sent)
		}
	}
}
