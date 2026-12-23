package services

import (
	"testing"

	"aumkeeper/internal/domain"
)

func TestParseOrderQuery(t *testing.T) {
	cases := []struct {
		in   string
		want domain.OrderSearch
	}{
		{"ORD-0042", domain.OrderSearch{Number: 42}},
		{"ord42", domain.OrderSearch{Number: 42}},
		{"  7 ", domain.OrderSearch{Number: 7}},
		{"2026-12-01", domain.OrderSearch{Date: "2026-12-01"}},
		{"Maria  Lopez", domain.OrderSearch{Text: "Maria Lopez"}},
		{"2026-13-45", domain.OrderSearch{Text: "2026-13-45"}},
	}
	for _, c := range cases {
		if got := ParseOrderQuery(c.in); got != c.want {
			t.Errorf("ParseOrderQuery(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestOrderFindNeedsSomethingToLookFor(t *testing.T) {
	s := NewOrderTimelineService(nil, nil)
	if _, err := s.Find(t.Context(), 0, "x", "", "", ""); err != ErrNoWorkspace {
		t.Fatalf("no workspace: %v", err)
	}
	// An empty search returns nothing without touching the database.
	if got, err := s.Find(t.Context(), 1, "   ", "", "", ""); err != nil || got != nil {
		t.Fatalf("empty search: %v %v", got, err)
	}
}
