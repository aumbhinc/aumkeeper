package accounting

import (
	"errors"
	"testing"
	"time"
)

func TestDrawerLines(t *testing.T) {
	a := DrawerAccounts{Cash: 1, Transfers: 2, OverShort: 3}
	balanced := func(name string, lines []Line, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		j := Journal{WorkspaceID: 1, Date: time.Now(), SourceKey: name, Lines: lines}
		if err := j.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	in, err := DrawerCashInLines(a, 10000)
	balanced("float", in, err)
	if in[0] != (Line{AccountID: 1, DebitCents: 10000}) || in[1] != (Line{AccountID: 2, CreditCents: 10000}) {
		t.Errorf("float %+v", in)
	}
	out, err := DrawerCashOutLines(a, 500)
	balanced("payout", out, err)
	if out[0] != (Line{AccountID: 2, DebitCents: 500}) || out[1] != (Line{AccountID: 1, CreditCents: 500}) {
		t.Errorf("pay-out %+v", out)
	}
	short, err := DrawerVarianceLines(a, 17500, 17300)
	balanced("short", short, err)
	if short[0] != (Line{AccountID: 3, DebitCents: 200}) || short[1] != (Line{AccountID: 1, CreditCents: 200}) {
		t.Errorf("shortage %+v", short)
	}
	over, err := DrawerVarianceLines(a, 17500, 17800)
	balanced("over", over, err)
	if over[0] != (Line{AccountID: 1, DebitCents: 300}) || over[1] != (Line{AccountID: 3, CreditCents: 300}) {
		t.Errorf("overage %+v", over)
	}
	if lines, err := DrawerVarianceLines(a, 17500, 17500); lines != nil || err != nil {
		t.Errorf("no difference: %+v, %v", lines, err)
	}
	// A negative expected (refunds beyond the float) still balances.
	neg, err := DrawerVarianceLines(a, -100, 0)
	balanced("negative expected", neg, err)

	for name, f := range map[string]func() ([]Line, error){
		"zero in":         func() ([]Line, error) { return DrawerCashInLines(a, 0) },
		"negative out":    func() ([]Line, error) { return DrawerCashOutLines(a, -1) },
		"missing account": func() ([]Line, error) { return DrawerCashInLines(DrawerAccounts{Cash: 1, Transfers: 2}, 1) },
		"same account": func() ([]Line, error) {
			return DrawerCashOutLines(DrawerAccounts{Cash: 1, Transfers: 1, OverShort: 3}, 1)
		},
		"negative count": func() ([]Line, error) { return DrawerVarianceLines(a, 0, -1) },
		"huge expected":  func() ([]Line, error) { return DrawerVarianceLines(a, 1<<62, 0) },
	} {
		if _, err := f(); !errors.Is(err, ErrDrawerPosting) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
