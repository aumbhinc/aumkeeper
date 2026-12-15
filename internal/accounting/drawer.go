package accounting

import "errors"

// DrawerAccounts are the accounts the cash drawer posts to besides sales
// (#546). Cash is the till's cash on hand, the account cash tenders
// already debit. Transfers takes the other side of cash moved into or out
// of the till that is not a sale: the opening float, paid-ins and
// pay-outs. The drawer records only a free-text reason for them (a safe
// drop, change brought in, a courier paid), so they wait there for the
// owner to classify. OverShort takes the difference between the counted
// and the expected cash at close.
type DrawerAccounts struct {
	Cash, Transfers, OverShort int64
}

// ErrDrawerPosting means a drawer journal could not be built.
var ErrDrawerPosting = errors.New("accounting: invalid drawer posting")

func (a DrawerAccounts) valid() bool {
	return a.Cash > 0 && a.Transfers > 0 && a.OverShort > 0 &&
		a.Cash != a.Transfers && a.Cash != a.OverShort && a.Transfers != a.OverShort
}

// DrawerCashInLines moves cents into the till from outside the sales
// cycle (the opening float or a paid-in):
//
//	Dr cash on hand        cents
//	   Cr drawer transfers cents
func DrawerCashInLines(a DrawerAccounts, cents int64) ([]Line, error) {
	if !a.valid() || cents <= 0 {
		return nil, ErrDrawerPosting
	}
	return []Line{{AccountID: a.Cash, DebitCents: cents}, {AccountID: a.Transfers, CreditCents: cents}}, nil
}

// DrawerCashOutLines moves cents out of the till (a pay-out):
//
//	Dr drawer transfers cents
//	   Cr cash on hand     cents
func DrawerCashOutLines(a DrawerAccounts, cents int64) ([]Line, error) {
	if !a.valid() || cents <= 0 {
		return nil, ErrDrawerPosting
	}
	return []Line{{AccountID: a.Transfers, DebitCents: cents}, {AccountID: a.Cash, CreditCents: cents}}, nil
}

// DrawerVarianceLines brings cash on hand from the expected to the counted
// cash at close. A shortage debits over/short and credits cash; an
// overage does the reverse. No difference needs no journal (nil, nil).
func DrawerVarianceLines(a DrawerAccounts, expected, counted int64) ([]Line, error) {
	if !a.valid() || expected < -maxDrawerCents || expected > maxDrawerCents || counted < 0 || counted > maxDrawerCents {
		return nil, ErrDrawerPosting
	}
	switch diff := counted - expected; {
	case diff < 0:
		return []Line{{AccountID: a.OverShort, DebitCents: -diff}, {AccountID: a.Cash, CreditCents: -diff}}, nil
	case diff > 0:
		return []Line{{AccountID: a.Cash, DebitCents: diff}, {AccountID: a.OverShort, CreditCents: diff}}, nil
	}
	return nil, nil
}

// maxDrawerCents bounds drawer amounts so a difference cannot overflow.
const maxDrawerCents = 1 << 50
