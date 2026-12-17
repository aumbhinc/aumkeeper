package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The sample store is clearly labeled, not indexed, made up, and cannot
// take an order.
func TestSampleStorefront(t *testing.T) {
	rec := httptest.NewRecorder()
	NewSampleStorefrontHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/demo/store", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if rec.Header().Get("X-Robots-Tag") != "noindex" {
		t.Error("sample store must not be indexed")
	}
	body := rec.Body.String()
	for _, want := range []string{"<title>Sample: Corner Market (sample) | Online store</title>", `name="robots" content="noindex"`,
		"Sample store.", "isn't a real business, and nothing can be ordered here", `href="/#start"`,
		"Cold brew coffee", "$4.50", "Sold out", "Pickup details", "100 Example Street"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, unwanted := range []string{`action="/shop/sample/cart"`, `name="qty_`, "Back to store settings", "/shop/sample/photo/"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("sample store must not contain %q", unwanted)
		}
	}
}
