package accounting

import (
	"errors"
	"fmt"
	"math/big"
)

// Processor settlement (#546). A noncash sale is recorded when it is made:
// Dr recorded-tender clearing, Cr revenue (and tax). The processor later
// pays out in batches, minus its fee and any refunds it netted. Settlement
// moves money between balance-sheet accounts and the fee expense only. It
// never touches revenue, so a sale is recognized once, at the sale.
//
//	sale        Dr recorded clearing   100   Cr revenue 100
//	settlement  Dr in transit           97   Dr merchant fees 3   Cr recorded clearing 100
//	deposit     Dr bank                 97   Cr in transit 97
//
// Recorded clearing is what was charged and not yet settled; in transit is
// what the processor settled and has not yet reached the bank.

// SettlementAccounts are the accounts a settlement and its deposits use.
type SettlementAccounts struct {
	// Recorded is the recorded noncash tender clearing account that sales
	// debit and refunds credit.
	Recorded int64
	// InTransit holds settled money until the bank deposit is matched.
	InTransit int64
	// Fees is the merchant fee expense.
	Fees int64
	// Bank is the account the processor pays into.
	Bank int64
}

// Settlement errors. Wrapped errors keep these for errors.Is.
var (
	ErrSettlementInvalid  = errors.New("accounting: invalid settlement")
	ErrSettlementMismatch = errors.New("accounting: settlement net does not equal gross minus refunds minus fees")
	ErrSettlementNet      = errors.New("accounting: settlement pays out nothing or less than nothing")
)

// SettlementNet is gross minus refunds minus fees, in cents, computed
// without overflow. All inputs must be nonnegative.
func SettlementNet(gross, refunds, fee int64) (int64, error) {
	if gross < 0 || refunds < 0 || fee < 0 {
		return 0, fmt.Errorf("%w: negative amount", ErrSettlementInvalid)
	}
	net := new(big.Int).Sub(big.NewInt(gross), big.NewInt(refunds))
	net.Sub(net, big.NewInt(fee))
	if !net.IsInt64() {
		return 0, fmt.Errorf("%w: amount too large", ErrSettlementInvalid)
	}
	return net.Int64(), nil
}

// SettlementLines builds one settlement's journal from the processor's
// statement, in cents:
//
//	Dr in transit            net            (what the processor will pay out)
//	Dr merchant fees         fee
//	Dr recorded clearing     refunds        (refunds the processor netted)
//	   Cr recorded clearing  gross          (sales the processor settled)
//
// The statement's own net must equal gross - refunds - fee exactly: a
// one-cent difference is an error with the exact difference, never absorbed.
// A settlement that pays out nothing or less (net <= 0) is refused; the
// processor debiting the bank is not supported yet.
func SettlementLines(a SettlementAccounts, gross, refunds, fee, statedNet int64) ([]Line, error) {
	net, err := SettlementNet(gross, refunds, fee)
	if err != nil {
		return nil, err
	}
	if net != statedNet {
		return nil, fmt.Errorf("%w: statement says %d, computed %d, difference %d cents", ErrSettlementMismatch, statedNet, net, statedNet-net)
	}
	if net <= 0 {
		return nil, fmt.Errorf("%w: net %d", ErrSettlementNet, net)
	}
	if a.Recorded <= 0 || a.InTransit <= 0 || (fee > 0 && a.Fees <= 0) {
		return nil, fmt.Errorf("%w: missing account", ErrSettlementInvalid)
	}
	lines := []Line{{AccountID: a.InTransit, DebitCents: net}}
	if fee > 0 {
		lines = append(lines, Line{AccountID: a.Fees, DebitCents: fee})
	}
	// Refunds and the settled gross are separate lines on the recorded
	// clearing account, so a report can drill into each.
	if refunds > 0 {
		lines = append(lines, Line{AccountID: a.Recorded, DebitCents: refunds})
	}
	lines = append(lines, Line{AccountID: a.Recorded, CreditCents: gross})
	return lines, nil
}

// DepositLines moves matched bank money out of in transit:
//
//	Dr bank        cents
//	   Cr in transit  cents
func DepositLines(a SettlementAccounts, cents int64) ([]Line, error) {
	if cents <= 0 || a.Bank <= 0 || a.InTransit <= 0 || a.Bank == a.InTransit {
		return nil, fmt.Errorf("%w: deposit %d", ErrSettlementInvalid, cents)
	}
	return []Line{{AccountID: a.Bank, DebitCents: cents}, {AccountID: a.InTransit, CreditCents: cents}}, nil
}

// ReverseLines swaps the sides of every line, for a reversing journal.
func ReverseLines(lines []Line) []Line {
	out := make([]Line, len(lines))
	for i, l := range lines {
		out[i] = Line{AccountID: l.AccountID, DebitCents: l.CreditCents, CreditCents: l.DebitCents}
	}
	return out
}
