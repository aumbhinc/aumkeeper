package handlers

import (
	"fmt"
	"net/http"
	"strconv"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// repeatOrder fills the sale form from an earlier order (?repeat=ID), so a
// returning customer can reorder without retyping. Prices are today's and
// discounts are not copied. Nothing is charged or taken from stock until
// the sale is confirmed on the form as usual.
//
// It returns the form with its lines, and one note per thing that changed:
// an item no longer sold, a customer who can't take orders, or short stock.
func (h *OrdersHandler) repeatOrder(r *http.Request, form render.OrderForm) (render.OrderForm, []string) {
	id, _ := strconv.Atoi(r.URL.Query().Get("repeat"))
	if id <= 0 || h.Orders == nil {
		return form, nil
	}
	ctx := r.Context()
	ws := workspaceID(r)
	order, err := h.Orders.GetOrder(ctx, ws, id)
	if err != nil {
		return form, []string{"That order could not be found, so the sale is empty."}
	}
	notes := []string{fmt.Sprintf("Repeated ORD-%04d. Prices are today's; the old discounts were not copied.", order.Number)}

	if h.Customers != nil && order.CustomerID > 0 {
		c, err := h.Customers.GetCustomer(ctx, ws, order.CustomerID)
		switch {
		case err != nil:
			notes = append(notes, "The customer on that order could not be found. Choose one.")
		case c.WalkIn:
			form.WalkIn, form.CustomerID = true, 0
		case c.Status == domain.CustomerInactive:
			notes = append(notes, "That customer is inactive, so choose another before confirming.")
		default:
			form.WalkIn, form.CustomerID = false, c.ID
		}
	}

	if h.Products == nil {
		return form, notes
	}
	ids := []int{}
	for _, it := range order.Items {
		ids = append(ids, it.ProductID)
	}
	products, _, err := h.Products.SearchProducts(ctx, ws, repository.ProductQuery{IDs: ids})
	if err != nil {
		return form, append(notes, "Products could not be loaded, so the items were not repeated.")
	}
	byID := map[int]domain.Product{}
	for _, p := range products {
		if p.Status == domain.ProductStatusActive {
			byID[p.ID] = p
		}
	}
	var lines []render.OrderLine
	for _, it := range order.Items {
		qty := it.Quantity - it.Reversed
		if qty <= 0 {
			continue // already reversed in full
		}
		p, ok := byID[it.ProductID]
		if !ok {
			notes = append(notes, fmt.Sprintf("%s is no longer sold and was left out.", itemLabel(it)))
			continue
		}
		units := 1
		if it.PackID != 0 {
			pack, found := packByID(p, it.PackID)
			if !found {
				notes = append(notes, fmt.Sprintf("The %s pack of %s is no longer sold and was left out.", it.PackName, p.Name))
				continue
			}
			units = pack.Units
		}
		if need := qty * units; need > p.StockQuantity {
			notes = append(notes, fmt.Sprintf("Only %d of %s in stock; lower the quantity before confirming.", p.StockQuantity, p.Name))
		}
		lines = append(lines, render.OrderLine{ProductID: p.ID, PackID: it.PackID, Quantity: strconv.Itoa(qty)})
	}
	if len(lines) > 0 {
		form.Lines = lines
	}
	return form, notes
}

func itemLabel(it domain.OrderItem) string {
	if it.Name != "" {
		return it.Name
	}
	return "An item"
}

func packByID(p domain.Product, id int) (domain.Pack, bool) {
	for _, pk := range p.Packs {
		if pk.ID == id && pk.Active {
			return pk, true
		}
	}
	return domain.Pack{}, false
}
