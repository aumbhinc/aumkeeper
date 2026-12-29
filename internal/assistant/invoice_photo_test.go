package assistant

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestCheckInvoicePhotoClean(t *testing.T) {
	d, err := CheckInvoicePhoto([]byte(`{
		"supplier": "Rivera Wholesale", "invoice_number": "INV-1042",
		"subtotal": "93.00", "total": "$100.44", "uncertain": [],
		"lines": [
			{"description": "Coffee beans 1kg", "quantity": 12, "pack_size": 0, "unit_cost": "6.50", "line_total": "78.00", "uncertain": []},
			{"description": "Green tea 12 x 50g", "quantity": 1, "pack_size": 12, "unit_cost": "15", "line_total": "15.00", "uncertain": []}
		]}`), Business{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Supplier != "Rivera Wholesale" || d.InvoiceNumber != "INV-1042" || len(d.Lines) != 2 {
		t.Fatalf("%+v", d)
	}
	if *d.Subtotal != 9300 || *d.Total != 10044 || *d.Lines[0].UnitCost != 650 || *d.Lines[1].UnitCost != 1500 || d.Lines[1].PackSize != 12 {
		t.Fatalf("amounts %+v", d)
	}
	if len(d.Problems) != 0 || len(d.Uncertain) != 0 || len(d.Lines[0].Uncertain) != 0 {
		t.Fatalf("expected nothing flagged: %+v", d)
	}
}

func TestCheckInvoicePhotoMismatchedLine(t *testing.T) {
	d, err := CheckInvoicePhoto([]byte(`{"supplier":"S","invoice_number":"","subtotal":"","total":"","uncertain":[],
		"lines":[{"description":"Beans","quantity":12,"pack_size":0,"unit_cost":"6.50","line_total":"68.00","uncertain":[]}]}`), Business{})
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Lines[0].Uncertain; !reflect.DeepEqual(got, []string{"quantity", "unit_cost", "line_total"}) {
		t.Fatalf("line flags %v", got)
	}
	if len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "$78.00") || !strings.Contains(d.Problems[0], "$68.00") {
		t.Fatalf("problems %v", d.Problems)
	}
}

func TestCheckInvoicePhotoMismatchedTotals(t *testing.T) {
	// Subtotal disagrees with the lines.
	d, err := CheckInvoicePhoto([]byte(`{"supplier":"S","invoice_number":"1","subtotal":"90.00","total":"","uncertain":[],
		"lines":[{"description":"Beans","quantity":2,"pack_size":0,"unit_cost":"50","line_total":"100","uncertain":[]}]}`), Business{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Uncertain, []string{"subtotal"}) || len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "subtotal") {
		t.Fatalf("%+v", d)
	}
	// No subtotal: the total is compared and tax is mentioned.
	d, err = CheckInvoicePhoto([]byte(`{"supplier":"S","invoice_number":"1","subtotal":"","total":"108.00","uncertain":[],
		"lines":[{"description":"Beans","quantity":2,"pack_size":0,"unit_cost":"50","line_total":"","uncertain":[]}]}`), Business{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Uncertain, []string{"total"}) || !strings.Contains(d.Problems[0], "tax") {
		t.Fatalf("%+v", d)
	}
}

func TestCheckInvoicePhotoBlurryFieldsFlagged(t *testing.T) {
	d, err := CheckInvoicePhoto([]byte(`{"supplier":"","invoice_number":"7","subtotal":"12,5O","total":"","uncertain":["invoice_number","bogus"],
		"lines":[{"description":"Milk","quantity":-3,"pack_size":99999,"unit_cost":"abc","line_total":"","uncertain":["description","made_up"]}]}`), Business{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Uncertain, []string{"supplier", "invoice_number", "subtotal"}) {
		t.Fatalf("header flags %v", d.Uncertain)
	}
	l := d.Lines[0]
	if l.Quantity != 0 || l.PackSize != 0 || l.UnitCost != nil {
		t.Fatalf("out-of-range values kept: %+v", l)
	}
	if !reflect.DeepEqual(l.Uncertain, []string{"description", "quantity", "pack_size", "unit_cost"}) {
		t.Fatalf("line flags %v", l.Uncertain)
	}
	if len(d.Problems) != 1 || !strings.Contains(d.Problems[0], "fill in") {
		t.Fatalf("problems %v", d.Problems)
	}
}

func TestCheckInvoicePhotoUnreadable(t *testing.T) {
	for name, raw := range map[string]string{
		"no lines":    `{"supplier":"","invoice_number":"","subtotal":"","total":"","uncertain":[],"lines":[]}`,
		"empty lines": `{"supplier":"","invoice_number":"","subtotal":"","total":"","uncertain":[],"lines":[{"description":"","quantity":0,"pack_size":0,"unit_cost":"","line_total":"","uncertain":[]}]}`,
	} {
		if _, err := CheckInvoicePhoto([]byte(raw), Business{}); !errors.Is(err, ErrUnreadable) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	if _, err := CheckInvoicePhoto([]byte(`not json`), Business{}); err == nil || errors.Is(err, ErrUnreadable) {
		t.Fatalf("garbled answer should be an error, not unreadable: %v", err)
	}
}

func TestCheckInvoicePhotoLineCap(t *testing.T) {
	type line struct {
		Description string   `json:"description"`
		Quantity    int      `json:"quantity"`
		PackSize    int      `json:"pack_size"`
		UnitCost    string   `json:"unit_cost"`
		LineTotal   string   `json:"line_total"`
		Uncertain   []string `json:"uncertain"`
	}
	lines := make([]line, maxPhotoLines+5)
	for i := range lines {
		lines[i] = line{Description: "Item", Quantity: 1, UnitCost: "1.00", LineTotal: "1.00", Uncertain: []string{}}
	}
	raw, _ := json.Marshal(map[string]any{"supplier": "S", "invoice_number": "", "subtotal": "", "total": "", "uncertain": []string{}, "lines": lines})
	d, err := CheckInvoicePhoto(raw, Business{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Lines) != maxPhotoLines || len(d.Problems) != 1 {
		t.Fatalf("lines %d problems %v", len(d.Lines), d.Problems)
	}
}

func TestCheckInvoicePhotoNeutralizesText(t *testing.T) {
	d, err := CheckInvoicePhoto([]byte(`{"supplier":"Acme\u0000\n Ltd","invoice_number":"","subtotal":"","total":"","uncertain":[],
		"lines":[{"description":"Tea\tbags","quantity":1,"pack_size":0,"unit_cost":"2","line_total":"2","uncertain":[]}]}`), Business{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Supplier != "Acme Ltd" || d.Lines[0].Description != "Tea bags" {
		t.Fatalf("%q %q", d.Supplier, d.Lines[0].Description)
	}
}

func TestInvoicePhotoSchemaRequiresEveryField(t *testing.T) {
	s := InvoicePhotoSchema(Business{})
	if len(s["required"].([]string)) != 7 || s["additionalProperties"] != false {
		t.Fatalf("%v", s)
	}
}

// A US business reads the sentences it always did: dollars with no
// thousands separators (#1342 must not change US text). Other currencies
// are written in their own form.
func TestInvoiceSentencesKeepTheirUSForm(t *testing.T) {
	raw := []byte(`{"supplier":"S","invoice_number":"1","subtotal":"2400.00","total":"","currency":"","uncertain":[],
		"lines":[{"description":"Beans","quantity":2,"pack_size":0,"unit_cost":"1234.50","line_total":"2400.00","uncertain":[]}]}`)
	d, err := CheckInvoicePhoto(raw, Business{Country: "US", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "Line 1: 2 × $1234.50 is $2469.00, but the line total reads $2400.00."; len(d.Problems) == 0 || d.Problems[0] != want {
		t.Fatalf("US problems %q, want first %q", d.Problems, want)
	}
	d, err = CheckInvoicePhoto([]byte(`{"supplier":"S","invoice_number":"1","subtotal":"2400.00","total":"","currency":"","uncertain":[],
		"lines":[{"description":"Beans","quantity":2,"pack_size":0,"unit_cost":"1234.50","line_total":"2469.00","uncertain":[]}]}`), Business{Country: "US", Currency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "The lines add up to $2469.00, but the subtotal reads $2400.00. A line may be missing or misread."; len(d.Problems) != 1 || d.Problems[0] != want {
		t.Fatalf("US problems %q, want %q", d.Problems, want)
	}
	m := InvoiceMatch{Name: "Beans", Price: 1234.5, Flags: []string{FlagBelowCost}}
	if got := matchCheck(m, Business{Currency: "USD"}.money()); got != "This cost is at or above the $1234.50 retail price of Beans." {
		t.Fatalf("US match check %q", got)
	}
	if got := matchCheck(m, Business{Currency: "NPR"}.money()); !strings.Contains(got, "Rs 1,234.50") {
		t.Fatalf("NPR match check %q", got)
	}
	d, err = CheckInvoicePhoto(raw, Business{Country: "NP", Currency: "NPR"})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Problems) == 0 || !strings.Contains(d.Problems[0], "Rs 2,469.00") {
		t.Fatalf("NPR problems %q", d.Problems)
	}
}
