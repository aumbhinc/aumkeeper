package handlers

import "testing"

func TestMoneyCents(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "0": 0, "2.75": 275, "$2.7": 270, ".5": 50, "1,234.56": 123456, "3.": 300, " 4 ": 400} {
		if got, ok := moneyCents(in); !ok || got != want {
			t.Errorf("%q: %d %v, want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"-1", "1.234", "1e3", "NaN", "two", "1.2.3", "12345678", "0x1"} {
		if got, ok := moneyCents(in); ok {
			t.Errorf("%q was read as %d", in, got)
		}
	}
}
