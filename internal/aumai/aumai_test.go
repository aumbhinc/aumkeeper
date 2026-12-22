package aumai

import (
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/success"
)

func customer(id int64, f func(*success.Signals)) success.Customer {
	s := success.Signals{WorkspaceID: id, Name: "Secret Shop LLC", OwnerEmail: "owner@example.com",
		CreatedAt: time.Now().Add(-time.Hour)}
	if f != nil {
		f(&s)
	}
	return success.Classify(s, time.Now())
}

func codes(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, string(f.Code))
	}
	return out
}

func TestDetectFindsVerifiedFriction(t *testing.T) {
	now := time.Now()
	old := now.Add(-100 * time.Hour)
	list := []success.Customer{
		// Jared's shape: a service product online that nobody can order.
		customer(1, func(s *success.Signals) {
			s.FirstProductAt, s.FirstPublishedAt = &now, &now
			s.PublishedCount, s.OrderableCount, s.StoreEnabled = 1, 0, true
		}),
		customer(2, func(s *success.Signals) { s.OrdersWaiting = 2 }),
		customer(3, func(s *success.Signals) { s.PlanPastDue = true }),
		customer(4, func(s *success.Signals) { s.CreatedAt, s.LastActivityAt = old, &old }),
		customer(5, func(s *success.Signals) { s.StoreEnabled = true }),
		customer(6, func(s *success.Signals) { s.Unclaimed, s.StoreEnabled = true, true }), // prepared: skipped
		customer(7, nil), // new and moving: nothing
	}
	got := strings.Join(codes(Detect(list)), ",")
	// Critical first, then high, then routine; ties by business.
	want := "orders_waiting,nobody_can_order,plan_past_due,no_progress,store_empty"
	if got != want {
		t.Fatalf("Detect = %s, want %s", got, want)
	}
}

func TestEveryCodeSaysWhoActsAndHowItClears(t *testing.T) {
	for code, r := range rules {
		if r.Code != code || r.Problem == "" || r.Action == "" || r.Clears == "" || r.Recommend == "" {
			t.Errorf("%s: incomplete rule %+v", code, r)
		}
		switch r.Owner {
		case Engineering, Founder, Customer:
		default:
			t.Errorf("%s: owner %q", code, r.Owner)
		}
	}
	// Money and outreach are never engineering's or Aum AI's to decide.
	if RuleFor(PlanPastDue).Owner != Founder || RuleFor(NoProgress).Owner != Founder {
		t.Error("overdue plans and owner outreach need the founder")
	}
}

func TestDraftIsSanitized(t *testing.T) {
	c := customer(42, func(s *success.Signals) {
		n := time.Now()
		s.FirstProductAt, s.FirstPublishedAt = &n, &n
		s.PublishedCount, s.StoreEnabled = 3, true
	})
	fs := Detect([]success.Customer{c})
	if len(fs) != 1 || fs[0].Code != NobodyCanOrder {
		t.Fatalf("findings = %v", codes(fs))
	}
	d := Draft(7, fs[0].Code, fs[0].Evidence, time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC))
	all := d.Title + d.Body
	// A public issue names neither the business nor its id (review of #1203).
	for _, leak := range []string{"Secret Shop", "owner@example.com", "@", "42", "business #"} {
		if strings.Contains(all, leak) {
			t.Errorf("issue draft leaks %q:\n%s", leak, all)
		}
	}
	for _, want := range []string{"incident 7", "/admin/success", "published: 3", "orderable: 0", "stage: Store live", "#776"} {
		if !strings.Contains(all, want) {
			t.Errorf("issue draft lacks %q:\n%s", want, all)
		}
	}
}

func TestCheckpointBacksOff(t *testing.T) {
	if CheckpointEvery(5*time.Minute) != 2*time.Minute || CheckpointEvery(2*time.Hour) != 15*time.Minute {
		t.Error("checkpoints: every 2 minutes in the first hour, then every 15")
	}
}

// A store whose online items are all quote requests can be reached, so
// it is not "nobody can order" (#1195).
func TestQuoteStoreIsNotNobodyCanOrder(t *testing.T) {
	c := customer(43, func(s *success.Signals) {
		n := time.Now()
		s.FirstProductAt, s.FirstPublishedAt = &n, &n
		s.PublishedCount, s.InquiryCount, s.StoreEnabled = 2, 2, true
	})
	for _, f := range Detect([]success.Customer{c}) {
		if f.Code == NobodyCanOrder || f.Code == StoreEmpty {
			t.Fatalf("quote store flagged %s", f.Code)
		}
	}
}
