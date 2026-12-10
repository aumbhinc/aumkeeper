package handlers

import "testing"

func TestCalculateMargin(t *testing.T) {
	d := calculateMargin("6", "10", "100")
	if !d.Ready || d.Margin != 40 || d.Profit != 4 || d.Revenue != 1000 || d.Total != 400 {
		t.Fatalf("unexpected result: %+v", d)
	}
	if d := calculateMargin("0", "10", "1"); !d.Ready || d.HasMarkup {
		t.Fatalf("zero cost: %+v", d)
	}
	if d := calculateMargin("12", "10", "2"); !d.Ready || d.Total != -4 {
		t.Fatalf("loss: %+v", d)
	}
	for _, v := range []string{"0", "-1", "NaN", "Inf", "bad"} {
		if calculateMargin("6", v, "1").Ready {
			t.Errorf("accepted invalid price %q", v)
		}
	}
}
