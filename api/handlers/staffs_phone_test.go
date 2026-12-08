package handlers

import "testing"

func TestPhoneDigits(t *testing.T) {
	for in, want := range map[string]string{
		"(555) 123-4567":   "+15551234567",
		"555.123.4567":     "+15551234567",
		"1-555-123-4567":   "+15551234567",
		"+44 20 7946 0958": "+442079460958",
		"ext only":         "",
		"":                 "",
		"12":               "",
	} {
		if got := phoneDigits(in); got != want {
			t.Errorf("phoneDigits(%q) = %q, want %q", in, got, want)
		}
	}
}
