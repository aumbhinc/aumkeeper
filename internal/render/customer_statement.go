package render

// CustomerStatementView is /customers/{id}/statement.
type CustomerStatementView struct {
	CustomerID   int
	CustomerName string
	// From and To are yyyy-mm-dd, as in the date inputs.
	From, To string
	Error    string

	Opening, Closing                   string
	Invoiced, Credited, Paid, Refunded string
	// Owing is set when the closing balance is above zero; Credit when the
	// customer is ahead (a negative balance).
	Owing, Credit bool
	Lines         []StatementLineRow
}

// StatementLineRow is one row of the statement, already formatted.
type StatementLineRow struct {
	Date, Description string
	// Charge is money added to the account (invoices, refunds); Reduction is
	// money taken off it (payments, credits). One of them is empty.
	Charge, Reduction, Balance string
}
