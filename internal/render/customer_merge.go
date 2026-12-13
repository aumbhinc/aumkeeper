package render

// CustomerMergeView is the duplicate review (/customers/duplicates) and the
// merge preview (/customers/merge) (#437).
type CustomerMergeView struct {
	Pairs         []DuplicatePairRow
	Keep, Drop    MergeCustomerCard
	Blockers      []string
	Notes         []string
	Version       string
	Error, Notice string
	CanMerge      bool
	SwapLink      string
}

type DuplicatePairRow struct {
	A, B    MergeCustomerCard
	Reasons string
}

type MergeCustomerCard struct {
	ID                                      int
	Name, Email, Phone, Address, Status     string
	PriceLevel, Since, Sales, Balance       string
	Orders, OpenOrders, Invoices, Documents int
	HasPhoto                                bool
}
