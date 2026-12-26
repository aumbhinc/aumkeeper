package services

import (
	"bytes"
	"regexp"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/currency"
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
	// Enough lines to exercise pagination, including the final-page credit.
	for i := 0; i < 40; i++ {
		inv.Order.Items = append(inv.Order.Items, domain.OrderItem{SKU: "BEAN-1", Name: "Arabica beans, 1 lb bag", Quantity: 2, UnitPrice: 16, LineTotal: 32})
	}
	for _, status := range []string{domain.InvoiceStatusUnpaid, domain.InvoiceStatusPaid, domain.InvoiceStatusVoid} {
		inv.Status = status
		inv.PaidOn = day("2026-12-05")
		data, err := renderInvoice(currency.Locale{}, "Rivera Coffee", inv, day("2026-12-07"))
		if err != nil {
			t.Fatalf("%s: %v", status, err)
		}
		if !bytes.HasPrefix(data, []byte("%PDF-")) || len(data) < 1000 {
			t.Fatalf("%s: not a PDF (%d bytes)", status, len(data))
		}
		match := regexp.MustCompile(`/Count\s+(\d+)\b`).FindSubmatch(data)
		if len(match) != 2 {
			t.Fatalf("%s: missing PDF page count", status)
		}
		pages, err := strconv.Atoi(string(match[1]))
		if err != nil || pages < 2 || pages > 3 {
			t.Errorf("%s: expected 2–3 pages for 40 items, got %d", status, pages)
		}
		if got := bytes.Count(data, []byte("/URI (https://aumkeeper.com/#start)")); got != 1 {
			t.Errorf("%s: want one AumKeeper trial link, got %d", status, got)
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
	if data, err := renderInvoice(currency.Locale{}, "Rivera Coffee", inv, day("2026-12-07")); err != nil || !bytes.HasPrefix(data, []byte("%PDF-")) {
		t.Fatalf("partly paid: %v", err)
	}
	if got := fileSlug(CustomerName(inv.Customer)); got == "" {
		t.Error("file name should include the customer")
	}
}

func TestCustomerOutstanding(t *testing.T) {
	current := domain.Invoice{ID: 1, WorkspaceID: 7, Customer: domain.Customer{ID: 9}, Amount: 100, Status: domain.InvoiceStatusUnpaid}
	other := current
	other.ID = 2
	other.AmountPaid = 20
	foreign := other
	foreign.ID, foreign.WorkspaceID = 3, 8
	different := other
	different.ID, different.Customer.ID = 4, 10
	paid := other
	paid.ID, paid.Status = 5, domain.InvoiceStatusPaid
	void := other
	void.ID, void.Status = 6, domain.InvoiceStatusVoid
	got := customerOutstanding(current, []domain.Invoice{current, other, foreign, different, paid, void})
	if len(got) != 1 || got[0].ID != other.ID || got[0].Balance() != 80 {
		t.Fatalf("unexpected outstanding invoices: %+v", got)
	}
	current.Customer.ID = 0
	if got := customerOutstanding(current, []domain.Invoice{other}); len(got) != 0 {
		t.Fatal("unknown customer must not receive a statement")
	}
}
