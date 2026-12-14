package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// Each recent order says what was paid and is still due on its invoice,
// and links refunds and voids to the receipt that records them.
func TestCustomerOrderPaymentsAndReturns(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	r.OK(rec, "customers", &render.RenderData{Customers: render.CustomersView{
		Active: 1, Owing: 1,
		Rows: []render.CustomerRow{{ID: 1, Name: "Ann Owes", Status: "active", Orders: 3, Unpaid: 15.98, UnpaidCount: 1,
			NextInvoiceID: 9, NextInvoiceCode: "INV-0009", NextInvoiceBalance: 15.98,
			Recent: []render.CustomerOrderRow{
				{ID: 31, Code: "SO-0031", Status: "fulfilled", Total: 25.98, InvoiceID: 9, InvoiceCode: "INV-0009", InvoiceStatus: "unpaid", InvoicePaid: 10, InvoiceDue: 15.98},
				{ID: 30, Code: "SO-0030", Status: "fulfilled", Total: 10.83, InvoiceID: 8, InvoiceCode: "INV-0008", InvoiceStatus: "paid", Returned: 5.41},
				{ID: 29, Code: "SO-0029", Status: "fulfilled", Total: 4.33, InvoiceID: 7, InvoiceCode: "INV-0007", InvoiceStatus: "paid", Returned: 4.33, Voided: true},
			}}},
	}})
	body := rec.Body.String()
	for _, want := range []string{
		`$10.00</span> paid, <span class="num">$15.98</span> due`,
		`href="/orders/30/receipt">Returned · <span class="num">$5.41</span> refunded`,
		`href="/orders/29/receipt">Voided · <span class="num">$4.33</span> reversed`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("customer sheet missing %q", want)
		}
	}
	if strings.Count(body, " paid, ") != 1 {
		t.Error("only the partly paid invoice should show paid and due amounts")
	}
	if strings.Contains(body, `href="/orders/31/receipt"`) {
		t.Error("an order with no refund should not link a refund")
	}
}

// A customer who owes money gets "Collect" as the main action, pointing at
// the oldest unpaid invoice; one who owes nothing gets "New order".
func TestCustomerNextAction(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	r.OK(rec, "customers", &render.RenderData{Customers: render.CustomersView{
		Active: 2, Owing: 1,
		Rows: []render.CustomerRow{
			{ID: 1, Name: "Ann Owes", Status: "active", Orders: 2, Unpaid: 15.98, UnpaidCount: 1,
				NextInvoiceID: 9, NextInvoiceCode: "INV-0009", NextInvoiceBalance: 15.98},
			{ID: 2, Name: "Bo Paid", Status: "active", Orders: 1},
		},
	}})
	body := rec.Body.String()
	for _, want := range []string{`href="/invoices?id=9"`, "Collect $15.98 on invoice INV-0009", `href="/addorder?customer=1"`, `href="/addorder?customer=2"`} {
		if !strings.Contains(body, want) {
			t.Errorf("customers page missing %q", want)
		}
	}
	if strings.Count(body, "Collect $") != 1 {
		t.Error("only the customer who owes should get a Collect action")
	}
}
