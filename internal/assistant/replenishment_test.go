package assistant

import "testing"

func TestRecommendReplenishment(t *testing.T) {
	for _, tc := range []struct {
		in      ReplenishmentInput
		q, cost int64
	}{
		{ReplenishmentInput{10, 5, 3, 20, 100, 1000}, 8, 800},
		{ReplenishmentInput{10, 5, 3, 20, 100, 250}, 2, 200},
		{ReplenishmentInput{30, 0, 0, 20, 100, 1000}, 0, 0},
		{ReplenishmentInput{0, 0, 0, 20, 100, 0}, 0, 0},
	} {
		q, cost, err := RecommendReplenishment(tc.in)
		if err != nil || q != tc.q || cost != tc.cost {
			t.Fatalf("got %d %d %v; want %d %d", q, cost, err, tc.q, tc.cost)
		}
	}
	for _, in := range []ReplenishmentInput{
		{UnitCostCents: 0},
		{OnHand: -1, UnitCostCents: 1},
		{OnHand: 1<<63 - 1, Incoming: 1, UnitCostCents: 1},
		{Target: 1<<63 - 1, Reserved: 1, UnitCostCents: 1},
	} {
		if _, _, err := RecommendReplenishment(in); err == nil {
			t.Fatal("expected invalid input rejection")
		}
	}
}
