package services

import (
	"bytes"
	"compress/zlib"
	"context"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

const (
	letterBox = "/MediaBox [0 0 612.00 792.00]"
	a4Box     = "/MediaBox [0 0 595.28 841.89]"
)

var pdfString = regexp.MustCompile(`\(((?:\\.|[^\\)])*)\) ?Tj`)

// pdfText is the text a PDF's pages draw, one string per line.
func pdfText(t *testing.T, data []byte) string {
	t.Helper()
	var out strings.Builder
	for _, m := range regexp.MustCompile(`(?s)stream\n(.*?)\nendstream`).FindAllSubmatch(data, -1) {
		r, err := zlib.NewReader(bytes.NewReader(m[1]))
		if err != nil {
			continue
		}
		page, _ := io.ReadAll(r)
		for _, s := range pdfString.FindAllSubmatch(page, -1) {
			out.WriteString(strings.NewReplacer(`\(`, "(", `\)`, ")", `\\`, `\`).Replace(string(s[1])) + "\n")
		}
	}
	return out.String()
}

// saveSample keeps a test PDF for looking at, when PDF_SAMPLE_DIR is set.
func saveSample(t *testing.T, name string, data []byte) {
	t.Helper()
	if dir := os.Getenv("PDF_SAMPLE_DIR"); dir != "" {
		if err := os.WriteFile(dir+"/"+name, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type localeRepo struct {
	fakeInvoiceRepo
	country, code string
	taxNumber     string
	list          []domain.Invoice
}

func (r *localeRepo) Locale(context.Context, int) (string, string, error) {
	return r.country, r.code, nil
}
func (r *localeRepo) List(context.Context, int, int, ...int) ([]domain.Invoice, error) {
	out := append([]domain.Invoice(nil), r.list...)
	for i := range out {
		out[i].Tax = currency.TaxFor(r.country, "", r.taxNumber)
	}
	return out, nil
}

// The invoice PDF names the tax and prints the seller's number when there is
// one. A US invoice with no number says nothing new (#1339).
func TestInvoicePDFTax(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	inv := domain.Invoice{ID: 7, WorkspaceID: 1, Number: 7, IssueDate: day, DueDate: day, Status: domain.InvoiceStatusUnpaid, Amount: 113,
		Order: domain.Order{Number: 12, Subtotal: 100, Tax: 13, TaxRate: 13, Items: []domain.OrderItem{{SKU: "T", Name: "Tea", Quantity: 1, UnitPrice: 100, LineTotal: 100}}}}
	text := func(country, code, number string) string {
		t.Helper()
		s := NewInvoiceService(&localeRepo{country: country, code: code, taxNumber: number, list: []domain.Invoice{inv}}, nil)
		doc, err := s.InvoicePDF(context.Background(), 1, 7, "Himal Traders")
		if err != nil {
			t.Fatal(err)
		}
		saveSample(t, "invoice-tax-"+country+".pdf", doc.PDF)
		return pdfText(t, doc.PDF)
	}
	if got := text("NP", "NPR", "301234567"); !strings.Contains(got, "PAN/VAT no. 301234567") || !strings.Contains(got, "VAT (13%)") || strings.Contains(got, "Sales tax") {
		t.Errorf("Nepal invoice:\n%s", got)
	}
	// Tax inside the price follows the total it is part of, with what is
	// left before it, and is not listed as if it were added.
	added := inv
	inv.Order.Subtotal, inv.Order.Total, inv.Order.TaxInclusive = 113, 113, true
	if got := text("NP", "NPR", "301234567"); !strings.Contains(got, "Includes VAT (13%)\nRs 13.00\nAmount before VAT\nRs 100.00") || strings.Contains(got, "Subtotal") {
		t.Errorf("inclusive invoice:\n%s", got)
	}
	inv = added
	if got := text("US", "USD", ""); !strings.Contains(got, "Sales tax (13%)") || strings.Contains(got, "registration") || strings.Contains(got, "VAT") {
		t.Errorf("US invoice:\n%s", got)
	}
	// A sale with no tax whose price dropped by the tax: a line of its own,
	// apart from the discount given.
	o := &inv.Order
	o.Tax, o.TaxRate, o.TaxInclusive, o.Subtotal, o.Discount, o.TaxRemoved, o.Total, inv.Amount = 0, 0, true, 123, 23, 13, 100, 100
	if got := text("NP", "NPR", ""); !strings.Contains(got, "Discount\n-Rs 10.00\nVAT removed\n-Rs 13.00\nTotal\nRs 100.00") {
		t.Errorf("tax removed: %q", got)
	}
}

func TestInvoicePDFCurrency(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	inv := domain.Invoice{
		ID: 7, WorkspaceID: 1, Number: 7, IssueDate: day, DueDate: day, Status: domain.InvoiceStatusUnpaid,
		Amount: 123456.5, AmountPaid: 23456.5,
		Customer: domain.Customer{ID: 3, FirstName: "Asha", LastName: "Shrestha", City: "Kathmandu"},
		Order: domain.Order{Number: 12, Subtotal: 110000, Discount: 747.35, Tax: 14203.85, TaxRate: 13,
			Items: []domain.OrderItem{{SKU: "RICE", Name: "Basmati rice, 25 kg", Quantity: 40, UnitPrice: 2750, LineTotal: 110000}}},
		Payments: []domain.InvoicePayment{{PaidOn: day, Amount: 23456.5, Method: domain.PayCash}},
	}
	// A second open invoice as large as the column allows, for the statement page.
	big := inv
	big.ID, big.Number, big.Amount, big.AmountPaid, big.Payments = 8, 8, 9999999999.99, 0, nil
	big.Order.Items = []domain.OrderItem{{SKU: "BIG", Name: "A very long product name that has to be shortened to fit", Quantity: 1000, UnitPrice: 9999999.99, LineTotal: 9999999999.99}}
	big.Order.Subtotal, big.Order.Discount, big.Order.Tax = 9999999999.99, 0, 0

	render := func(t *testing.T, country, code string, id int) ([]byte, string) {
		t.Helper()
		s := NewInvoiceService(&localeRepo{country: country, code: code, list: []domain.Invoice{inv, big}}, nil)
		doc, err := s.InvoicePDF(context.Background(), 1, id, "Himal Traders")
		if err != nil {
			t.Fatal(err)
		}
		return doc.PDF, pdfText(t, doc.PDF)
	}

	data, text := render(t, "NP", "NPR", 7)
	saveSample(t, "invoice-npr.pdf", data)
	for _, want := range []string{
		"Rs 2,750.00", "Rs 1,10,000.00", // unit price, line total and subtotal
		"-Rs 747.35", "Rs 14,203.85", "Rs 1,23,456.50", // discount, tax, total
		"-Rs 23,456.50", "Rs 1,00,000.00", // payment, balance
		"PARTLY PAID - Rs 23,456.50 received",
		"Rs 9,99,99,99,999.99", "Rs 10,00,00,99,999.99", // statement: other, and account total
	} {
		if !strings.Contains(text, want) {
			t.Errorf("NPR invoice lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "$") || strings.Count(text, "NPR") != 1 {
		t.Errorf("want no dollar sign and NPR once:\n%s", text)
	}
	if !bytes.Contains(data, []byte(a4Box)) || bytes.Contains(data, []byte(letterBox)) {
		t.Error("a Nepal invoice must be A4")
	}
	data, _ = render(t, "NP", "NPR", 8)
	saveSample(t, "invoice-npr-large.pdf", data)

	data, text = render(t, "US", "USD", 7)
	if !strings.Contains(text, "$123,456.50") || strings.Contains(text, "USD") || strings.Contains(text, "Currency") {
		t.Errorf("US dollar invoice changed:\n%s", text)
	}
	if !bytes.Contains(data, []byte(letterBox)) {
		t.Error("a US invoice must be Letter")
	}

	// A currency this version does not know is never printed as dollars.
	_, text = render(t, "US", "XYZ", 7)
	if strings.Contains(text, "$") || !strings.Contains(text, "XYZ 123,456.50") {
		t.Errorf("unknown currency:\n%s", text)
	}
}

func TestCatalogPDFCurrency(t *testing.T) {
	items := []domain.Product{{ID: 1, SKU: "A", Name: "Basmati rice", Unit: "25 kg sack", Price: 9999999.5, StockQuantity: 4}}
	for i := 2; i <= 8; i++ { // a second page
		items = append(items, domain.Product{ID: i, SKU: "B", Name: "Tea", Price: 123456.5})
	}
	opts := CatalogOptions{ShowStock: true, Locale: currency.Locale{Country: "NP", Currency: "NPR"}}
	data, err := renderCatalog("Himal Traders", opts, items, nil, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saveSample(t, "catalog-npr.pdf", data)
	text := pdfText(t, data)
	if !strings.Contains(text, "Rs 1,23,456.50") || !strings.Contains(text, "Rs 99,99,999.50 / 25 kg sack") {
		t.Errorf("NPR prices missing:\n%s", text)
	}
	if strings.Contains(text, "$") || strings.Count(text, "NPR") != 1 {
		t.Errorf("want no dollar sign and NPR once:\n%s", text)
	}
	if !bytes.Contains(data, []byte(a4Box)) {
		t.Error("a Nepal catalog must be A4")
	}
}
