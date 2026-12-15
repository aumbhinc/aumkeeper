package render

// PricingCheckView is the pricing checks pages (#386): the start form and
// recent list when Check is nil, otherwise one set of checks.
type PricingCheckView struct {
	Notice, Error string
	Token         string // one-time key for the start form
	// Typed values, kept after an error or prefilled from a link.
	Label, Price, UnitCost, Fixed, Units string
	Recent                               []PricingCheckRow
	Check                                *PricingCheckDetail
}

// PricingCheckRow is a set of checks in the recent list.
type PricingCheckRow struct {
	ID          int
	Label, When string
	Price       string
	Status      string
}

// PricingLevelRow is one of the three volume rows.
type PricingLevelRow struct {
	Percent                int
	Units, Revenue, Profit string
	Loss                   bool
	Covers                 bool
	Verdict                string // "Covers break-even" or "Short by 12 units"
}

// PricingTable is the break-even figures and three rows at one price.
type PricingTable struct {
	Price, UnitCost, Contribution string
	ContributionLoss              bool
	BreakEven                     string // "120 units ($1,200.00 in sales)" or a sentence
	NoBreakEven                   bool
	Explanation                   string
	Rows                          []PricingLevelRow
}

// PricingCheckDetail is one set of checks and where the member is in it.
type PricingCheckDetail struct {
	ID                                    int
	Label, StartedBy, StartedAt           string
	Fixed, Units                          string
	Snapshot                              PricingTable
	Step                                  int // 1 to 4, or 5 once decided
	CostsVerified, CostsNote              string
	TestPrice                             string // typed or saved test price
	TestSaved                             bool
	Exploring                             bool // table below is an unsaved preview
	Test                                  *PricingTable
	Compared                              bool
	Decision, DecisionLabel, DecisionNote string
	DecidedAt                             string
	PlanPrice                             string
	PlanChanged                           bool   // plan price differs from the snapshot
	CanUpdatePlan                         bool   // decided "change" and not yet applied
	TestPriceValue                        string // saved test price as a plain amount for the form
}
