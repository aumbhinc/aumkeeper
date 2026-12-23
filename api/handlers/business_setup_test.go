package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStoreSlugFor(t *testing.T) {
	for name, want := range map[string]string{
		"Joe's Café & Deli":     "joe-s-caf-deli",
		"  Golden Path Goods  ": "golden-path-goods",
		"ADMIN":                 "admin-store",
		"☕☕☕":                   "store",
		"A very long business name that keeps going and going on": "a-very-long-business-name-that-keeps-going-and-goi",
	} {
		got := storeSlugFor(name)
		if got != want {
			t.Errorf("storeSlugFor(%q) = %q, want %q", name, got, want)
		}
		if !storeSlugPattern.MatchString(got) || reservedStoreSlugs[got] {
			t.Errorf("storeSlugFor(%q) = %q is not a usable store address", name, got)
		}
	}
}

// #1259: setup suggests no hours. Pre-filled hours became real limits and
// sent new stores live closed on Sundays and after 5 pm.
func TestDefaultSetupDays(t *testing.T) {
	days := defaultSetupDays()
	if len(days) != 7 || days[0].Name != "Monday" || days[6].Name != "Sunday" {
		t.Fatalf("default days %+v", days)
	}
	form := map[string][]string{}
	for _, d := range days {
		if d.Opens != "" || d.Closes != "" {
			t.Fatalf("%s is pre-filled with %s–%s; setup must not invent hours", d.Name, d.Opens, d.Closes)
		}
		form["opens-"+itoa(d.Weekday)] = []string{d.Opens}
		form["closes-"+itoa(d.Weekday)] = []string{d.Closes}
	}
	// Saving the untouched form is valid and sets no hours, so the store
	// takes pickup orders at any time (#523).
	hours, _, _, ok := parsePickupHours(form)
	if !ok || len(hours) != 0 {
		t.Fatalf("untouched week parsed to %d days, ok=%t; want 0 days, ok", len(hours), ok)
	}
}

func itoa(n int) string { return string(rune('0' + n)) }

func TestBusinessSetupNeedsAManager(t *testing.T) {
	rec := httptest.NewRecorder()
	NewBusinessSetupHandler(nil).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, BusinessSetupPath, nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("signed out: status %d, want 403", rec.Code)
	}
}
