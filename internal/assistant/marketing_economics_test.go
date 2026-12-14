package assistant

import "testing"

func TestAssessCampaign(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input CampaignEconomics
		want  CampaignAssessment
	}{
		{"profitable", CampaignEconomics{10000, 6000, 1000, 3}, CampaignAssessment{3000, 334, true}},
		{"loss", CampaignEconomics{1000, 800, 500, 1}, CampaignAssessment{-300, 500, true}},
		{"no customers", CampaignEconomics{0, 0, 500, 0}, CampaignAssessment{-500, 0, false}},
		{"zero spend", CampaignEconomics{100, 50, 0, 1}, CampaignAssessment{50, 0, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AssessCampaign(tc.input)
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestAssessCampaignRejectsInvalidData(t *testing.T) {
	for _, e := range []CampaignEconomics{
		{-1, 0, 0, 0},
		{0, -1, 0, 0},
		{0, 0, -1, 0},
		{0, 0, 0, -1},
		{0, 1<<63 - 1, 1, 0},
	} {
		if _, err := AssessCampaign(e); err == nil {
			t.Fatal("expected invalid economics rejection")
		}
	}
}
