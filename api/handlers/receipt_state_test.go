package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

func TestPaymentState(t *testing.T) {
	cases := []struct {
		name        string
		total, paid float64
		state       string
		balance     float64
	}{
		{"paid in full", 42.13, 42.13, "paid", 0},
		{"overpaid cash is paid", 40, 45, "paid", 0},
		{"nothing owed", 0, 0, "paid", 0},
		{"partly paid", 40, 15, "partial", 25},
		{"unpaid", 40, 0, "unpaid", 40},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			state, balance := paymentState(c.total, c.paid)
			if state != c.state || balance != c.balance {
				t.Fatalf("paymentState(%v, %v) = %q, %v; want %q, %v", c.total, c.paid, state, balance, c.state, c.balance)
			}
		})
	}
}

func TestReceiptHeadlineFollowsPaymentState(t *testing.T) {
	r := featureRenderer(t)
	cases := []struct {
		name  string
		state string
		want  []string
		not   []string
	}{
		{"paid", "paid", []string{"Sale complete", "paid · "}, []string{"still due", "not paid"}},
		{"partial", "partial", []string{"ORD-0042 partly paid", "still due"}, []string{"Sale complete"}},
		{"unpaid", "unpaid", []string{"ORD-0042 placed, not paid", "due · "}, []string{"Sale complete", "paid · "}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data := &render.RenderData{Page: "receipt"}
			rc := &data.Orders.Receipt
			rc.Order = render.OrderRow{Code: "ORD-0042", Total: 40, Customer: "Walk-in customer",
				Items: []render.OrderItemRow{{ProductID: 7, Name: "Mug", Quantity: 1, UnitPrice: 40, LineTotal: 40}}}
			rc.PaymentState = c.state
			rc.Paid, rc.Balance = 15, 25
			rec := httptest.NewRecorder()
			r.OK(rec, "receipt", data)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d", rec.Code)
			}
			body := rec.Body.String()
			for _, w := range c.want {
				if !strings.Contains(body, w) {
					t.Errorf("missing %q", w)
				}
			}
			for _, w := range c.not {
				if strings.Contains(body, w) {
					t.Errorf("should not contain %q", w)
				}
			}
			if !strings.Contains(body, `href="/products/7#stock"`) {
				t.Error("missing stock link for the sold product")
			}
			if !strings.Contains(body, `href="/addorder"`) {
				t.Error("missing the way back to a new sale")
			}
		})
	}
}

// The receipt of a workspace's first order closes the first-sale path
// (#398) without claiming an unpaid order counts as a sale today.
func TestReceiptFirstSaleNote(t *testing.T) {
	r := featureRenderer(t)
	for _, c := range []struct {
		state string
		first bool
		want  string
		not   string
	}{
		{"paid", true, "It counts in today's sales", "until it's paid"},
		{"unpaid", true, "It is on your orders list until it's paid", "It counts in today's sales"},
		{"paid", false, "", "Your first sale is recorded"},
	} {
		data := &render.RenderData{Page: "receipt"}
		rc := &data.Orders.Receipt
		rc.Order = render.OrderRow{Code: "ORD-0001", Total: 10, Customer: "Walk-in customer",
			Items: []render.OrderItemRow{{ProductID: 3, Name: "Tea", Quantity: 1, UnitPrice: 10, LineTotal: 10}}}
		rc.PaymentState, rc.FirstSale = c.state, c.first
		rec := httptest.NewRecorder()
		r.OK(rec, "receipt", data)
		body := rec.Body.String()
		if c.want != "" && !strings.Contains(body, c.want) {
			t.Errorf("%s first=%v: missing %q", c.state, c.first, c.want)
		}
		if strings.Contains(body, c.not) {
			t.Errorf("%s first=%v: should not contain %q", c.state, c.first, c.not)
		}
		if c.first && !strings.Contains(body, `href="/dashboard"`) {
			t.Errorf("%s: first sale should link back to the dashboard", c.state)
		}
	}
}
