package advice

import "fmt"

// Forecast checks the sales pace behind the buying advice against what then
// happened (#1574): what this page would have expected four weeks ago, from
// records typed by then, and what was sold since.
type Forecast struct {
	Products int // compared
	Close    int // within a quarter, or two units, of what was sold
	Expected int64
	Sold     int64
	LeftOut  int // ran out in between, so what would have sold isn't known
}

// Past is one product's old forecast and what followed.
type Past struct {
	UnitsBefore int64 // sold in the four weeks before, as known then
	DaysOnFile  int   // then
	Since       int64 // sold in the four weeks after
	RanOut      bool
}

// minForecasts is how many products need a forecast before they are summed up.
const minForecasts = 5

// CheckForecasts compares each old forecast with what followed. A product
// that then was too new or sold too little had no forecast, as today.
func CheckForecasts(ps []Past) Forecast {
	var f Forecast
	for _, p := range ps {
		if p.DaysOnFile < minDaysOnFile || p.UnitsBefore < minUnits {
			continue
		}
		if p.RanOut {
			f.LeftOut++
			continue
		}
		want := (p.UnitsBefore*WindowDays + int64(min(p.DaysOnFile, WindowDays))/2) / int64(min(p.DaysOnFile, WindowDays))
		f.Products++
		f.Expected += want
		f.Sold += p.Since
		if miss := max(want-p.Since, p.Since-want); miss <= 2 || miss*4 <= want {
			f.Close++
		}
	}
	return f
}

// Known reports whether enough products were compared to say anything.
func (f Forecast) Known() bool { return f.Products >= minForecasts }

// Text says how the old forecasts turned out, or "" when it isn't known.
func (f Forecast) Text() string {
	if !f.Known() {
		return ""
	}
	s := fmt.Sprintf("Four weeks ago, this page would have expected you to sell %d units of %d products. You sold %d. For %d of the %d, it was close: within a quarter.",
		f.Expected, f.Products, f.Sold, f.Close, f.Products)
	if f.LeftOut > 0 {
		s += fmt.Sprintf(" %d more ran out in between, so they can't be judged.", f.LeftOut)
	}
	if f.Close*2 < f.Products {
		s += " That is often wrong, so treat the quantities here as a starting point and order a little at a time."
	}
	return s
}
