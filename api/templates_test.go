package api

import (
	"os"
	"strings"
	"testing"
)

func TestFormatUSD(t *testing.T) {
	for v, want := range map[float64]string{
		0: "$0.00", 4.5: "$4.50", 999.999: "$1,000.00", 2019.5: "$2,019.50",
		1234567.89: "$1,234,567.89", -12: "-$12.00", -0.001: "$0.00", 0.005: "$0.01",
	} {
		if got := formatUSD(v); got != want {
			t.Errorf("formatUSD(%v) = %q, want %q", v, got, want)
		}
	}
}

func TestStaffTabsLinkToLaunchGuide(t *testing.T) {
	b, err := os.ReadFile("templates/partials/staff_tabs.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `href="/launch"`) {
		t.Fatal(`staff tabs must link to /launch`)
	}
}
