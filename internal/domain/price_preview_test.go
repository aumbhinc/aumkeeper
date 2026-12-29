package domain

import (
	"math"
	"testing"
)

func TestPreviewPrice(t *testing.T) {
	c := int64(100)
	for _, tc := range []struct {
		old   int64
		cost  *int64
		kind  PriceChangeKind
		value int64
		want  PricePreview
	}{
		{101, nil, ChangeBasisPoints, -5000, PricePreview{101, 51, true, false, false}},
		{101, &c, ChangeBasisPoints, 5000, PricePreview{101, 152, false, false, true}},
		{100, &c, AddCents, -50, PricePreview{100, 50, false, true, false}},
		{100, &c, AddCents, -51, PricePreview{100, 49, false, true, true}},
		{0, &c, TargetMarginBasisPoints, 3000, PricePreview{0, 143, false, false, true}},
		{100, &c, TargetMarginBasisPoints, 2000, PricePreview{100, 125, false, false, false}},
		{math.MaxInt64, nil, ChangeBasisPoints, 0, PricePreview{math.MaxInt64, math.MaxInt64, true, false, false}},
	} {
		got, err := PreviewPrice(tc.old, tc.cost, tc.kind, tc.value)
		if err != nil || got != tc.want {
			t.Errorf("%+v got %+v %v", tc, got, err)
		}
	}
	for _, tc := range []struct {
		kind  PriceChangeKind
		value int64
	}{
		{AddCents, -101}, {AddCents, math.MaxInt64}, {ChangeBasisPoints, -10001}, {TargetMarginBasisPoints, 10000}, {TargetMarginBasisPoints, -1}, {"", 0},
	} {
		if _, err := PreviewPrice(100, &c, tc.kind, tc.value); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
	if p, err := PreviewPrice(100, nil, TargetMarginBasisPoints, 1000); err == nil || !p.MissingCost {
		t.Fatal("missing cost must block margin")
	}
}
