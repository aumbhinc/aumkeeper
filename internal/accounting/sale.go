package accounting

import (
	"errors"
	"math/big"
)

// SaleAccounts are resolved by the authorized tenant's posting configuration.
type SaleAccounts struct {
	Revenue, TaxPayable, Inventory, COGS int64
}
type Tender struct {
	AccountID int64
	Cents     int64
}

// SaleLines builds a journal from net revenue, tax, recorded tenders and
// verified historical cost. Unknown cost must be resolved by the caller;
// zero is valid only when the actual cost is known to be zero.
func SaleLines(a SaleAccounts, net, tax, cost int64, tenders []Tender) ([]Line, error) {
	if net < 0 || tax < 0 || cost < 0 {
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
	due := new(big.Int).Add(big.NewInt(net), big.NewInt(tax))
	if paid.Cmp(due) != 0 {
		return nil, errors.New("tender total mismatch")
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
