package domain

// Aum Influencer terminology (founder directive #1196, 20 Dec 2026).
//
// "Aum Influencer" is the display name for a professional outside a
// business (an accountant, developer, consultant, mentor, creator and so
// on) who creates value for it, for example by running named Aum tools
// under the owner's grant. It replaces "specialist" for that person only.
//
// It does not rename the paid plan: the $690/week per location plan is
// still "Specialist" (PlanSpecialist, TierSpecialist), and its stored
// values, prices, entitlements and agreements are unchanged. Stored and
// internal identifiers for the person (aum.RoleSpecialist, the
// specialist_id column and JSON field) also stay as they are, so records,
// routes and integrations keep working. See docs/aum-influencer.md.
const (
	// InfluencerName is how the product and documents name the person.
	InfluencerName = "Aum Influencer"
	// InfluencerPlural is the plural display name.
	InfluencerPlural = "Aum Influencers"
	// InfluencerTagline is the founder-approved line (#1196).
	InfluencerTagline = "Influence through value creation."
)
