package services

import (
	"bytes"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestRenderInvoicePDF(t *testing.T) {
	day := func(s string) time.Time { d, _ := time.Parse("2006-01-02", s); return d }
	inv := domain.Invoice{
		ID: 7, Number: 7, IssueDate: day("2026-12-01"), DueDate: day("2026-12-31"),
		Amount: 1284.5, Status: domain.InvoiceStatusUnpaid,
		Customer: domain.Customer{FirstName: "Zoë", LastName: "Rivera", Company: "Rivera Café", Street: "1 Main St",
			City: "Austin", State: "Texas", ZipCode: "78701", Email: "zoe@example.com"},
		Order: domain.Order{Number: 12, Notes: "Leave at the back door.\nThanks!"},
	}
	// Enough lines to need a second page.
	for i := 0; i < 40; i++ {
		inv.Order.Items = append(inv.Order.Items, domain.OrderItem{SKU: "BEAN-1", Name: "Arabica beans, 1 lb bag", Quantity: 2, UnitPrice: 16, LineTotal: 32})
	}
	for _, status := range []string{domain.InvoiceStatusUnpaid, domain.InvoiceStatusPaid, domain.InvoiceStatusVoid} {
		inv.Status = status
		inv.PaidOn = day("2026-12-05")
		data, err := renderInvoice("Rivera Coffee", inv, day("2026-12-07"))
		if err != nil {
			t.Fatalf("%s: %v", status, err)
		}
		if !bytes.HasPrefix(data, []byte("%PDF-")) || len(data) < 1000 {
			t.Fatalf("%s: not a PDF (%d bytes)", status, len(data))
		}
		if !bytes.Contains(data, []byte("/Count 2")) {
			t.Errorf("%s: 40 items should span two pages", status)
		}
		// The branding includes an external website link.
		if !bytes.Contains(data, []byte("https://aumkeeper.com")) {
			t.Errorf("%s: missing AumKeeper website link", status)
		}
		// Preserve PDF producer metadata.
		if !bytes.Contains(data, []byte("/Producer (AumKeeper)")) {
			t.Errorf("%s: PDF should say it was produced by AumKeeper", status)
		}
	}
	// Partly paid, with payments listed.
	inv.Status, inv.AmountPaid = domain.InvoiceStatusUnpaid, 500
	inv.Payments = []domain.InvoicePayment{
		{PaidOn: day("2026-12-02"), Amount: 300, Method: domain.PayCash},
		{PaidOn: day("2026-12-04"), Amount: 200, Method: domain.PayCheck, Reference: "#1042"},
	}
	if data, err := renderInvoice("Rivera Coffee", inv, day("2026-12-07")); err != nil || !bytes.HasPrefix(data, []byte("%PDF-")) {
		t.Fatalf("partly paid: %v", err)
	}
	if got := fileSlug(CustomerName(inv.Customer)); got == "" {
		t.Error("file name should include the customer")
	}
}
