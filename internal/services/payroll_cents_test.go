package services

import (
	"math"
	"testing"

	"aumkeeper/internal/domain"
)

// Gross pay is exact to the cent: half a cent rounds up, never down (#1372).
func TestPayLineIsExactToTheCent(t *testing.T) {
	for _, c := range []struct {
		name              string
		freq              string
		wage              float64
		regular, overtime float64
		weeks             int
		gross             float64
	}{
		{"half cent", "hourly", 7.26, 20.25, 0, 1, 147.02},
		{"half cent with overtime", "hourly", 7.25, 40, 12.12, 1, 421.81},
		{"whole cents", "hourly", 20, 40, 6, 1, 980},
		{"weekly", "weekly", 700.01, 0, 0, 2, 1400.02},
		{"every two weeks, one week", "biweekly", 700.01, 0, 0, 1, 350.01},
		{"every two weeks, two weeks", "biweekly", 700.01, 0, 0, 2, 700.01},
		{"monthly, one week", "monthly", 5200, 0, 0, 1, 1200},
		{"monthly, two weeks", "monthly", 5000, 0, 0, 2, 2307.69},
		{"yearly, one week", "salary", 52000.26, 0, 0, 1, 1000.01},
		{"yearly, two weeks", "salary", 50000, 0, 0, 2, 1923.08},
	} {
		st := domain.StaffPay{ID: 1, Name: "Ann", Status: "active", Wage: c.wage, Frequency: c.freq}
		if got := payLine(st, true, c.regular, c.overtime, c.weeks).Gross; got != c.gross {
			t.Errorf("%s: gross %.2f, want %.2f", c.name, got, c.gross)
		}
	}
}

// Every rate from $7.25 to $40.00 and every quarter hour, regular and
// overtime, against whole-number arithmetic.
func TestHourlyGrossMatchesExactCents(t *testing.T) {
	wrong := 0
	for wage := int64(725); wage <= 4000; wage++ {
		for quarter := int64(1); quarter <= 160; quarter++ {
			hours := quarter * 25 // hundredths
			// Cents times hundredths of an hour; overtime is 3/2.
			regular := (wage*hours + 50) / 100
			overtime := (3*wage*hours + 100) / 200
			w, h := float64(wage)/100, float64(hours)/100
			if int64(math.Round(hourlyGross(h, 0, w)*100)) != regular || int64(math.Round(hourlyGross(0, h, w)*100)) != overtime {
				if wrong == 0 {
					t.Errorf("$%.2f for %.2f hours: regular %.2f, overtime %.2f, want %d and %d cents",
						w, h, hourlyGross(h, 0, w), hourlyGross(0, h, w), regular, overtime)
				}
				wrong++
			}
		}
	}
	if wrong > 0 {
		t.Errorf("%d combinations are off", wrong)
	}
}
