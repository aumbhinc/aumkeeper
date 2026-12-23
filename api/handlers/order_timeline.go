package handlers

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// OrderTimelineHandler serves the order lookup and each order's history:
//
//	GET /orders/find                search by receipt number, date or customer
//	GET /orders/{id}/timeline       what happened to one order
type OrderTimelineHandler struct {
	Renderer *render.Renderer
	Service  *services.OrderTimelineService // nil without a database
	Location *time.Location
}

func NewOrderTimelineHandler(r *render.Renderer, svc *services.OrderTimelineService, loc *time.Location) *OrderTimelineHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &OrderTimelineHandler{Renderer: r, Service: svc, Location: loc}
}

func (h *OrderTimelineHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/orders/find" {
		h.find(w, r)
		return
	}
	h.timeline(w, r)
}

func (h *OrderTimelineHandler) find(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "Find an order", Description: "Find an order by receipt number, date or customer", Page: "orders", Account: accountFor(r)}
	v := &data.OrderFind
	q := r.URL.Query()
	v.Query = strings.TrimSpace(q.Get("q"))
	v.Status, v.Channel, v.Service = q.Get("status"), q.Get("channel"), q.Get("service")
	// A service the page does not offer is not applied: say so, and search
	// on whatever else was asked for (#1156).
	if !domain.ValidOrderService(v.Service) {
		v.Notice = "That service isn't one we know, so it was not applied. Choose Any service, Dine-in or Takeaway."
		v.Service = ""
	}
	if h.Service == nil {
		v.Unavailable = true
		h.Renderer.OK(w, "order_find", data)
		return
	}
	acct, ok := AccountFrom(r.Context())
	if !ok {
		v.Unavailable = true
		h.Renderer.OK(w, "order_find", data)
		return
	}
	v.Searched = v.Query != "" || v.Status != "" || v.Channel != "" || v.Service != ""
	if !v.Searched {
		h.Renderer.OK(w, "order_find", data)
		return
	}
	orders, err := h.Service.Find(r.Context(), acct.Workspace.ID, v.Query, v.Status, v.Channel, v.Service)
	if err != nil {
		log.Println("❌ find orders:", err)
		v.Error = "The search didn't work. Please try again."
		h.Renderer.OK(w, "order_find", data)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.Location)
	for _, o := range orders {
		v.Rows = append(v.Rows, orderFindRow(accountCurrency(acct), o, loc))
	}
	h.Renderer.OK(w, "order_find", data)
}

func (h *OrderTimelineHandler) timeline(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{Title: "Order history", Description: "What happened to one order", Page: "orders", Account: accountFor(r)}
	v := &data.OrderTimeline
	if h.Service == nil {
		v.Unavailable = true
		h.Renderer.OK(w, "order_timeline", data)
		return
	}
	acct, ok := AccountFrom(r.Context())
	if !ok {
		v.Unavailable = true
		h.Renderer.OK(w, "order_timeline", data)
		return
	}
	id, ok := pathID(r.URL.Path, "/orders/", "/timeline")
	if !ok {
		http.NotFound(w, r)
		return
	}
	o, events, err := h.Service.Timeline(r.Context(), acct.Workspace.ID, id)
	switch {
	case errors.Is(err, services.ErrOrderLookupMissing):
		v.NotFound = true
		w.WriteHeader(http.StatusNotFound)
		h.Renderer.OK(w, "order_timeline", data)
		return
	case err != nil:
		log.Println("❌ order timeline:", err)
		v.Unavailable = true
		h.Renderer.OK(w, "order_timeline", data)
		return
	}
	loc := config.BusinessLocation(r.Context(), h.Location)
	v.ID, v.Code = o.ID, o.Code()
	v.PickupDetails = o.PickupDetails
	v.Customer, v.Date = o.CustomerName, o.OrderDate.Format("Jan 2, 2006")
	v.Status, v.Channel, v.Total = o.Status, o.Channel, accountCurrency(acct).Format(o.Total)
	v.Service = domain.OrderServiceDisplay(o.Channel, o.Service)
	for _, e := range events {
		row := render.OrderEventRow{Timed: e.Timed, Kind: e.Kind, Title: e.Title, Detail: e.Detail, Actor: e.Actor, When: "Time not recorded"}
		if e.Timed {
			row.When = e.At.In(loc).Format("Jan 2, 3:04 PM")
		}
		v.Events = append(v.Events, row)
	}
	h.Renderer.OK(w, "order_timeline", data)
}

func orderFindRow(cur currency.Currency, o domain.Order, loc *time.Location) render.OrderFindRow {
	return render.OrderFindRow{
		ID:       o.ID,
		Code:     o.Code(),
		Customer: o.CustomerName,
		Date:     o.OrderDate.In(loc).Format("Jan 2, 2006"),
		Status:   o.Status,
		Channel:  o.Channel,
		Service:  domain.OrderServiceDisplay(o.Channel, o.Service),
		Total:    cur.Format(o.Total),
	}
}

// pathID reads the id between a prefix and suffix, such as /orders/7/timeline.
func pathID(path, prefix, suffix string) (int, bool) {
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, suffix) {
		return 0, false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(path, prefix), suffix)
	n := 0
	for _, c := range id {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, id != "" && n > 0
}
