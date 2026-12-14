package assistant

import "errors"

// CampaignEconomics uses reconciled, incremental amounts for the same
// currency and measurement window. Attributed revenue alone is insufficient.
type CampaignEconomics struct {
	IncrementalNetRevenueCents   int64
	IncrementalVariableCostCents int64
	AdSpendCents                 int64
	IncrementalCustomers         int64
}

type CampaignAssessment struct {
	ContributionCents    int64
	AcquisitionCostCents int64
	AcquisitionCostKnown bool
}

// AssessCampaign is advisory only. It cannot authorize or change ad spend.
func AssessCampaign(e CampaignEconomics) (CampaignAssessment, error) {
	if e.IncrementalNetRevenueCents < 0 || e.IncrementalVariableCostCents < 0 || e.AdSpendCents < 0 || e.IncrementalCustomers < 0 {
		return CampaignAssessment{}, errors.New("assistant: invalid campaign economics")
	}
	const max = int64(1<<63 - 1)
	if e.IncrementalVariableCostCents > max-e.AdSpendCents {
		return CampaignAssessment{}, errors.New("assistant: campaign cost overflow")
	}
	a := CampaignAssessment{
		ContributionCents: e.IncrementalNetRevenueCents - (e.IncrementalVariableCostCents + e.AdSpendCents),
	}
	if e.IncrementalCustomers > 0 {
		a.AcquisitionCostKnown = true
		a.AcquisitionCostCents = e.AdSpendCents / e.IncrementalCustomers
		if e.AdSpendCents%e.IncrementalCustomers != 0 {
			a.AcquisitionCostCents++
		}
	}
	return a, nil
}
