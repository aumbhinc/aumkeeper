package handlers

// First product step (#1205, founder directive 20 Dec 2026): the onboarding
// journey is Open email → Business name → Product photo → Go Online →
// Share website. Right after the business is named, the owner snaps one
// thing they sell; the next screen is the Go Online card (#1192), so an
// owner never has to find "Online store" to get a website. Address, hours
// and everything else wait in the Later To-Do on that page.

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// FirstProductPath is the step after the business name.
const FirstProductPath = "/setup/first-product"

// afterFirstProduct is the Go Online card on the online store page.
const afterFirstProduct = "/online-store?first=1#go-online"

type firstProductView struct {
	Account      render.AccountBar
	BusinessName string
	Name, Price  string
	Error        string
}

// NewFirstProductHandler serves GET and POST FirstProductPath for owners
// and managers.
func NewFirstProductHandler(products *services.ProductService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 || acct.Workspace == nil {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		view := firstProductView{Account: accountBar(acct), BusinessName: acct.Workspace.Name}
		renderPage := func(status int) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(status)
			_ = commercePages.ExecuteTemplate(w, "first_product.html", view)
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			renderPage(http.StatusOK)
			return
		case http.MethodPost:
		default:
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if !httpsec.IsSameOrigin(r) {
			http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
			return
		}
		if products == nil {
			http.Error(w, "Products are unavailable right now.", http.StatusServiceUnavailable)
			return
		}
		// The photo is the point of this step but not a wall: a missing
		// photo still saves the product, and the owner adds one later.
		image, reason := readUploadedImage(w, r)
		if reason == "image-large" {
			view.Error = tooLargeImageMsg
			renderPage(http.StatusRequestEntityTooLarge)
			return
		}
		view.Name = strings.TrimSpace(r.FormValue("name"))
		view.Price = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(r.FormValue("price")), "$"))
		price := 0.0
		if view.Price != "" {
			p, err := strconv.ParseFloat(strings.ReplaceAll(view.Price, ",", ""), 64)
			if err != nil || p < 0 || p > 99999999 {
				view.Error = "Enter the price as a number, like 25 or 19.99, or leave it blank."
				renderPage(http.StatusUnprocessableEntity)
				return
			}
			price = p
		}
		if view.Name == "" {
			view.Error = "Name what's in the photo, like “Window glass” or “Glass repair”."
			renderPage(http.StatusUnprocessableEntity)
			return
		}
		if image != nil {
			if _, err := services.CheckProductImage(image); err != nil {
				view.Error = err.Error()
				renderPage(http.StatusUnprocessableEntity)
				return
			}
		}
		created, err := products.CreateProductAs(r.Context(), domain.Product{
			WorkspaceID: ws, Name: view.Name, Price: price, Status: domain.ProductStatusActive,
		}, actor(r))
		var invalid services.ProductErrors
		switch {
		case errors.As(err, &invalid):
			view.Error = "Check the name: keep it under 200 characters."
			renderPage(http.StatusUnprocessableEntity)
			return
		case err != nil:
			log.Printf("first product failed workspace=%d: %v", ws, err)
			view.Error = "That couldn't be saved just now. Please try again."
			renderPage(http.StatusServiceUnavailable)
			return
		}
		if image != nil {
			if _, err := products.SetProductImage(r.Context(), ws, created.ID, image); err != nil {
				log.Printf("first product photo failed workspace=%d product=%d: %v", ws, created.ID, err)
			}
		}
		log.Printf("growth_event=first_product_added workspace_id=%d photo=%t priced=%t", ws, image != nil, price > 0)
		http.Redirect(w, r, afterFirstProduct, http.StatusSeeOther)
	})
}
