package repository

import "testing"

// The fingerprint a confirmation page carries is the same for the same
// products in any order, and differs when one product is swapped for
// another, even with the same count and the same sum of IDs (#1639).
func TestReadySet(t *testing.T) {
	set := func(ids ...int64) string {
		var s readySet
		for _, id := range ids {
			s.add(id)
		}
		return s.String()
	}
	if a, b := set(1, 2, 3, 10), set(10, 3, 2, 1); a != b {
		t.Errorf("the order changed the fingerprint: %s and %s", a, b)
	}
	if a, b := set(1, 2, 3, 10), set(1, 2, 4, 9); a == b {
		t.Errorf("two different sets share the fingerprint %s", a)
	}
	if a, b := set(1, 2, 3), set(1, 2, 3, 4); a == b {
		t.Errorf("one more product kept the fingerprint %s", a)
	}
	if got := set(); got != "0-0" {
		t.Errorf("nothing ready = %q, want 0-0", got)
	}
	if got := (PublishCounts{}).Category("Nowhere").Seen; got != "0-0" {
		t.Errorf("an unknown category = %q, want 0-0", got)
	}
}
