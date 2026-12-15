package accounting

import (
	"math"
	"testing"
	"time"
)

func TestJournalValidate(t *testing.T) {
	cases := []struct {
		name  string
		lines []Line
		valid bool
	}{
		{"balanced", []Line{{1, 100, 0}, {2, 0, 100}}, true},
		{"unbalanced", []Line{{1, 100, 0}, {2, 0, 99}}, false},
		{"negative", []Line{{1, -100, 0}, {2, 0, -100}}, false},
		{"both sides", []Line{{1, 100, 100}, {2, 0, 0}}, false},
		{"overflow rejected", []Line{{1, math.MaxInt64, 0}, {1, math.MaxInt64, 0}, {2, 0, math.MaxInt64}, {2, 0, math.MaxInt64}}, false},
		{"largest total", []Line{{1, math.MaxInt64 - 1, 0}, {1, 1, 0}, {2, 0, math.MaxInt64}}, true},
		{"zero", []Line{{1, 0, 0}, {2, 0, 0}}, false},
		{"one line", []Line{{1, 100, 0}}, false},
		{"no account", []Line{{0, 100, 0}, {2, 0, 100}}, false},
		{"overflow mismatch", []Line{{1, math.MaxInt64, 0}, {1, math.MaxInt64, 0}, {2, 0, 1}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := Journal{WorkspaceID: 1, Date: time.Now(), SourceKey: "test", Lines: tc.lines}
			if (j.Validate() == nil) != tc.valid {
				t.Fatal("unexpected validation result")
			}
		})
	}
}

func TestStarterCatalog(t *testing.T) {
	seen := map[string]bool{}
	groups := map[int]bool{}
	for _, a := range StarterCatalog() {
		if seen[a.Code] || a.Name == "" || a.Group < 1 || a.Group > 8 || (a.NormalSide != "debit" && a.NormalSide != "credit") {
			t.Fatalf("invalid account: %+v", a)
		}
		seen[a.Code] = true
		groups[a.Group] = true
	}
	if len(groups) != 8 {
		t.Fatal("missing account group")
	}
}
