package success

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)

func ago(d time.Duration) *time.Time { t := now.Add(-d); return &t }

func base() Signals {
	return Signals{WorkspaceID: 1, Name: "Test", CreatedAt: now.Add(-time.Hour)}
}

func TestStages(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Signals)
		want Stage
	}{
		{"registered", func(s *Signals) {}, Registered},
		{"unclaimed", func(s *Signals) { s.Unclaimed = true; s.PlanActive = true }, Prepared},
		{"product", func(s *Signals) { s.FirstProductAt = ago(30 * time.Minute) }, Product},
		{"online, store off", func(s *Signals) {
			s.FirstProductAt, s.FirstPublishedAt, s.PublishedCount = ago(time.Minute), ago(time.Minute), 1
		}, Online},
		{"live", func(s *Signals) {
			s.FirstProductAt, s.FirstPublishedAt, s.PublishedCount, s.OrderableCount = ago(time.Minute), ago(time.Minute), 1, 1
			s.StoreEnabled = true
		}, Live},
		{"store on, nothing published is not live", func(s *Signals) {
			s.FirstProductAt, s.StoreEnabled = ago(time.Minute), true
		}, Product},
		{"first order", func(s *Signals) { s.StoreEnabled, s.PublishedCount, s.FirstOnlineAt = true, 1, ago(time.Minute) }, FirstOrder},
		{"counter sale without a store", func(s *Signals) { s.FirstProductAt, s.FirstPaidSaleAt = ago(time.Minute), ago(time.Minute) }, FirstSale},
		{"paying", func(s *Signals) { s.FirstPaidSaleAt, s.PlanActive = ago(time.Hour), true }, Paying},
		{"past due still counts as paying", func(s *Signals) { s.PlanPastDue = true }, Paying},
		{"growing", func(s *Signals) { s.PlanActive, s.SalesLast30 = true, GrowingSales }, Growing},
		{"selling without a plan is not growing", func(s *Signals) { s.FirstPaidSaleAt, s.SalesLast30 = ago(time.Hour), 50 }, FirstSale},
	}
	for _, tc := range cases {
		s := base()
		tc.mod(&s)
		if got := Classify(s, now).Stage; got != tc.want {
			t.Errorf("%s: got %s, want %s", tc.name, got.Label(), tc.want.Label())
		}
	}
}

func TestEveryStageHasANextAction(t *testing.T) {
	for _, st := range Stages() {
		c := Customer{Stage: st}
		if _, next := obstacle(c); next == "" {
			t.Errorf("%s has no next action", st.Label())
		}
		if st.Label() == "Unknown" {
			t.Errorf("stage %d has no label", st)
		}
	}
}

func TestStallAndEscalation(t *testing.T) {
	s := base()
	s.CreatedAt = now.Add(-10 * 24 * time.Hour)
	s.FirstProductAt = ago(50 * time.Hour)
	c := Classify(s, now)
	if !c.Stalled || c.NeedsPerson {
		t.Fatalf("50 h without progress: stalled=%v needs=%v", c.Stalled, c.NeedsPerson)
	}
	s.FirstProductAt = ago(80 * time.Hour)
	c = Classify(s, now)
	if !c.Stalled || !c.NeedsPerson || !strings.HasPrefix(c.Why, "No progress for") {
		t.Fatalf("80 h without progress: %+v", c)
	}
	// Recent activity (editing a product) is progress.
	s.LastActivityAt = ago(time.Hour)
	if c = Classify(s, now); c.Stalled {
		t.Fatal("activity an hour ago is not a stall")
	}
	// A paying business is never "stalled", and a prepared one waits on us.
	p := base()
	p.CreatedAt, p.PlanActive, p.PlanPaidAt = now.Add(-30*24*time.Hour), true, ago(30*24*time.Hour)
	if Classify(p, now).Stalled {
		t.Fatal("paying business marked stalled")
	}
	u := base()
	u.CreatedAt, u.Unclaimed = now.Add(-30*24*time.Hour), true
	if c := Classify(u, now); c.Stalled || c.NeedsPerson {
		t.Fatal("prepared workspace marked stalled")
	}
}

func TestObstacles(t *testing.T) {
	s := base()
	s.FirstProductAt, s.FirstPublishedAt, s.PublishedCount, s.StoreEnabled = ago(time.Minute), ago(time.Minute), 2, true
	c := Classify(s, now)
	if !strings.Contains(c.Obstacle, "nobody can order or ask") || !strings.Contains(c.Next, "quote requests") {
		t.Fatalf("service business with nothing orderable: %q / %q", c.Obstacle, c.Next)
	}

	// A quote item is a way to reach the business: nothing is in the way.
	s.InquiryCount = 1
	if c = Classify(s, now); c.Obstacle != "" || !strings.Contains(c.Next, "Share the store link") {
		t.Fatalf("store with a quote item: %q / %q", c.Obstacle, c.Next)
	}
	s.InquiryCount = 0

	s.OrderableCount = 2
	if c = Classify(s, now); c.Obstacle != "" || !strings.Contains(c.Next, "Share the store link") {
		t.Fatalf("live store: %q / %q", c.Obstacle, c.Next)
	}

	s.OrdersWaiting = 3
	c = Classify(s, now)
	if !c.NeedsPerson || c.Obstacle != "3 online orders waiting over 24 hours" {
		t.Fatalf("waiting orders: %+v", c)
	}

	s.PlanPastDue = true
	if c = Classify(s, now); c.Why != "Plan payment overdue" || !strings.Contains(c.Next, "overdue") {
		t.Fatalf("past due wins: %+v", c)
	}

	e := base()
	e.FirstProductAt, e.StoreEnabled = ago(time.Minute), true
	if c = Classify(e, now); c.Obstacle != "Store is on but shows nothing" {
		t.Fatalf("empty store: %q", c.Obstacle)
	}
}

func TestSortPutsPeopleFirst(t *testing.T) {
	mk := func(id int64, needs, stalled bool, idle time.Duration, since time.Duration) Customer {
		return Customer{Signals: Signals{WorkspaceID: id}, NeedsPerson: needs, Stalled: stalled, Idle: idle, StageSince: now.Add(-since)}
	}
	list := []Customer{
		mk(1, false, false, 0, 5*time.Hour),
		mk(2, false, true, 50*time.Hour, 0),
		mk(3, true, true, 90*time.Hour, 0),
		mk(4, false, false, 0, time.Hour),
		mk(5, false, true, 60*time.Hour, 0),
		mk(6, true, false, time.Hour, 0),
	}
	Sort(list)
	var got []int64
	for _, c := range list {
		got = append(got, c.WorkspaceID)
	}
	want := []int64{3, 6, 5, 2, 4, 1}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
	sum := Summarize(list)
	if sum.NeedsPerson != 2 || sum.Stalled != 3 {
		t.Fatalf("summary %+v", sum)
	}
}

func TestAgo(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Minute: "5 min", 3 * time.Hour: "3 h", 47 * time.Hour: "47 h", 96 * time.Hour: "4 days",
	} {
		if got := Ago(d); got != want {
			t.Errorf("Ago(%v) = %q, want %q", d, got, want)
		}
	}
}

// Online pickups are handed over in the pickup queue; a first order that is
// no longer open never asks anyone to fulfil it (review of #1195).
func TestFirstOrderPointsToPickupQueue(t *testing.T) {
	s := base()
	s.FirstOnlineAt, s.OpenPickups = ago(time.Hour), 1
	c := Classify(s, now)
	if c.Stage != FirstOrder || !strings.Contains(c.Next, "pickup queue") || strings.Contains(c.Next, "fulfill") {
		t.Fatalf("open first pickup: stage %v, %q", c.Stage, c.Next)
	}
	if _, body, ok := OwnerDraft(c); !ok || !strings.Contains(body, "Pickup queue") || strings.Contains(body, "fulfilled") {
		t.Fatalf("open first pickup draft: %q", body)
	}
	s.OpenPickups = 0
	c = Classify(s, now)
	if strings.Contains(c.Next, "fulfill") || strings.Contains(c.Next, "hand it over") {
		t.Fatalf("first order no longer open still asks to fulfil it: %q", c.Next)
	}
	if _, _, ok := OwnerDraft(c); ok {
		t.Fatal("no owner draft should ask to hand over an order that isn't open")
	}
}

func TestOwnerDraft(t *testing.T) {
	s := base()
	s.OrdersWaiting = 2
	subject, body, ok := OwnerDraft(Classify(s, now))
	if !ok || subject == "" || !strings.Contains(body, "2 online orders waiting") || !strings.Contains(body, "Pickup queue") {
		t.Fatalf("waiting orders draft: %q", body)
	}
	svc := base()
	svc.PublishedCount, svc.StoreEnabled = 1, true
	if _, body, _ := OwnerDraft(Classify(svc, now)); !strings.Contains(body, "Customers can ask for a quote") {
		t.Fatalf("service draft: %q", body)
	}
	u := base()
	u.Unclaimed = true
	if _, _, ok := OwnerDraft(Classify(u, now)); ok {
		t.Fatal("a prepared workspace has no owner to write to")
	}
	p := base()
	p.PlanActive = true
	if _, _, ok := OwnerDraft(Classify(p, now)); ok {
		t.Fatal("a paying business with no blocker gets no draft")
	}
}
