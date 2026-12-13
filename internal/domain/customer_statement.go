package domain

import "time"

// Statement line kinds. Amounts are signed by their effect on what the
// customer owes: invoices and refunds raise it, credits and payments lower it.
const (
	StatementInvoice = "invoice"
	StatementCredit  = "credit"  // value of returned or voided goods
	StatementPayment = "payment" // money received
	StatementRefund  = "refund"  // money handed back
)

// StatementLine is one dated movement on a customer's account.
type StatementLine struct {
	Date    time.Time
	Kind    string
	Invoice int    // invoice number the line belongs to
	Note    string // payment method, or "refund"/"void" for a credit
	Cents   int64  // effect on the balance owed
	Balance int64  // balance owed after this line
}

// CustomerStatement is one customer's account over a date range:
// Opening + the lines = Closing, all in cents owed to the business.
type CustomerStatement struct {
	From, To time.Time
	Opening  int64
	Lines    []StatementLine
	Closing  int64
	// Totals by kind (positive numbers) for the summary.
	Invoiced, Credited, Paid, Refunded int64
}

// Finish fills in running balances, totals and the closing balance.
func (s *CustomerStatement) Finish() {
	bal := s.Opening
	s.Invoiced, s.Credited, s.Paid, s.Refunded = 0, 0, 0, 0
	for i := range s.Lines {
		l := &s.Lines[i]
		bal += l.Cents
		l.Balance = bal
		switch l.Kind {
		case StatementInvoice:
			s.Invoiced += l.Cents
		case StatementCredit:
			s.Credited -= l.Cents
		case StatementPayment:
			s.Paid -= l.Cents
		case StatementRefund:
			s.Refunded += l.Cents
		}
	}
	s.Closing = bal
}
