package domain

import (
	"strings"
	"testing"
	"time"
)

func TestPickupRules(t *testing.T) {
	if _, err := DefaultPickupRules().Clean(); err != nil {
		t.Fatalf("the defaults must be valid: %v", err)
	}
	if DefaultPickupRules().CollectDays != 0 {
		t.Error("releasing uncollected orders must be off until the owner chooses it")
	}
	for name, p := range map[string]PickupRules{
		"no time to accept": {AcceptHours: 0, CollectDays: 7},
		"over a week":       {AcceptHours: 169, CollectDays: 7},
		"negative days":     {AcceptHours: 48, CollectDays: -1},
		"too many days":     {AcceptHours: 48, CollectDays: 61},
		"long note":         {AcceptHours: 48, Note: strings.Repeat("é", 301)},
		"control character": {AcceptHours: 48, Note: "a\x00b"},
	} {
		if _, err := p.Clean(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if p, err := (PickupRules{AcceptHours: 1, Note: " " + strings.Repeat("é", 300) + "\r\n"}).Clean(); err != nil || strings.HasSuffix(p.Note, "\n") {
		t.Errorf("a 300-letter note in any language is fine: %v", err)
	}

	at := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	booked := at.Add(100 * time.Hour)
	p := PickupRules{AcceptHours: 24, HoldBooked: true, CollectDays: 2}
	if got := p.AcceptBy(at, booked); !got.Equal(booked) {
		t.Errorf("booked: %s", got)
	}
	if got := p.AcceptBy(at, at.Add(time.Hour)); !got.Equal(at.Add(24 * time.Hour)) {
		t.Errorf("a booked time never shortens the deadline: %s", got)
	}
	p.HoldBooked = false
	if got := p.AcceptBy(at, booked); !got.Equal(at.Add(24 * time.Hour)) {
		t.Errorf("not held: %s", got)
	}
	if got := p.CollectBy(at, booked, time.Time{}); !got.Equal(booked.Add(48 * time.Hour)) {
		t.Errorf("made ready early, the days start at the booked time: %s", got)
	}
	late := booked.Add(47 * time.Hour)
	if got := p.CollectBy(at, booked, late); !got.Equal(late.Add(24 * time.Hour)) {
		t.Errorf("reminded late, the customer still gets a day: %s", got)
	}
	p.CollectDays = 0
	if !p.CollectBy(at, booked, at).IsZero() {
		t.Error("0 days means never")
	}
	for h, want := range map[int]string{1: "1 hour", 24: "24 hours", 36: "36 hours", 48: "2 days"} {
		if got := (PickupRules{AcceptHours: h}).Hours(); got != want {
			t.Errorf("%d: %s, want %s", h, got, want)
		}
	}
}
