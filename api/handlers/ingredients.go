package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// ingredients serves /products/{id}/ingredients (#1529): what a
// made-to-order dish uses. Owners and administrators only, because it shows
// costs and decides what a sale posts to the books.
func (h *ProductsHandler) ingredients(w http.ResponseWriter, r *http.Request, id int) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !canPrice(r) {
		http.Error(w, "Only an owner or administrator can change what a dish uses.", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		h.showIngredients(w, r, id, http.StatusOK, "")
		return
	}
	ingredient, err := strconv.Atoi(r.PostFormValue("ingredient"))
	if err != nil {
		h.showIngredients(w, r, id, http.StatusUnprocessableEntity, "Choose an ingredient from the list.")
		return
	}
	units, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("units")))
	if err == nil && units == 0 && r.PostFormValue("remove") != "1" {
		err = services.ErrIngredientUnits
	}
	if r.PostFormValue("remove") == "1" {
		units, err = 0, nil
	}
	if err == nil {
		err = h.Ingredients.Set(r.Context(), workspaceID(r), id, ingredient, units, actor(r))
	}
	var bad *strconv.NumError
	switch {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("/products/%d/ingredients?msg=saved", id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrIngredientUnits), errors.As(err, &bad):
		h.showIngredients(w, r, id, http.StatusUnprocessableEntity, fmt.Sprintf("Enter how many one dish uses, as a whole number from 1 to %d.", domain.MaxIngredientUnits))
	case errors.Is(err, repository.ErrIngredientNoCost):
		h.showIngredients(w, r, id, http.StatusUnprocessableEntity, "That product has no cost yet. Set its cost, then add it here.")
	case errors.Is(err, repository.ErrIngredientUnusable):
		h.showIngredients(w, r, id, http.StatusUnprocessableEntity, "Choose an active product whose stock you track.")
	case errors.Is(err, repository.ErrNotDish):
		h.showIngredients(w, r, id, http.StatusUnprocessableEntity, "Only a made-to-order product can use ingredients.")
	case errors.Is(err, repository.ErrTooManyIngredients):
		h.showIngredients(w, r, id, http.StatusUnprocessableEntity, fmt.Sprintf("A dish can use up to %d ingredients.", domain.MaxDishIngredients))
	default:
		log.Println("❌ dish ingredients error:", err)
		h.showIngredients(w, r, id, http.StatusInternalServerError, "That didn't save. Please try again.")
	}
}

func (h *ProductsHandler) showIngredients(w http.ResponseWriter, r *http.Request, id, status int, problem string) {
	ws := workspaceID(r)
	p, err := h.ProductService.GetProduct(r.Context(), ws, id)
	if errors.Is(err, services.ErrProductNotFound) {
		http.NotFound(w, r)
		return
	}
	v := render.IngredientsView{DishID: id, Error: problem, Saved: status == http.StatusOK && r.URL.Query().Get("msg") == "saved"}
	if r.Method == http.MethodGet {
		v.Search = strings.TrimSpace(r.URL.Query().Get("q"))
	}
	var used, found []domain.DishIngredient
	if err == nil {
		v.Dish = p.Name
		if used, err = h.Ingredients.List(r.Context(), ws, id); err == nil && p.MadeToOrder {
			found, err = h.Ingredients.Find(r.Context(), ws, id, v.Search)
		}
	}
	if err != nil {
		log.Println("❌ dish ingredients error:", err)
		http.Error(w, "The ingredients could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	if !p.MadeToOrder && len(used) == 0 {
		// Nothing to show for a product that is sold from stock.
		http.Redirect(w, r, fmt.Sprintf("/products/%d", id), http.StatusSeeOther)
		return
	}
	v.Stocked = !p.MadeToOrder
	for _, d := range used {
		v.Used = append(v.Used, ingredientRow(d))
	}
	cents, known := ingredientsCost(used)
	v.Cost, v.HasCost = float64(cents)/100, known
	for _, d := range found {
		v.Matches = append(v.Matches, ingredientRow(d))
	}
	h.Renderer.RenderStatus(w, status, "ingredients", &render.RenderData{
		Title: "Ingredients", Page: "products", Account: accountFor(r), Ingredients: v,
	})
}

// ingredientsCost is what one dish costs at today's recorded costs, and
// whether every ingredient has one.
func ingredientsCost(used []domain.DishIngredient) (cents int64, known bool) {
	known = len(used) > 0
	for _, d := range used {
		cents += d.CostCents * int64(d.Units)
		known = known && d.CostCents > 0
	}
	return cents, known
}

func ingredientRow(d domain.DishIngredient) render.IngredientRow {
	return render.IngredientRow{
		ID: d.ProductID, Name: d.Name, SKU: d.SKU, Unit: d.Unit, Units: d.Units, Stock: d.Stock,
		Cost: float64(d.CostCents) / 100, Usable: d.Usable, Uncounted: d.Uncounted,
		// Costs are kept to the cent, so a unit under 25 cents can be off by
		// more than 2%.
		Tiny: d.CostCents > 0 && d.CostCents < 25,
	}
}
