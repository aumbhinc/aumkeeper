package accounting

import (
	"errors"
	"math"
	"testing"
	"time"
)

func validDate() time.Time { return time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC) }

var settleAccounts = SettlementAccounts{Recorded: 1, InTransit: 2, Fees: 3, Bank: 4}

func sides(lines []Line) (debit, credit int64) {
	for _, l := range lines {
		debit += l.DebitCents
		credit += l.CreditCents
	}
	return
}

// $100 sale, $3 fee, $97 net: the settlement clears $100 of recorded
// tenders, books $3 of fees and $97 in transit. No revenue account appears,
// so revenue is recognized once, at the sale.
func TestSettlementLinesHundredThreeNinetySeven(t *testing.T) {
	lines, err := SettlementLines(settleAccounts, 10_000, 0, 300, 9_700)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64][2]int64{2: {9_700, 0}, 3: {300, 0}, 1: {0, 10_000}}
	if len(lines) != len(want) {
		t.Fatalf("%d lines: %+v", len(lines), lines)
	}
	for _, l := range lines {
		if w, ok := want[l.AccountID]; !ok || w != [2]int64{l.DebitCents, l.CreditCents} {
			t.Errorf("unexpected line %+v", l)
		}
	}
	if d, c := sides(lines); d != c {
		t.Errorf("debits %d, credits %d", d, c)
	}
}

// Refunds the processor netted come off the same batch: $200 sold, $50
// refunded, $6 fee, $144 paid out.
func TestSettlementLinesWithRefunds(t *testing.T) {
	lines, err := SettlementLines(settleAccounts, 20_000, 5_000, 600, 14_400)
	if err != nil {
		t.Fatal(err)
	}
	if d, c := sides(lines); d != c || d != 20_000 {
		t.Errorf("debits %d, credits %d, want both 20000", d, c)
	}
	var recorded int64
	for _, l := range lines {
		if l.AccountID == 1 {
			recorded += l.CreditCents - l.DebitCents
		}
	}
	if recorded != 15_000 {
		t.Errorf("recorded clearing falls by %d, want 15000", recorded)
	}
	if err := (Journal{WorkspaceID: 1, Date: validDate(), SourceKey: "settlement:x:1", Lines: lines}).Validate(); err != nil {
		t.Errorf("journal invalid: %v", err)
	}
}

// A one-cent difference between the processor's stated net and gross minus
// refunds minus fees is refused with the exact difference.
func TestSettlementLinesRefuseOneCentMismatch(t *testing.T) {
	for _, stated := range []int64{9_699, 9_701} {
		_, err := SettlementLines(settleAccounts, 10_000, 0, 300, stated)
		if !errors.Is(err, ErrSettlementMismatch) {
			t.Errorf("stated %d: %v", stated, err)
		}
	}
	for name, c := range map[string][4]int64{
		"net zero":     {300, 0, 300, 0},
		"net negative": {300, 200, 300, -200},
		"fee over":     {1_000, 0, 1_001, -1},
	} {
		if _, err := SettlementLines(settleAccounts, c[0], c[1], c[2], c[3]); !errors.Is(err, ErrSettlementNet) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string][3]int64{
		"negative gross":  {-1, 0, 0},
		"negative refund": {10, -1, 0},
		"negative fee":    {10, 0, -1},
	} {
		if _, err := SettlementLines(settleAccounts, c[0], c[1], c[2], 0); !errors.Is(err, ErrSettlementInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := SettlementNet(math.MaxInt64, 0, 0); err != nil {
		t.Errorf("largest gross: %v", err)
	}
	if _, err := SettlementNet(math.MinInt64+1, 0, 0); !errors.Is(err, ErrSettlementInvalid) {
		t.Errorf("negative extreme: %v", err)
	}
}

func TestDepositLinesAndReverse(t *testing.T) {
	lines, err := DepositLines(settleAccounts, 9_700)
	if err != nil {
		t.Fatal(err)
	}
	if lines[0].AccountID != 4 || lines[0].DebitCents != 9_700 || lines[1].AccountID != 2 || lines[1].CreditCents != 9_700 {
		t.Errorf("deposit lines %+v", lines)
	}
	back := ReverseLines(lines)
	if back[0].CreditCents != 9_700 || back[1].DebitCents != 9_700 || lines[0].DebitCents != 9_700 {
		t.Errorf("reverse lines %+v (original changed: %+v)", back, lines)
	}
	for _, bad := range []int64{0, -5} {
		if _, err := DepositLines(settleAccounts, bad); !errors.Is(err, ErrSettlementInvalid) {
			t.Errorf("deposit %d: %v", bad, err)
		}
	}
	if _, err := DepositLines(SettlementAccounts{InTransit: 2, Bank: 2}, 100); !errors.Is(err, ErrSettlementInvalid) {
		t.Errorf("bank equal to in transit: %v", err)
	}
}
