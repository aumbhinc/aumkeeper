package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// The restock view shows each product's reorder level and says how many
// active products have no level (so they never appear in it).
func TestProductsRestockShowsThresholdAndUntracked(t *testing.T) {
	r := render.NewRenderer(loadTemplates(t), false)
	rec := httptest.NewRecorder()
	r.OK(rec, "products", &render.RenderData{
		Products: []render.ProductRow{
			{ID: 1, Name: "Tea", SKU: "T", Status: "active", StockQuantity: 0, ReorderLevel: 5, LowStock: true, OutOfStock: true},
			{ID: 2, Name: "Jam", SKU: "J", Status: "active", StockQuantity: 3, ReorderLevel: 5, LowStock: true},
			{ID: 3, Name: "Mug", SKU: "M", Status: "active", StockQuantity: 9},
		},
		ProductsSummary: render.ProductsSummary{Total: 3, Active: 3, LowStock: 2, OutOfStock: 1, NoReorderLevel: 1},
	})
	body := rec.Body.String()
	for _, want := range []string{"3 left", "reorder at 5", "Out of stock", `id="restock-note"`,
		"1 active product has no reorder level"} {
		if !strings.Contains(body, want) {
			t.Errorf("products page missing %q", want)
		}
	}
}
