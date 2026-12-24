package handlers

import (
	"fmt"
	"log"
	"net/http"
	"sort"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// pickupState is what the shop, cart and checkout pages show about pickup
// hours (#523). Submission decides again inside the order transaction.
type pickupState struct {
	Open bool
	// Reason is why orders are off, a domain.PickupReason; "" when open
	// or unknown.
	Reason string
	// Notice explains why orders are off and when they open again.
	Notice string
	// Ready says when an order placed now is ready, if the store set a
	// prep time ("Ready in about 20 minutes").
	Ready string
	// Hours lists the weekly pickup hours; empty when none are set.
	Hours []string
}

// pickupFor decides availability now. If the schedule can't be read, the
// pages say pickup is unavailable rather than guess (fail closed).
func pickupFor(r *http.Request, db repository.CommerceDB, store repository.Storefront) pickupState {
	now := time.Now()
	sched, err := repository.LoadPickupSchedule(r.Context(), db, store, now)
	if err != nil {
		log.Printf("pickup schedule unavailable workspace=%d: %v", store.WorkspaceID, err)
		return pickupState{Notice: "Pickup orders are unavailable right now. Please try again shortly."}
	}
	a := sched.At(now)
	st := pickupState{Open: a.Open, Reason: a.Reason, Notice: a.Message(now), Hours: pickupHoursLines(sched.Hours)}
	if a.Open && !a.ReadyAbout.IsZero() {
		st.Ready = fmt.Sprintf("Orders take about %d minutes to get ready.", sched.PrepMinutes)
	}
	return st
}

var weekdayOrder = []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday}

// pickupHoursLines formats weekly hours for shoppers, Monday first:
// "Monday: 9:00 AM – 5:00 PM". Days without hours are left out.
func pickupHoursLines(hours []domain.PickupInterval) []string {
	if len(hours) == 0 {
		return nil
	}
	sorted := append([]domain.PickupInterval(nil), hours...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Opens < sorted[j].Opens })
	var out []string
	for _, day := range weekdayOrder {
		for _, h := range sorted {
			switch {
			case h.Weekday != day:
			case h.Opens == 0 && h.Closes == 1440:
				out = append(out, fmt.Sprintf("%s: all day", day))
			default:
				out = append(out, fmt.Sprintf("%s: %s – %s", day, clockLabel(h.Opens), clockLabel(h.Closes)))
			}
		}
	}
	return out
}

// clockLabel turns minutes after midnight into "9:00 AM"; 0 and 1440 are
// "midnight".
func clockLabel(m int) string {
	if m == 0 || m == 1440 {
		return "midnight"
	}
	return time.Date(2000, 1, 1, m/60, m%60, 0, 0, time.UTC).Format("3:04 PM")
}
