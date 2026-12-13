package render

// PlanEvidence identifies the basis of a business plan recommendation.
type PlanEvidence string

const (
	EstablishedResearch  PlanEvidence = "Established research"
	ProfessionalStandard PlanEvidence = "Professional standard"
	PractitionerMethod   PlanEvidence = "Practitioner method"
	DocumentedCaseStudy  PlanEvidence = "Documented case study"
	EmergingResearch     PlanEvidence = "Emerging research"
	AumKeeperEstimate    PlanEvidence = "AumKeeper estimate"
	UntestedAssumption   PlanEvidence = "Untested assumption"
)

// Explanation describes what the label means for the reader.
func (e PlanEvidence) Explanation() string {
	switch e {
	case EstablishedResearch:
		return "Supported by established research. Check whether the findings apply to your situation."
	case ProfessionalStandard:
		return "Based on a published professional standard. Confirm which version and scope apply."
	case PractitionerMethod:
		return "A practical check you can run before committing money."
	case DocumentedCaseStudy:
		return "Drawn from a documented example. Results depend on the business and its circumstances."
	case EmergingResearch:
		return "Based on early findings that may change as more evidence becomes available."
	case AumKeeperEstimate:
		return "Based on the numbers you entered and AumKeeper’s planning rules."
	case UntestedAssumption:
		return "Confirm the details for your business before relying on this."
	}
	return ""
}

// PlanRecommendation pairs suggested work with its evidence basis.
type PlanRecommendation struct {
	Text     string
	Evidence PlanEvidence
}
