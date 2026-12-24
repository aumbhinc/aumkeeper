package render

// TrialBalanceView is /ledger/trial-balance (#585). Amounts are already
// written in the business's currency.
type TrialBalanceView struct {
	Unavailable bool
	Error       string
	// OutOfBalance is set when the two sides differ. That is a fault, so
	// the page says so and shows no figures.
	OutOfBalance bool

	Date   string // YYYY-MM-DD, as in the date input
	Label  string // "Dec 31, 2026"; "" when the date could not be read
	CSVURL string

	Rows                    []TrialBalanceRow
	TotalDebit, TotalCredit string
}

// TrialBalanceRow is one account. Its balance is in Debit or Credit and the
// other is empty.
type TrialBalanceRow struct {
	Code, Name, Group string
	Debit, Credit     string
}
