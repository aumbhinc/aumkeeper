package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type fakePayments struct {
	repository.PlanPaymentRepository
	got []domain.PlanPaymentInput
	res domain.PlanPaymentResult
	err error
}

func (f *fakePayments) Record(_ context.Context, in domain.PlanPaymentInput, _ time.Time) (domain.PlanPaymentResult, error) {
	f.got = append(f.got, in)
	return f.res, f.err
}

func paymentService(p *fakePayments) (*BillingService, *invoiceMail) {
	box := &invoiceMail{}
	svc := NewBillingService(&invoiceRepo{}, nil,
		BillingConfig{BaseURL: "https://app.test", SalesEmail: "sales@aumkeeper.test"}).WithMailer(box).WithPlanPayments(p)
	svc.now = func() time.Time { return time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC) }
	return svc, box
}

func TestRecordPlanPaymentChecksInput(t *testing.T) {
	ctx, staff := context.Background(), domain.User{Email: "staff@aumkeeper.test"}
	ok := domain.PlanPaymentInput{OrderID: 42, Kind: domain.PlanPaymentReceived, AmountCents: 3450, Method: "cash", Key: "k"}
	for name, c := range map[string]struct {
		mutate func(*domain.PlanPaymentInput)
		want   PaymentError
	}{
		"zero amount":  {func(in *domain.PlanPaymentInput) { in.AmountCents = 0 }, PayErrAmount},
		"huge amount":  {func(in *domain.PlanPaymentInput) { in.AmountCents = maxPaymentCents + 1 }, PayErrAmount},
		"no method":    {func(in *domain.PlanPaymentInput) { in.Method = "crypto" }, PayErrMethod},
		"unknown kind": {func(in *domain.PlanPaymentInput) { in.Kind = "charge" }, PayErrKind},
		"no form key":  {func(in *domain.PlanPaymentInput) { in.Key = " " }, PayErrForm},
		"25 periods":   {func(in *domain.PlanPaymentInput) { in.Periods = 25 }, PayErrPeriods},
	} {
		repo := &fakePayments{}
		svc, box := paymentService(repo)
		in := ok
		c.mutate(&in)
		if _, err := svc.RecordPlanPayment(ctx, staff, in); !errors.Is(err, c.want) {
			t.Errorf("%s: err %v, want %v", name, err, c.want)
		}
		if len(repo.got) != 0 || len(box.sent) != 0 {
			t.Errorf("%s: recorded %d, mailed %d", name, len(repo.got), len(box.sent))
		}
	}

	// A long reference is cut between characters, never inside one.
	repo := &fakePayments{}
	svc, _ := paymentService(repo)
	in := ok
	in.Reference = "x" + strings.Repeat("é", 250)
	if _, err := svc.RecordPlanPayment(ctx, staff, in); err != nil {
		t.Fatal(err)
	}
	if want := "x" + strings.Repeat("é", 199); repo.got[0].Reference != want {
		t.Errorf("long reference stored as %q", repo.got[0].Reference)
	}

	// Ledger refusals become messages the admin page can show.
	for repoErr, want := range map[error]error{
		repository.ErrPaymentOverBalance:    PayErrOverDue,
		repository.ErrRefundOverPaid:        PayErrOverPaid,
		repository.ErrRefundSuperseded:      PayErrSuperseded,
		repository.ErrRefundUntracked:       PayErrUntracked,
		repository.ErrRefundCardPlan:        PayErrCardPlan,
		repository.ErrOrderClosed:           PayErrClosed,
		repository.ErrPaymentKeyReused:      PayErrForm,
		repository.ErrPlanPaymentKeyChanged: PayErrChanged,
		repository.ErrNotFound:              ErrOrderNotFound,
	} {
		svc, box := paymentService(&fakePayments{err: repoErr})
		if _, err := svc.RecordPlanPayment(ctx, staff, ok); !errors.Is(err, want) {
			t.Errorf("%v: err %v, want %v", repoErr, err, want)
		}
		if len(box.sent) != 0 {
			t.Errorf("%v: a refused entry sent mail", repoErr)
		}
	}

	// Without the ledger nothing is recorded.
	svc = NewBillingService(&invoiceRepo{}, nil, BillingConfig{})
	if _, err := svc.RecordPlanPayment(ctx, staff, ok); !errors.Is(err, PayErrOff) {
		t.Errorf("no ledger: err %v", err)
	}
}

func TestPlanPaymentReceipts(t *testing.T) {
	ctx, staff := context.Background(), domain.User{Email: "staff@aumkeeper.test"}
	order := domain.PlanOrder{ID: 42, WorkspaceName: "Corner Shop", Plan: domain.PlanStandard,
		Locations: 1, CreatedByEmail: "owner@shop.test"}
	through := time.Date(2027, 2, 16, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		res  domain.PlanPaymentResult
		want []string
	}{
		{"partial", domain.PlanPaymentResult{Order: order, DueCents: 13800, PaidCents: 6900,
			Payment: domain.PlanPayment{ID: 7, Kind: domain.PlanPaymentReceived, AmountCents: 6900}},
			[]string{"Receipt:       AK-000042-7", "Amount paid:   $69.00", "Paid so far:   $69.00 of $138.00", "Balance due: $69.00"}},
		{"paid in full", domain.PlanPaymentResult{Order: order, DueCents: 13800, PaidCents: 13800, Activated: true, PaidThrough: &through,
			Payment: domain.PlanPayment{ID: 8, Kind: domain.PlanPaymentReceived, AmountCents: 6900}},
			[]string{"Paid in full", "active until 16 Feb 2027"}},
		{"partial refund", domain.PlanPaymentResult{Order: order, DueCents: 13800, PaidCents: 13300,
			Payment: domain.PlanPayment{ID: 9, Kind: domain.PlanPaymentRefund, AmountCents: 500}},
			[]string{"Refund issued.", "Refunded:      $5.00", "dates are unchanged"}},
		{"refund ends plan", domain.PlanPaymentResult{Order: order, DueCents: 13800, Reversed: true, Ended: true,
			Payment: domain.PlanPayment{ID: 10, Kind: domain.PlanPaymentRefund, AmountCents: 13300}},
			[]string{"refunded in full", "paid plan has ended"}},
		{"refund restores the trial", domain.PlanPaymentResult{Order: order, DueCents: 6900, Reversed: true,
			Payment: domain.PlanPayment{ID: 11, Kind: domain.PlanPaymentRefund, AmountCents: 6900}},
			[]string{"refunded in full", "back on the trial or plan it had before"}},
	}
	for _, c := range cases {
		repo := &fakePayments{res: c.res}
		svc, box := paymentService(repo)
		if _, err := svc.RecordPlanPayment(ctx, staff, domain.PlanPaymentInput{OrderID: 42, Kind: c.res.Payment.Kind,
			AmountCents: c.res.Payment.AmountCents, Method: "cash", Key: "k"}); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if repo.got[0].RecordedBy != staff.Email {
			t.Errorf("%s: recorded by %q", c.name, repo.got[0].RecordedBy)
		}
		if len(box.sent) != 1 || box.sent[0].To != "owner@shop.test" {
			t.Fatalf("%s: sent %+v", c.name, box.sent)
		}
		for _, w := range c.want {
			if !strings.Contains(box.sent[0].Body, w) {
				t.Errorf("%s: receipt lacks %q:\n%s", c.name, w, box.sent[0].Body)
			}
		}
	}

	// A resubmitted form sends no second receipt.
	svc, box := paymentService(&fakePayments{res: domain.PlanPaymentResult{Order: order, Duplicate: true}})
	if _, err := svc.RecordPlanPayment(ctx, staff, domain.PlanPaymentInput{OrderID: 42, Kind: domain.PlanPaymentReceived,
		AmountCents: 100, Method: "cash", Key: "k"}); err != nil || len(box.sent) != 0 {
		t.Errorf("duplicate: err %v, sent %d", err, len(box.sent))
	}
}
