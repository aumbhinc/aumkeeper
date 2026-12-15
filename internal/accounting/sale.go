package accounting

import (
	"errors"
	"math/big"
)

// SaleAccounts are resolved by the authorized tenant's posting configuration.
type SaleAccounts struct {
	Revenue, TaxPayable, Inventory, COGS int64
	// Receivable takes what the customer still owes. It is needed only
	// when a sale has an amount due (#577).
	Receivable int64
}

// Tender is one recorded payment and the account it lands in: cash on
// hand, a bank account for settled transfers, or processor clearing.
type Tender struct {
	AccountID int64
	Cents     int64
}

// SaleLines builds a fully paid sale's journal. See SaleLinesWithDue.
func SaleLines(a SaleAccounts, net, tax, cost int64, tenders []Tender) ([]Line, error) {
	return SaleLinesWithDue(a, net, tax, cost, tenders, 0)
}

// SaleLinesWithDue builds a sale's journal from net revenue, tax, the
// recorded tenders, the amount the customer still owes and the verified
// historical cost, all in cents:
//
//	Dr each tender's account      tender
//	Dr receivable                 due
//	   Cr revenue                 net
//	   Cr sales tax payable       tax
//	Dr cost of goods sold         cost
//	   Cr inventory               cost
//
// Tenders plus due must equal net plus tax exactly. Change handed back is
// not a tender: record only what was kept. Unknown cost must be resolved
// by the caller; zero is valid only when the actual cost is known to be
// zero.
func SaleLinesWithDue(a SaleAccounts, net, tax, cost int64, tenders []Tender, due int64) ([]Line, error) {
	if net < 0 || tax < 0 || cost < 0 || due < 0 {
		return nil, errors.New("negative sale amount")
	}
	var paid big.Int
	var lines []Line
	for _, t := range tenders {
		if t.AccountID <= 0 || t.Cents <= 0 {
			return nil, errors.New("invalid tender")
		}
		paid.Add(&paid, big.NewInt(t.Cents))
		lines = append(lines, Line{AccountID: t.AccountID, DebitCents: t.Cents})
	}
	owed := new(big.Int).Add(big.NewInt(net), big.NewInt(tax))
	settled := new(big.Int).Add(&paid, big.NewInt(due))
	if settled.Cmp(owed) != 0 {
		return nil, errors.New("tender total mismatch")
	}
	if due > 0 {
		if a.Receivable <= 0 {
			return nil, errors.New("missing receivable account")
		}
		lines = append(lines, Line{AccountID: a.Receivable, DebitCents: due})
	}
	if net > 0 {
		lines = append(lines, Line{AccountID: a.Revenue, CreditCents: net})
	}
	if tax > 0 {
		lines = append(lines, Line{AccountID: a.TaxPayable, CreditCents: tax})
	}
	if cost > 0 {
		lines = append(lines, Line{AccountID: a.COGS, DebitCents: cost}, Line{AccountID: a.Inventory, CreditCents: cost})
	}
	for _, l := range lines {
		if l.AccountID <= 0 {
			return nil, errors.New("missing posting account")
		}
	}
	return lines, nil
}
