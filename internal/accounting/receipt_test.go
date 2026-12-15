package accounting

import (
	"errors"
	"testing"
	"time"
)

func TestReceiptLines(t *testing.T) {
	r := Receipt{WorkspaceID: 1, Key: "k", Date: time.Now(), TotalCents: 35000,
		Splits: []Split{{AccountID: 16, Cents: 24000}, {AccountID: 62, Cents: 6000}, {AccountID: 63, Cents: 5000}},
		Paid:   true, PaymentAccountID: 11}
	lines, err := ReceiptLines(r, 21)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 4 || lines[3] != (Line{AccountID: 11, CreditCents: 35000}) {
		t.Fatalf("lines %+v", lines)
	}
	r.Paid = false
	if lines, _ := ReceiptLines(r, 21); lines[3] != (Line{AccountID: 21, CreditCents: 35000}) {
		t.Fatalf("unpaid credits %+v", lines[3])
	}
	for name, mutate := range map[string]func(*Receipt){
		"one cent over":  func(r *Receipt) { r.TotalCents++ },
		"one cent under": func(r *Receipt) { r.TotalCents-- },
	} {
		x := r
		mutate(&x)
		if _, err := ReceiptLines(x, 21); !errors.Is(err, ErrAllocationGap) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, mutate := range map[string]func(*Receipt){
		"zero split":     func(r *Receipt) { r.Splits = []Split{{AccountID: 16, Cents: 0}} },
		"negative split": func(r *Receipt) { r.Splits = []Split{{AccountID: 16, Cents: 36000}, {AccountID: 62, Cents: -1000}} },
		"no splits":      func(r *Receipt) { r.Splits = nil },
		"zero total":     func(r *Receipt) { r.TotalCents = 0 },
		"no payable":     func(r *Receipt) {},
	} {
		x := r
		x.Splits = append([]Split(nil), r.Splits...)
		mutate(&x)
		payable := int64(21)
		if name == "no payable" {
			payable = 0
		}
		if _, err := ReceiptLines(x, payable); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
