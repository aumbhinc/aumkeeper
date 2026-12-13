package handlers

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

type AddProductHandler struct {
	PhotoAI        bool
	Renderer       *render.Renderer
	ProductService *services.ProductService
}

func NewAddProductHandler(r *render.Renderer, svc *services.ProductService) *AddProductHandler {
	return &AddProductHandler{Renderer: r, ProductService: svc}
}

func (h *AddProductHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {

	case http.MethodGet:
		h.render(w, r, http.StatusOK, render.ProductFormData{Unit: "each", Status: domain.ProductStatusActive}, nil)

	case http.MethodPost:
		// The form is multipart (it can carry a picture); a plain form
		// without a picture is accepted too.
		var imageData []byte
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			data, reason := readUploadedImage(w, r)
			switch reason {
			case "":
				imageData = data
			case "image-large":
				h.render(w, r, http.StatusRequestEntityTooLarge, render.ProductFormData{Unit: "each", Status: domain.ProductStatusActive},
					map[string]string{"form": "That picture is too large.", "image": "Pictures can be up to 5 MB. Choose a smaller one."})
				return
			}
			if r.MultipartForm == nil {
				h.render(w, r, http.StatusBadRequest, render.ProductFormData{}, map[string]string{"form": "Invalid form submission"})
				return
			}
		} else if err := r.ParseForm(); err != nil {
			h.render(w, r, http.StatusBadRequest, render.ProductFormData{}, map[string]string{"form": "Invalid form submission"})
			return
		}

		form := render.ProductFormData{
			SKU:            r.FormValue("sku"),
			Name:           r.FormValue("name"),
			Brand:          r.FormValue("brand"),
			Barcodes:       r.FormValue("barcodes"),
			WholesalePrice: strings.TrimSpace(r.FormValue("wholesalePrice")),
			Description:    r.FormValue("description"),
			Category:       r.FormValue("category"),
			Unit:           r.FormValue("unit"),
			Price:          strings.TrimSpace(r.FormValue("price")),
			Cost:           strings.TrimSpace(r.FormValue("cost")),
			StockQuantity:  strings.TrimSpace(r.FormValue("stockQuantity")),
			ReorderLevel:   strings.TrimSpace(r.FormValue("reorderLevel")),
			Status:         r.FormValue("status"),
		}

		product, fieldErrs := productFromForm(form)
		fromSale := r.URL.Query().Get("next") == "order"
		if fromSale {
			if form.Price == "" {
				fieldErrs["price"] = "Enter the selling price, including 0.00 for a free item."
			}
			if product.StockQuantity == 0 && fieldErrs["stockQuantity"] == "" {
				fieldErrs["stockQuantity"] = "Enter at least 1 in stock to sell this product."
			}
			product.Status = domain.ProductStatusActive
		}
		if imageData != nil {
			if _, err := services.CheckProductImage(imageData); err != nil {
				fieldErrs["image"] = err.Error()
			}
		}
		if belowCost(product.Price, product.Cost) && r.FormValue("confirmBelowCost") != "1" {
			fieldErrs["confirmBelowCost"] = belowCostMsg
		}
		if len(fieldErrs) > 0 {
			fieldErrs["form"] = "Please fix the highlighted fields."
			h.render(w, r, http.StatusUnprocessableEntity, form, fieldErrs)
			return
		}

		if h.ProductService == nil {
			http.Error(w, "Products are unavailable right now.", http.StatusServiceUnavailable)
			return
		}
		product.WorkspaceID = workspaceID(r)
		created, err := h.ProductService.CreateProductAs(r.Context(), product, actor(r))
		if err != nil {
			var invalid services.ProductErrors
			if errors.As(err, &invalid) {
				invalid["form"] = "Please fix the highlighted fields."
				h.render(w, r, http.StatusUnprocessableEntity, form, invalid)
				return
			}
			status := http.StatusInternalServerError
			msg := "Could not save the product. Please try again."
			if errors.Is(err, services.ErrInvalidInput) {
				status = http.StatusUnprocessableEntity
				msg = strings.TrimPrefix(err.Error(), services.ErrInvalidInput.Error()+": ")
			} else {
				log.Println("❌ ProductService.CreateProduct error:", err)
			}
			h.render(w, r, status, form, map[string]string{"form": msg})
			return
		}

		log.Printf("✅ Product created: id=%d sku=%s", created.ID, created.SKU)
		destination := "/products?msg=added"
		if fromSale {
			destination = "/addorder?product=" + strconv.Itoa(created.ID)
		}
		if imageData != nil {
			if _, err := h.ProductService.SetProductImage(r.Context(), created.WorkspaceID, created.ID, imageData); err != nil {
				log.Println("❌ SetProductImage error:", err)
				http.Redirect(w, r, destination+"&error=image-type", http.StatusSeeOther)
				return
			}
		}
		http.Redirect(w, r, destination, http.StatusSeeOther)

	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

// productFromForm converts the form strings into a Product. Numbers that do
// not parse are reported per field rather than silently treated as 0.
func productFromForm(f render.ProductFormData) (domain.Product, map[string]string) {
	errs := map[string]string{}
	p := domain.Product{
		SKU: f.SKU, Name: f.Name, Brand: f.Brand, Description: f.Description,
		Category: f.Category, Unit: f.Unit, Status: f.Status, Barcodes: []string{f.Barcodes},
	}

	money := func(field, v string) float64 {
		if v == "" {
			return 0
		}
		n, err := strconv.ParseFloat(strings.TrimPrefix(v, "$"), 64)
		if err != nil {
			errs[field] = "Enter an amount such as 12.50"
		}
		return n
	}
	count := func(field, v string) int {
		if v == "" {
			return 0
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs[field] = "Enter a whole number"
		}
		return n
	}

	p.Price = money("price", f.Price)
	p.Cost = money("cost", f.Cost)
	if f.WholesalePrice != "" {
		w := money("wholesalePrice", f.WholesalePrice)
		p.WholesalePrice = &w
	}
	p.StockQuantity = count("stockQuantity", f.StockQuantity)
	p.ReorderLevel = count("reorderLevel", f.ReorderLevel)
	return p, errs
}

func (h *AddProductHandler) render(w http.ResponseWriter, r *http.Request, status int, form render.ProductFormData, errs map[string]string) {
	h.Renderer.RenderStatus(w, status, "addproduct", &render.RenderData{
		Account:         accountFor(r),
		Title:           "Add Product",
		Description:     "Create a catalog item",
		Page:            "addproduct",
		ProductForm:     form,
		ProductFromSale: r.URL.Query().Get("next") == "order",
		ProductPhotoAI:  h.PhotoAI && canDraftPhoto(r),
		Errors:          errs,
	})
}
