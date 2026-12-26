package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// maxCatalogMessage caps the note sent with a catalog.
const maxCatalogMessage = 1000

// CatalogHandler serves the product catalog page (/products/catalog), the
// PDF (/products/catalog.pdf) and emailing it to a customer
// (POST /products/catalog/send).
type CatalogHandler struct {
	Renderer  *render.Renderer
	Catalog   *services.CatalogService  // nil when no database is configured
	Customers *services.CustomerService // for the "send to" list
	Products  *services.ProductService  // for categories and counts
}

func NewCatalogHandler(r *render.Renderer, catalog *services.CatalogService, customers *services.CustomerService, products *services.ProductService) *CatalogHandler {
	return &CatalogHandler{Renderer: r, Catalog: catalog, Customers: customers, Products: products}
}

func (h *CatalogHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/products/catalog" && r.Method == http.MethodGet:
		q := r.URL.Query()
		view := render.CatalogView{ShowStock: q.Get("stock") == "1", IncludeOutOfStock: q.Get("outofstock") == "1", Category: q.Get("category")}
		view.CustomerID, _ = strconv.Atoi(q.Get("customer"))
		if id, err := strconv.Atoi(q.Get("sent")); err == nil && h.Customers != nil {
			if c, err := h.Customers.GetCustomer(r.Context(), workspaceID(r), id); err == nil {
				view.Notice = "The catalog was emailed to " + services.CustomerName(c) + " (" + c.Email + ")."
			}
		}
		h.render(w, r, http.StatusOK, view)
	case r.URL.Path == "/products/catalog.pdf" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.download(w, r)
	case r.URL.Path == "/products/catalog/send" && r.Method == http.MethodPost:
		h.send(w, r)
	case strings.HasPrefix(r.URL.Path, "/products/catalog"):
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	default:
		http.NotFound(w, r)
	}
}

func catalogOptions(v url.Values) services.CatalogOptions {
	return services.CatalogOptions{
		Category:          strings.TrimSpace(v.Get("category")),
		ShowStock:         v.Get("stock") == "1",
		IncludeOutOfStock: v.Get("outofstock") == "1",
	}
}

// locale is the signed-in workspace's country and currency.
func locale(r *http.Request) currency.Locale {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return currency.Locale{Country: acct.Workspace.Country, Currency: acct.Workspace.Currency}
	}
	return currency.Locale{}
}

// business is the workspace's name, for the catalog's title.
func business(r *http.Request) (name, email string) {
	acct, ok := AccountFrom(r.Context())
	if !ok {
		return "", ""
	}
	if acct.Workspace != nil {
		name = acct.Workspace.Name
	}
	return name, acct.User.Email
}

func (h *CatalogHandler) download(w http.ResponseWriter, r *http.Request) {
	if h.Catalog == nil {
		http.Error(w, "The catalog is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	name, _ := business(r)
	opts := catalogOptions(r.URL.Query())
	opts.Locale = locale(r)
	cat, err := h.Catalog.Build(r.Context(), workspaceID(r), name, opts)
	if errors.Is(err, services.ErrCatalogEmpty) {
		q := r.URL.Query()
		q.Set("error", "empty")
		http.Redirect(w, r, "/products/catalog?"+q.Encode(), http.StatusSeeOther)
		return
	}
	if err != nil {
		log.Println("❌ Build catalog error:", err)
		http.Error(w, "The catalog could not be made. Please try again.", http.StatusInternalServerError)
		return
	}
	disposition := "attachment"
	if r.URL.Query().Get("view") == "1" {
		disposition = "inline"
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "application/pdf")
	hdr.Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disposition, cat.FileName))
	hdr.Set("Content-Length", strconv.Itoa(len(cat.PDF)))
	hdr.Set("Cache-Control", "private, no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodHead {
		return
	}
	w.Write(cat.PDF)
}

func (h *CatalogHandler) send(w http.ResponseWriter, r *http.Request) {
	if h.Catalog == nil {
		http.Error(w, "The catalog is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	opts := catalogOptions(r.PostForm)
	opts.Locale = locale(r)
	view := render.CatalogView{
		Category: opts.Category, ShowStock: opts.ShowStock, IncludeOutOfStock: opts.IncludeOutOfStock,
		Message: r.PostFormValue("message"),
	}
	view.CustomerID, _ = strconv.Atoi(r.PostFormValue("customer"))

	switch {
	case view.CustomerID <= 0:
		view.Error = "Choose a customer to send the catalog to."
	case utf8.RuneCountInString(view.Message) > maxCatalogMessage:
		view.Error = fmt.Sprintf("Keep the message under %d characters.", maxCatalogMessage)
	}
	if view.Error != "" {
		h.render(w, r, http.StatusUnprocessableEntity, view)
		return
	}

	name, email := business(r)
	allowSlowSend(w)
	c, _, err := h.Catalog.Send(r.Context(), services.SendRequest{
		WorkspaceID: workspaceID(r), Business: name, ReplyTo: email,
		CustomerID: view.CustomerID, Message: view.Message, Options: opts,
	})
	status := http.StatusUnprocessableEntity
	switch {
	case err == nil:
		log.Printf("✅ Catalog emailed: workspace=%d customer=%d", workspaceID(r), c.ID)
		http.Redirect(w, r, fmt.Sprintf("/products/catalog?sent=%d", c.ID), http.StatusSeeOther)
		return
	case errors.Is(err, services.ErrCustomerNotFound):
		view.Error = "That customer was not found."
	case errors.Is(err, services.ErrNoCustomerEmail), errors.Is(err, services.ErrCustomerInactive),
		errors.Is(err, services.ErrCatalogEmpty), errors.Is(err, services.ErrCatalogTooLarge):
		view.Error = sentence(err.Error())
	case errors.Is(err, services.ErrCatalogRateLimit):
		status = http.StatusTooManyRequests
		view.Error = sentence(err.Error())
	case errors.Is(err, services.ErrCatalogMailOff):
		status = http.StatusServiceUnavailable
		view.Error = "Email isn't set up yet, so the catalog couldn't be sent. You can download it and attach it to your own email."
	default:
		log.Println("❌ Send catalog error:", err)
		status = http.StatusBadGateway
		view.Error = "The email could not be sent. Please try again in a few minutes."
	}
	h.render(w, r, status, view)
}

// sentence capitalizes an error message and ends it with a period.
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

func (h *CatalogHandler) render(w http.ResponseWriter, r *http.Request, status int, view render.CatalogView) {
	data := &render.RenderData{
		Title:       "Product Catalog",
		Description: "Download your catalog or email it to a customer",
		Page:        "catalog",
	}
	view.Business, _ = business(r)
	if r.URL.Query().Get("error") == "empty" && view.Error == "" {
		view.Error = "No products match these choices, so there is nothing to put in the catalog."
	}

	ws := workspaceID(r)
	if h.Catalog == nil || h.Products == nil || h.Customers == nil {
		view.Unavailable = true
	} else {
		products, err := h.Products.ListProducts(r.Context(), ws)
		if err != nil {
			log.Println("❌ ListProducts error:", err)
			view.Unavailable = true
		}
		seen := map[string]bool{}
		for _, p := range products {
			if p.Status != domain.ProductStatusActive {
				continue
			}
			view.Total++
			if p.StockQuantity > 0 || p.MadeToOrder {
				view.InStock++
			}
			if c := strings.TrimSpace(p.Category); c != "" && !seen[strings.ToLower(c)] {
				seen[strings.ToLower(c)] = true
				view.Categories = append(view.Categories, c)
			}
		}
		sort.Slice(view.Categories, func(i, j int) bool {
			return strings.ToLower(view.Categories[i]) < strings.ToLower(view.Categories[j])
		})

		customers, err := h.Customers.ListCustomers(r.Context(), ws)
		if err != nil {
			log.Println("❌ ListCustomers error:", err)
			view.Unavailable = true
		}
		for _, c := range customers {
			if c.Status != domain.CustomerActive {
				continue
			}
			if c.Email == "" {
				view.NoEmail++
				continue
			}
			view.Customers = append(view.Customers, render.CatalogCustomer{
				ID: c.ID, Label: services.CustomerName(c) + " (" + c.Email + ")",
			})
		}
	}

	data.Catalog = view
	data.Account = accountFor(r)
	h.Renderer.RenderStatus(w, status, "catalog", data)
}
