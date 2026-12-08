package handlers

import (
	"log"
	"net/http"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type ProductsHandler struct {
	Renderer       *render.Renderer
	ProductService *services.ProductService // nil when no database is configured
}

func NewProductsHandler(r *render.Renderer, svc *services.ProductService) *ProductsHandler {
	return &ProductsHandler{Renderer: r, ProductService: svc}
}

func (h *ProductsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	data := &render.RenderData{
		Title:       "Products",
		Description: "Product catalog, pricing and stock",
		Page:        "products",
	}

	if h.ProductService == nil {
		data.ProductsUnavailable = true
	} else if products, err := h.ProductService.ListProducts(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ ListProducts error:", err)
		data.ProductsUnavailable = true
	} else {
		for _, p := range products {
			data.Products = append(data.Products, render.ProductRow{
				ID: p.ID, SKU: p.SKU, Name: p.Name, Category: p.Category,
				Unit: p.Unit, Price: p.Price, StockQuantity: p.StockQuantity,
				Status: p.Status, LowStock: p.NeedsReorder(),
			})
		}
	}

	h.Renderer.OK(w, "products", data)
}
