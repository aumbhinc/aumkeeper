package handlers

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The customer sees the time they booked and when an unaccepted order is
// cancelled, in the store's time zone, not the server's (#530, #531).
func TestPickupStatusTimesInStoreZone(t *testing.T) {
	t.Setenv("PICKUP_EXPIRY_DISABLED", "")
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		zone                     string
		placed, slot             time.Time
		wantTime, wantBy, wantAt string
	}{
		{"Asia/Kathmandu", time.Date(2026, 12, 12, 18, 30, 0, 0, time.UTC), time.Date(2026, 12, 14, 4, 15, 0, 0, time.UTC),
			"Monday, Dec 14, 10:00 AM – 10:15 AM (store time)", "accepted it by Tue, Dec 15 at 12:15 AM +0545, it is cancelled", "Sun, Dec 13 at 12:15 AM +0545"},
		// Clocks go forward on 14 March 2027: 48 hours after noon is 1 PM.
		{"America/New_York", time.Date(2027, 3, 13, 17, 0, 0, 0, time.UTC), time.Date(2027, 3, 14, 14, 0, 0, 0, time.UTC),
			"Sunday, Mar 14, 10:00 AM – 10:15 AM (store time)", "accepted it by Mon, Mar 15 at 1:00 PM EDT, it is cancelled", "Sat, Mar 13 at 12:00 PM EST"},
	} {
		by := repository.UnacceptedDeadline(c.placed)
		s := repository.PickupStatus{Number: 42, Stage: "new", PlacedAt: c.placed, UpdatedAt: c.placed, DueCents: 500, TotalCents: 500,
			Times: repository.PickupTimes{Slot: &domain.PickupSlot{Start: c.slot, End: c.slot.Add(15 * time.Minute)}, AcceptBy: &by}}
		store := repository.Storefront{Slug: "corner", DisplayName: "Corner Shop", TimeZone: c.zone}
		v := pickupStatusFor(store, s, "secret-token", chicago, c.placed.Add(time.Hour))
		if v.PickupTime != c.wantTime || !strings.Contains(v.Next, c.wantBy) || v.PlacedAt != c.wantAt {
			t.Errorf("%s: pickup %q, next %q, placed %q", c.zone, v.PickupTime, v.Next, v.PlacedAt)
		}
		var buf bytes.Buffer
		if err := commercePages.ExecuteTemplate(&buf, "order_status.html", v); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), "<strong>Pickup time:</strong> "+c.wantTime) {
			t.Errorf("%s: the page doesn't show the booked time", c.zone)
		}
	}
}

// No deadline is stated that nothing enforces, and a finished order has no
// pickup time.
func TestPickupStatusStatesOnlyRealDeadlines(t *testing.T) {
	t.Setenv("PICKUP_EXPIRY_DISABLED", "")
	placed := time.Date(2026, 12, 12, 18, 30, 0, 0, time.UTC)
	by := repository.UnacceptedDeadline(placed)
	view := func(stage string, acceptBy *time.Time) pickupStatusView {
		return pickupStatusFor(repository.Storefront{Slug: "corner", DisplayName: "Corner Shop"}, repository.PickupStatus{
			Number: 42, Stage: stage, PlacedAt: placed, UpdatedAt: placed, Times: repository.PickupTimes{AcceptBy: acceptBy},
		}, "secret-token", time.UTC, placed.Add(time.Hour))
	}
	if v := view("new", &by); v.PickupTime != "As soon as possible" || !strings.Contains(v.Next, "accepted it by") {
		t.Errorf("new: %q, %q", v.PickupTime, v.Next)
	}
	if v := view("new", nil); strings.Contains(v.Next, "cancelled") {
		t.Errorf("an order nothing cancels: %q", v.Next)
	}
	for _, stage := range []string{"accepted", "preparing", "ready", "collected", "cancelled"} {
		v := view(stage, &by)
		if strings.Contains(v.Next, "accepted it by") {
			t.Errorf("%s: %q", stage, v.Next)
		}
		if done := stage == "collected" || stage == "cancelled"; (v.PickupTime == "") != done {
			t.Errorf("%s: pickup time %q", stage, v.PickupTime)
		}
	}
	t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
	if v := view("new", &by); strings.Contains(v.Next, "cancelled") {
		t.Errorf("automatic cancelling is off, but the page says %q", v.Next)
	}
	// The same for deadlines from the store's own rules (#1556).
	for stage, says := range map[string]string{"new": "accepted it by", "ready": "collect it by"} {
		own := func() string {
			return pickupStatusFor(repository.Storefront{Slug: "corner", DisplayName: "Corner Shop"}, repository.PickupStatus{
				Number: 42, Stage: stage, PlacedAt: placed, UpdatedAt: placed, Times: repository.PickupTimes{AcceptBy: &by},
				Deadlines: repository.PickupDeadlines{AcceptBy: &by, CollectBy: &by},
			}, "secret-token", time.UTC, placed.Add(time.Hour)).Next
		}
		t.Setenv("PICKUP_EXPIRY_DISABLED", "")
		if next := own(); strings.Count(next, says) != 1 {
			t.Errorf("%s, own rules: %q", stage, next)
		}
		t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
		if next := own(); strings.Contains(next, says) || strings.Contains(next, "cancelled") {
			t.Errorf("%s, own rules: automatic cancelling is off, but the page says %q", stage, next)
		}
	}
}

// Staff see the same times in the pickup list.
func TestPickupQueueShowsTimes(t *testing.T) {
	t.Setenv("PICKUP_EXPIRY_DISABLED", "")
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	usd := currency.For("USD")
	placed := time.Date(2027, 3, 13, 17, 0, 0, 0, time.UTC)
	by := repository.UnacceptedDeadline(placed)
	slot := time.Date(2027, 3, 14, 14, 0, 0, 0, time.UTC)
	booked := repository.PickupWorkflow{OrderID: 7, Number: 7, Customer: "Ana", Stage: "new", PlacedAt: placed,
		Times: repository.PickupTimes{Slot: &domain.PickupSlot{Start: slot, End: slot.Add(15 * time.Minute)}, AcceptBy: &by}}
	readyAt := time.Now().Add(-30 * time.Minute)
	ready := repository.PickupWorkflow{OrderID: 8, Number: 8, Customer: "Ben", Stage: "ready", ReadyAt: &readyAt}

	first, second := pickupQueueRow(booked, ny, false, usd), pickupQueueRow(ready, ny, false, usd)
	from := readyAt.Add(domain.NoShowGrace(0)).In(ny).Format("Jan 2, 3:04 PM MST")
	if second.CanNoShow || second.NoShowFrom != from || second.CancelsAt != "" {
		t.Errorf("ready: no-show %t from %q (want %q), cancels at %q", second.CanNoShow, second.NoShowFrom, from, second.CancelsAt)
	}
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "pickup_queue", &render.RenderData{Title: "Pickup queue", Page: "orders",
		PickupQueue: render.PickupQueueView{Active: []render.PickupQueueRow{first, second}}})
	page := rec.Body.String()
	for _, want := range []string{
		"Pickup time: <strong>Sunday, Mar 14, 10:00 AM – 10:15 AM</strong>",
		"Cancelled automatically if not accepted by Mar 15, 1:00 PM EDT",
		"Pickup time: <strong>As soon as possible</strong>",
		"<dt>Can be marked no-show from</dt><dd>" + from + "</dd>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the pickup list is missing %q", want)
		}
	}

	// Once the grace period is over the button is there instead.
	past := time.Now().Add(-3 * time.Hour)
	ready.ReadyAt = &past
	if row := pickupQueueRow(ready, ny, false, usd); !row.CanNoShow || row.NoShowFrom != "" {
		t.Errorf("after the grace period: %t, %q", row.CanNoShow, row.NoShowFrom)
	}
	booked.Stage = "collected"
	if row := pickupQueueRow(booked, ny, false, usd); row.PickupTime != "" || row.CancelsAt != "" {
		t.Errorf("collected: %q, %q", row.PickupTime, row.CancelsAt)
	}
	t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
	booked.Stage = "new"
	if row := pickupQueueRow(booked, ny, false, usd); row.CancelsAt != "" {
		t.Errorf("automatic cancelling is off, but the list says %q", row.CancelsAt)
	}
	// The same for deadlines from the store's own rules (#1556).
	booked.CancelsAt, ready.CancelsAt = &by, &by
	for _, order := range []repository.PickupWorkflow{booked, ready} {
		t.Setenv("PICKUP_EXPIRY_DISABLED", "")
		if row := pickupQueueRow(order, ny, false, usd); row.CancelsAt != "Mar 15, 1:00 PM EDT" {
			t.Errorf("%s, own rules: the list says %q", order.Stage, row.CancelsAt)
		}
		t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
		if row := pickupQueueRow(order, ny, false, usd); row.CancelsAt != "" {
			t.Errorf("%s, own rules: automatic cancelling is off, but the list says %q", order.Stage, row.CancelsAt)
		}
	}
}
