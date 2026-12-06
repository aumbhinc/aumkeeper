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
	"aumkeeper/internal/services"
)

// CustomersHandler serves the customer list (/customers) and the add
// customer form (/addcustomer).
type CustomersHandler struct {
	Renderer *render.Renderer
	Service  *services.CustomerService // nil when no database is configured
}

func NewCustomersHandler(r *render.Renderer, svc *services.CustomerService) *CustomersHandler {
	return &CustomersHandler{Renderer: r, Service: svc}
}

func (h *CustomersHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/customers" && r.Method == http.MethodGet:
		h.list(w, r)
	case r.URL.Path == "/addcustomer" && r.Method == http.MethodGet:
		h.renderForm(w, http.StatusOK, render.CustomerForm{}, nil)
	case r.URL.Path == "/addcustomer" && r.Method == http.MethodPost:
		h.add(w, r)
	case r.URL.Path == "/customers" || r.URL.Path == "/addcustomer":
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func (h *CustomersHandler) list(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{
		Title:       "Customers",
		Description: "People and companies you sell to",
		Page:        "customers",
	}
	view := &data.Customers

	if h.Service == nil {
		view.Unavailable = true
	} else if customers, err := h.Service.ListCustomers(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ ListCustomers error:", err)
		view.Unavailable = true
	} else {
		for _, c := range customers {
			view.Rows = append(view.Rows, customerRow(c))
		}
	}

	// ?added=<id> selects a just-created customer and confirms it.
	if id, err := strconv.Atoi(r.URL.Query().Get("added")); err == nil {
		for _, row := range view.Rows {
			if row.ID == id {
				view.SelectedID = id
				view.Notice = row.Name + " was added."
			}
		}
	}
	if view.SelectedID == 0 && len(view.Rows) > 0 {
		view.SelectedID = view.Rows[0].ID
	}

	h.Renderer.OK(w, "customers", data)
}

func (h *CustomersHandler) add(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Customers are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderForm(w, http.StatusBadRequest, render.CustomerForm{}, map[string]string{"form": "Invalid form submission."})
		return
	}

	form := render.CustomerForm{
		FirstName:   r.PostFormValue("firstName"),
		LastName:    r.PostFormValue("lastName"),
		Company:     r.PostFormValue("company"),
		Email:       r.PostFormValue("email"),
		PhoneNumber: r.PostFormValue("phoneNumber"),
		Street:      r.PostFormValue("street"),
		City:        r.PostFormValue("city"),
		State:       r.PostFormValue("state"),
		ZipCode:     r.PostFormValue("zipCode"),
		Notes:       r.PostFormValue("notes"),
	}

	created, err := h.Service.CreateCustomer(r.Context(), domain.Customer{
		WorkspaceID: workspaceID(r),
		FirstName:   form.FirstName,
		LastName:    form.LastName,
		Company:     form.Company,
		Email:       form.Email,
		PhoneNumber: form.PhoneNumber,
		Street:      form.Street,
		City:        form.City,
		State:       form.State,
		ZipCode:     form.ZipCode,
		Notes:       form.Notes,
	})
	var ce *services.CustomerError
	switch {
	case errors.As(err, &ce):
		h.renderForm(w, http.StatusUnprocessableEntity, form, map[string]string{ce.Field: ce.Msg})
		return
	case err != nil:
		log.Println("❌ CreateCustomer error:", err)
		h.renderForm(w, http.StatusInternalServerError, form, map[string]string{"form": "The customer could not be saved. Please try again."})
		return
	}

	log.Printf("✅ Customer created: id=%d", created.ID)
	http.Redirect(w, r, fmt.Sprintf("/customers?added=%d", created.ID), http.StatusSeeOther)
}

func (h *CustomersHandler) renderForm(w http.ResponseWriter, status int, form render.CustomerForm, errs map[string]string) {
	h.Renderer.RenderStatus(w, status, "addcustomer", &render.RenderData{
		Title:       "Add Customer",
		Description: "Add a person or company you sell to",
		Page:        "addcustomer",
		Errors:      errs,
		Customers:   render.CustomersView{Form: form},
	})
}

func customerRow(c domain.Customer) render.CustomerRow {
	// "Austin, Texas 78701", leaving out any empty part.
	cityLine := strings.TrimSpace(strings.Join(strings.Fields(c.State+" "+c.ZipCode), " "))
	if c.City != "" && cityLine != "" {
		cityLine = c.City + ", " + cityLine
	} else if c.City != "" {
		cityLine = c.City
	}
	var address []string
	for _, line := range []string{c.Street, cityLine} {
		if line != "" {
			address = append(address, line)
		}
	}

	return render.CustomerRow{
		ID:      c.ID,
		Name:    services.CustomerName(c),
		Company: c.Company,
		Email:   c.Email,
		Phone:   c.PhoneNumber,
		Address: strings.Join(address, "\n"),
		Notes:   c.Notes,
		Status:  c.Status,
		Since:   c.CreatedAt.Format("Jan 2, 2006"),
	}
}
