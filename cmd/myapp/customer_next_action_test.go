package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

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
