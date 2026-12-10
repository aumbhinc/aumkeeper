package config

import (
	"testing"
	"time"
)

func TestParseLaunchFreeUntil(t *testing.T) {
	chicago, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	got := parseLaunchFreeUntil(" 2027-03-31 ", chicago)
	want := time.Date(2027, 4, 1, 0, 0, 0, 0, chicago)
	if !got.Equal(want) {
		t.Errorf("got %v, want %v (the special covers all of March 31)", got, want)
	}
	for _, bad := range []string{"", "  ", "03/31/2027", "2027-02-30", "soon"} {
		if got := parseLaunchFreeUntil(bad, chicago); !got.IsZero() {
			t.Errorf("%q: got %v, want no special", bad, got)
		}
	}
}
