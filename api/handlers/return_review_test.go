package handlers

import (
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
)

// #447: the return review shows each item, whether it goes back to stock,
// the refund total, and what is still returnable before anything is recorded.
func TestReturnReviewShowsWhatWillHappen(t *testing.T) {
	data := &render.RenderData{Page: "receipt"}
	rc := &data.Orders.Receipt
	rc.Order = render.OrderRow{ID: 9, Code: "ORD-0009", Total: 11, Customer: "Walk-in customer"}
	rc.Paid = 11
	rc.ReturnToken = "tok"
	rc.ReturnItems = []render.ReceiptReturnItem{
		{ID: 1, Name: "Soda — 6-pack", Sold: 1, Returned: 1, Available: 0},
		{ID: 2, Name: "Soda", Sold: 2, Returned: 0, Available: 2},
	}

	// Before a review: what is left to return, per item.
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "receipt", data)
	body := rec.Body.String()
	for _, want := range []string{
		"Sold 1 · returned 1 earlier · can return 0",
		"Sold 2 · returned 0 earlier · can return 2",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("before review, missing %q", want)
		}
	}
	if strings.Contains(body, "Refund total") {
		t.Error("no refund total before a review")
	}

	// During a review: each item, its restock status, the total, and the
	// choice to record it.
	rc.Quote = &domain.SaleReversal{Kind: domain.SaleRefund, Reason: "Damaged on arrival", Token: "tok", Confirmation: "abc"}
	rc.QuoteLines = []render.ReturnLine{{Name: "Soda", Quantity: 1, Restock: false}, {Name: "Soda — 6-pack", Quantity: 1, Restock: true}}
	rc.QuoteTotal = 9.50
	rec = httptest.NewRecorder()
	featureRenderer(t).OK(rec, "receipt", data)
	body = rec.Body.String()
	for _, want := range []string{
		"Refund total", "$9.50",
		"1 × Soda: not put back in stock",
		"1 × Soda — 6-pack: back in stock",
		"Record refund",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("review missing %q", want)
		}
	}
}
