package handlers

import "testing"

func TestBestDay(t *testing.T) {
	for _, c := range []struct {
		amounts []float64
		today   int
		want    bool
	}{
		{[]float64{10, 20, 30}, 2, true},
		{[]float64{10, 30, 30}, 2, true}, // a tie still counts
		{[]float64{10, 40, 30}, 2, false},
		{[]float64{0, 0, 30}, 2, false}, // nothing to beat yet
		{[]float64{10, 20, 0}, 2, false},
		{[]float64{-5, -2, -1}, 2, false},
		{[]float64{10, 20}, 5, false},
	} {
		if got := bestDay(c.amounts, c.today); got != c.want {
			t.Errorf("bestDay(%v, %d) = %v, want %v", c.amounts, c.today, got, c.want)
		}
	}
}
