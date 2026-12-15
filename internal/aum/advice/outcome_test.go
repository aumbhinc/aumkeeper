package advice

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWindows(t *testing.T) {
	bf, bt, af, at, err := Windows(d("2026-12-01"), 14)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{bf.Format("2006-01-02"), bt.Format("2006-01-02"), af.Format("2006-01-02"), at.Format("2006-01-02")}
	want := []string{"2026-11-17", "2026-11-30", "2026-12-01", "2026-12-14"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("windows = %v, want %v", got, want)
		}
	}
	for _, days := range []int{0, -1, MaxOutcomeDays + 1} {
		if _, _, _, _, err := Windows(d("2026-12-01"), days); err == nil {
			t.Fatalf("days %d should be refused", days)
		}
	}
}

func TestMeasurePendingUntilWindowEnds(t *testing.T) {
	good := Totals{Lines: 5, Units: 10, RevenueCents: 5000, KnownCostCents: 3000}
	for _, today := range []string{"2026-12-01", "2026-12-10", "2026-12-14"} {
		o, err := Measure(d("2026-12-01"), 14, d(today), good, good)
		if err != nil {
			t.Fatal(err)
		}
		if o.Status != OutcomePending || o.ChangeCents != nil || o.AfterProfitCents != nil {
			t.Fatalf("%s: %+v", today, o)
		}
	}
	o, _ := Measure(d("2026-12-01"), 14, d("2026-12-15"), good, good)
	if o.Status != OutcomeMeasured {
		t.Fatalf("after the window: %+v", o)
	}
}

func TestMeasureChange(t *testing.T) {
	before := Totals{Lines: 10, Units: 40, RevenueCents: 20000, KnownCostCents: 14000} // profit 6000
	after := Totals{Lines: 9, Units: 33, RevenueCents: 19800, KnownCostCents: 11550}   // profit 8250
	o, err := Measure(d("2026-12-01"), 14, d("2026-12-20"), before, after)
	if err != nil {
		t.Fatal(err)
	}
	if o.Status != OutcomeMeasured || *o.BaselineProfitCents != 6000 || *o.AfterProfitCents != 8250 || *o.ChangeCents != 2250 {
		t.Fatalf("%+v", o)
	}
	if o.ProfitBasis != "estimated" || o.BaselineUnits != 40 || o.AfterUnits != 33 {
		t.Fatalf("%+v", o)
	}
	b, _ := json.Marshal(o)
	if !strings.Contains(string(b), "does not prove the decision caused") {
		t.Fatalf("the causation caveat must travel with every outcome: %s", b)
	}
}

func TestMeasureNeverInventsFigures(t *testing.T) {
	good := Totals{Lines: 5, Units: 10, RevenueCents: 5000, KnownCostCents: 3000}
	cases := map[string][2]Totals{
		"no sales before":     {{}, good},
		"no sales after":      {good, {}},
		"missing cost before": {{Lines: 5, LinesMissingCost: 1, Units: 10, RevenueCents: 5000, KnownCostCents: 2000}, good},
		"missing cost after":  {good, {Lines: 5, LinesMissingCost: 5, Units: 10, RevenueCents: 5000}},
	}
	for name, c := range cases {
		o, err := Measure(d("2026-12-01"), 14, d("2026-12-30"), c[0], c[1])
		if err != nil {
			t.Fatal(err)
		}
		if o.Status != OutcomeUnverifiable || o.Reason == "" {
			t.Fatalf("%s: %+v", name, o)
		}
		if o.BaselineProfitCents != nil || o.AfterProfitCents != nil || o.ChangeCents != nil {
			t.Fatalf("%s: an unverifiable outcome must carry no figure: %+v", name, o)
		}
	}
}

func TestMeasureRejectsBadTotals(t *testing.T) {
	if _, err := Measure(d("2026-12-01"), 14, d("2026-12-30"), Totals{Lines: 1, LinesMissingCost: 2}, Totals{}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := Measure(d("2026-12-01"), 0, d("2026-12-30"), Totals{}, Totals{}); err == nil {
		t.Fatal("want an error for a zero-day window")
	}
}
