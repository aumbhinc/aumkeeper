package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// OrdersHandler serves the orders list (/orders), the add order form
// (/addorder) and status changes (POST /orders/{id}/status).
type OrdersHandler struct {
	Renderer  *render.Renderer
	Orders    *services.OrderService    // nil when no database is configured
	Customers *services.CustomerService // for the form's customer choices
	Products  *services.ProductService  // for the form's product choices
	Location  *time.Location            // for "today" in the form
}

func NewOrdersHandler(
	r *render.Renderer,
	orders *services.OrderService,
	customers *services.CustomerService,
	products *services.ProductService,
	loc *time.Location,
) *OrdersHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &OrdersHandler{Renderer: r, Orders: orders, Customers: customers, Products: products, Location: loc}
}

func (h *OrdersHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/orders" && r.Method == http.MethodGet:
		h.list(w, r)
	case r.URL.Path == "/addorder" && r.Method == http.MethodGet:
		form := render.OrderForm{OrderDate: time.Now().In(h.Location).Format(time.DateOnly)}
		// ?customer=<id> comes from a customer's "New order" button.
		form.CustomerID, _ = strconv.Atoi(r.URL.Query().Get("customer"))
		h.renderForm(w, r, http.StatusOK, form, nil)
	case r.URL.Path == "/addorder" && r.Method == http.MethodPost:
		h.add(w, r)
	case strings.HasPrefix(r.URL.Path, "/orders/") && strings.HasSuffix(r.URL.Path, "/status") && r.Method == http.MethodPost:
		h.setStatus(w, r)
	case r.URL.Path == "/orders" || r.URL.Path == "/addorder" || strings.HasSuffix(r.URL.Path, "/status"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (h *OrdersHandler) list(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "Orders", Description: "Customer orders", Page: "orders"}
	view := &data.Orders

	if h.Orders == nil {
		view.Unavailable = true
	} else if orders, err := h.Orders.ListOrders(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ ListOrders error:", err)
		view.Unavailable = true
	} else {
		for _, o := range orders {
			view.Rows = append(view.Rows, orderRow(o))
			switch o.Status {
			case domain.OrderStatusOpen:
				view.Open++
			case domain.OrderStatusFulfilled:
				view.Fulfilled++
			case domain.OrderStatusCancelled:
				view.Cancelled++
			}
		}
	}

	q := r.URL.Query()
	if id, err := strconv.Atoi(q.Get("id")); err == nil {
		for i, row := range view.Rows {
			if row.ID == id {
				view.SelectedID = id
				view.Rows[i].Selected = true
				switch q.Get("done") {
				case "added":
					view.Notice = row.Code + " was placed."
				case domain.OrderStatusFulfilled:
					view.Notice = row.Code + " was marked fulfilled."
				case domain.OrderStatusCancelled:
					view.Notice = row.Code + " was cancelled and its stock put back."
				}
			}
		}
	}
	switch q.Get("error") {
	case "status":
		view.Error = "Only open orders can be fulfilled or cancelled."
	case "invoiced":
		view.Error = "This order has an invoice. Void the invoice before cancelling the order."
	case "cancelled":
		view.Error = "A cancelled order cannot be invoiced."
	}
	// No order opens unless asked for: on a phone the card is a sheet
	// over the list. Wide screens show the first one from script.

	h.Renderer.OK(w, "orders", data)
}

func (h *OrdersHandler) add(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderForm(w, r, http.StatusBadRequest, render.OrderForm{}, map[string]string{"form": "Invalid form submission."})
		return
	}

	form := render.OrderForm{
		OrderDate: strings.TrimSpace(r.PostFormValue("orderDate")),
		Notes:     r.PostFormValue("notes"),
	}
	form.CustomerID, _ = strconv.Atoi(r.PostFormValue("customer"))

	errs := map[string]string{}
	order := domain.Order{WorkspaceID: workspaceID(r), CustomerID: form.CustomerID, Notes: form.Notes}

	productIDs, quantities := r.PostForm["product"], r.PostForm["quantity"]
	for i, p := range productIDs {
		qty := ""
		if i < len(quantities) {
			qty = strings.TrimSpace(quantities[i])
		}
		id, _ := strconv.Atoi(p)
		if id <= 0 && qty == "" {
			continue // blank row
		}
		form.Lines = append(form.Lines, render.OrderLine{ProductID: id, Quantity: qty})
		n, err := strconv.Atoi(qty)
		if err != nil {
			errs["items"] = "Enter each quantity as a whole number, such as 3."
			continue
		}
		order.Items = append(order.Items, domain.OrderItem{ProductID: id, Quantity: n})
	}

	if form.OrderDate != "" {
		d, err := time.Parse(time.DateOnly, form.OrderDate)
		if err != nil {
			errs["orderDate"] = "Enter a date such as 2026-12-06."
		}
		order.OrderDate = d
	}

	if len(errs) > 0 {
		h.renderForm(w, r, http.StatusUnprocessableEntity, form, errs)
		return
	}

	created, err := h.Orders.CreateOrder(r.Context(), order)
	var fe *services.FieldError
	switch {
	case errors.As(err, &fe):
		h.renderForm(w, r, http.StatusUnprocessableEntity, form, map[string]string{fe.Field: fe.Msg})
		return
	case err != nil:
		log.Println("❌ CreateOrder error:", err)
		h.renderForm(w, r, http.StatusInternalServerError, form, map[string]string{"form": "The order could not be saved. Please try again."})
		return
	}

	log.Printf("✅ Order created: id=%d %s", created.ID, created.Code())
	http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&done=added", created.ID), http.StatusSeeOther)
}

func (h *OrdersHandler) setStatus(w http.ResponseWriter, r *http.Request) {
	if h.Orders == nil {
		http.Error(w, "Orders are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	id, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/orders/"), "/status"))
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	status := r.PostFormValue("status")

	err = h.Orders.SetOrderStatus(r.Context(), workspaceID(r), id, status)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, services.ErrOrderStatus):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=status", id), http.StatusSeeOther)
	case errors.Is(err, services.ErrOrderInvoiced):
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&error=invoiced", id), http.StatusSeeOther)
	case err != nil:
		log.Println("❌ SetOrderStatus error:", err)
		http.Error(w, "The order could not be updated. Please try again.", http.StatusInternalServerError)
	default:
		http.Redirect(w, r, fmt.Sprintf("/orders?id=%d&done=%s", id, status), http.StatusSeeOther)
	}
}

func (h *OrdersHandler) renderForm(w http.ResponseWriter, r *http.Request, status int, form render.OrderForm, errs map[string]string) {
	data := &render.RenderData{
		Title:       "New Order",
		Description: "Place an order for a customer",
		Page:        "addorder",
		Errors:      errs,
	}
	view := &data.Orders
	view.Form = form
	for len(view.Form.Lines) < 3 {
		view.Form.Lines = append(view.Form.Lines, render.OrderLine{})
	}

	ws := workspaceID(r)
	if h.Customers == nil || h.Products == nil {
		view.Unavailable = true
	} else {
		customers, err := h.Customers.ListCustomers(r.Context(), ws)
		if err != nil {
			log.Println("❌ ListCustomers error:", err)
			view.Unavailable = true
		}
		for _, c := range customers {
			// Inactive customers can't get new orders.
			if c.Status == domain.CustomerInactive {
				continue
			}
			name := services.CustomerName(c)
			var sub []string
			for _, s := range []string{c.Company, c.Email, c.PhoneNumber} {
				if s != "" && s != name {
					sub = append(sub, s)
				}
			}
			view.Customers = append(view.Customers, render.OrderOption{
				ID: c.ID, Label: name, Name: name, Sub: strings.Join(sub, " · "),
				Search: strings.ToLower(strings.Join([]string{name, c.Company, c.Email, c.PhoneNumber}, " ")),
			})
		}
		products, err := h.Products.ListProducts(r.Context(), ws)
		if err != nil {
			log.Println("❌ ListProducts error:", err)
			view.Unavailable = true
		}
		for _, p := range products {
			if p.Status != domain.ProductStatusActive {
				continue
			}
			view.Products = append(view.Products, render.OrderOption{
				ID: p.ID, Label: p.Name + " (" + p.SKU + ")", Price: p.Price, Stock: p.StockQuantity,
				Name: p.Name, Sub: p.SKU, Category: p.Category, Thumb: productThumbURL(p),
				Search: strings.ToLower(p.Name + " " + p.SKU + " " + p.Category),
			})
		}
		sort.SliceStable(view.Customers, func(i, j int) bool {
			return strings.ToLower(view.Customers[i].Name) < strings.ToLower(view.Customers[j].Name)
		})
		seen := map[string]bool{}
		for _, p := range view.Products {
			if p.Category != "" && !seen[p.Category] {
				seen[p.Category] = true
				view.Categories = append(view.Categories, p.Category)
			}
		}
		sort.Strings(view.Categories)
	}

	h.Renderer.RenderStatus(w, status, "addorder", data)
}

func orderRow(o domain.Order) render.OrderRow {
	row := render.OrderRow{
		ID:          o.ID,
		Code:        o.Code(),
		Customer:    o.CustomerName,
		Date:        o.OrderDate.Format("Jan 2, 2006"),
		Status:      o.Status,
		StatusLabel: orderStatusLabel(o.Status),
		Total:       o.Total,
		Notes:       o.Notes,
		Open:        o.Status == domain.OrderStatusOpen,
	}
	if o.InvoiceID != 0 {
		row.InvoiceID = o.InvoiceID
		row.InvoiceCode = domain.Invoice{Number: o.InvoiceNumber}.Code()
	}
	for _, it := range o.Items {
		row.ItemCount += it.Quantity
		row.Items = append(row.Items, render.OrderItemRow{
			SKU: it.SKU, Name: it.Name, Quantity: it.Quantity, UnitPrice: it.UnitPrice, LineTotal: it.LineTotal,
		})
	}
	return row
}
