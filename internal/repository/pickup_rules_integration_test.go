package repository

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Each store's own pickup rules decide when its orders are cancelled, an
// order keeps the rules it was placed under, and stock returns once (#1556).
func TestPickupRulesPerStore(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	repo := NewPickupWorkflowRepository(New(pool))
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	one := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	run := func() {
		t.Helper()
		if _, err := repo.ExpireUnaccepted(ctx, time.Now(), 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	type shop struct {
		ws, tea int
		slug    string
		actor   domain.User
	}
	n := 0
	open := func(name string) shop {
		t.Helper()
		email := name + "-" + suffix + "@example.test"
		s := shop{ws: newWorkspace(t, ctx, pool, email).ID, slug: name + "-" + suffix}
		if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&s.actor.ID, &s.actor.Email); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, s.ws); err != nil {
			t.Fatal(err)
		}
		if err := SaveStorefront(ctx, pool, s.ws, Storefront{WorkspaceID: s.ws, Slug: s.slug, DisplayName: name, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, 'TEA', 'Tea', 5, 100, 'active', true, true, 5) RETURNING id`, s.ws).Scan(&s.tea); err != nil {
			t.Fatal(err)
		}
		return s
	}
	hours := func(h int) string { return time.Now().Add(time.Duration(h) * time.Hour).Format(time.RFC3339Nano) }
	place := func(s shop, age int) int {
		t.Helper()
		n++
		o, err := CreateGuestPickup(ctx, pool, GuestPickup{
			WorkspaceID: s.ws, Slug: s.slug, Name: "Ana Lee", Email: fmt.Sprintf("ana%d-%s@example.test", n, suffix), Phone: "555-0100",
			Token: fmt.Sprintf("pickup-rules-order-token-%s-%03d", suffix, n), ExpectedCents: 1000, UnitPrices: []int64{500},
			Items: []domain.OrderItem{{ProductID: s.tea, Quantity: 2}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `UPDATE orders SET created_at = $2 WHERE id = $1`, o.ID, hours(-age)); err != nil {
			t.Fatal(err)
		}
		return o.ID
	}
	book := func(s shop, order, endsIn int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO pickup_order_slots (order_id, workspace_id, slot_start, slot_end) VALUES ($1, $2, $3, $4)`,
			order, s.ws, hours(endsIn-1), hours(endsIn)); err != nil {
			t.Fatal(err)
		}
	}
	ready := func(s shop, order, ago int) {
		t.Helper()
		for i, a := range []string{"accept", "prepare", "ready"} {
			if _, err := repo.Transition(ctx, s.ws, order, PickupAction{Action: a, Version: i, EventKey: fmt.Sprintf("%s-%s-%d", a, suffix, order), EstimateMinutes: 10, Actor: s.actor}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := pool.Exec(ctx, `UPDATE pickup_workflows SET ready_at = $2 WHERE order_id = $1`, order, hours(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	save := func(s shop, p domain.PickupRules) {
		t.Helper()
		if err := SavePickupRules(ctx, pool, s.ws, s.actor, p); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what string, order int, cancelled bool) {
		t.Helper()
		if got := one(`SELECT status FROM orders WHERE id = $1`, order) == domain.OrderStatusCancelled; got != cancelled {
			t.Errorf("%s: cancelled=%t, want %t", what, got, cancelled)
		}
	}
	reason := func(order int) string {
		return one(`SELECT COALESCE(decline_reason, '') FROM pickup_workflows WHERE order_id = $1`, order)
	}

	quick, plain := open("quick"), open("plain")
	before := place(quick, 5) // placed under the defaults
	save(quick, domain.PickupRules{AcceptHours: 4, HoldBooked: true, CollectDays: 2, Note: "Call us first."})
	late, fresh, held := place(quick, 5), place(quick, 3), place(quick, 5)
	book(quick, held, 6)
	other := place(plain, 5)
	run()
	want("the promise made at checkout stands", before, false)
	want("past the store's 4 hours", late, true)
	want("inside the store's 4 hours", fresh, false)
	want("booked for later", held, false)
	want("another store keeps 48 hours", other, false)
	if got := reason(late); got != "Not accepted within 4 hours" {
		t.Errorf("reason %q", got)
	}

	// The hold on booked orders is the owner's choice too.
	save(quick, domain.PickupRules{AcceptHours: 4, CollectDays: 2})
	notHeld := place(quick, 5)
	book(quick, notHeld, 6)
	run()
	want("booked, but the store doesn't hold it", notHeld, true)

	// A ready order nobody collects is released, once, and not early.
	gone, soon, bookedLater, invoiced := place(quick, 80), place(quick, 80), place(quick, 80), place(quick, 80)
	save(quick, domain.PickupRules{AcceptHours: 4, CollectDays: 0})
	kept := place(quick, 80)
	book(quick, bookedLater, -10)
	for order, ago := range map[int]int{gone: 49, soon: 47, bookedLater: 49, invoiced: 49, kept: 2000} {
		ready(quick, order, ago)
	}
	legacy, unchosen := place(plain, 80), place(plain, 80)
	ready(plain, legacy, 2000)
	ready(plain, unchosen, 2000)
	if _, err := pool.Exec(ctx, `DELETE FROM pickup_order_rules WHERE order_id = $1`, legacy); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO invoices (workspace_id, order_id, number, amount, issue_date, due_date)
		SELECT workspace_id, id, 1, total, CURRENT_DATE, CURRENT_DATE FROM orders WHERE id = $1`, invoiced); err != nil {
		t.Fatal(err)
	}
	stock := func() string { return one(`SELECT stock_quantity::text FROM products WHERE id = $1`, quick.tea) }
	was, _ := strconv.Atoi(stock())
	run()
	want("past its 2 days, but only now reminded", gone, false)
	reminders := func(order int) string {
		return one(`SELECT count(*)::text FROM pickup_notifications WHERE order_id = $1 AND event = 'collect_reminder'`, order)
	}
	for order, n := range map[int]string{gone: "1", soon: "1", bookedLater: "0", invoiced: "0", kept: "0", legacy: "0", unchosen: "0"} {
		if got := reminders(order); got != n {
			t.Errorf("order %d: %s reminders, want %s", order, got, n)
		}
	}
	if got := one(`SELECT collect_days::text FROM pickup_order_rules WHERE order_id = $1`, unchosen); got != "0" {
		t.Errorf("a store that never chose keeps ready orders %s days, want 0 (never released)", got)
	}
	// A reminder alone releases nothing the rules keep.
	if _, err := pool.Exec(ctx, `INSERT INTO pickup_notifications (workspace_id, order_id, event, recipient)
		SELECT workspace_id, id, 'collect_reminder', 'x@example.test' FROM orders WHERE id = ANY($1)`, []int{bookedLater, kept, legacy, unchosen}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE pickup_notifications SET status = 'accepted', created_at = created_at - INTERVAL '25 hours', accepted_at = created_at - INTERVAL '25 hours'
		WHERE event = 'collect_reminder' AND workspace_id = ANY($1)`, []int{quick.ws, plain.ws}); err != nil {
		t.Fatal(err)
	}
	run()
	run()
	if got := reminders(gone); got != "1" {
		t.Errorf("%s reminders, want one", got)
	}
	want("ready and past its 2 days", gone, true)
	want("ready, not yet 2 days", soon, false)
	want("the days start at the booked time", bookedLater, false)
	want("invoiced", invoiced, false)
	want("0 days: kept", kept, false)
	want("placed before stores had rules", legacy, false)
	want("the owner never chose to release orders", unchosen, false)
	if got := stock(); got != strconv.Itoa(was+2) {
		t.Errorf("stock %d to %s, want one order of 2 back", was, got)
	}
	if got := reason(gone); got != "Not collected within 2 days" {
		t.Errorf("reason %q", got)
	}

	// The customer is told the truth about each: what will happen, and why.
	mailOf := func(order int, event string) PickupMail {
		t.Helper()
		id, err := strconv.Atoi(one(`SELECT id::text FROM pickup_notifications WHERE order_id = $1 AND event = $2`, order, event))
		if err != nil {
			t.Fatal(err)
		}
		m, err := loadPickupMail(ctx, pool, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := mailOf(gone, PickupEventCancelled); !m.Uncollected || !m.Expired {
		t.Errorf("released: %+v", m)
	}
	if m := mailOf(late, PickupEventCancelled); m.Uncollected || !m.Expired {
		t.Errorf("not accepted: %+v", m)
	}
	if m := mailOf(soon, PickupEventCollectReminder); m.CollectBy == "" || m.AcceptBy != "" {
		t.Errorf("ready email: collect by %q, accept by %q", m.CollectBy, m.AcceptBy)
	}
	if m := mailOf(fresh, PickupEventReceived); m.AcceptBy == "" || m.PolicyNote != "Call us first." {
		t.Errorf("confirmation: accept by %q, note %q", m.AcceptBy, m.PolicyNote)
	}
	for order, none := range map[int]bool{kept: true, legacy: true, unchosen: true, invoiced: true, soon: false} {
		ws := quick.ws
		if order == legacy || order == unchosen {
			ws = plain.ws
		}
		d, err := PickupDeadlinesFor(ctx, pool, ws, order)
		if err != nil || (d.CollectBy == nil) != none {
			t.Errorf("order %d: %+v %v", order, d, err)
		}
		queue, err := repo.Queue(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range queue {
			if row.OrderID == order && (row.CancelsAt == nil) != none {
				t.Errorf("staff queue, order %d: cancels at %v", order, row.CancelsAt)
			}
		}
	}

	// One store can't read another's, and a change is on record.
	if d, err := PickupDeadlinesFor(ctx, pool, plain.ws, soon); err != nil || d != (PickupDeadlines{}) {
		t.Errorf("another store read an order's rules: %+v %v", d, err)
	}
	if got := one(`SELECT count(*)::text FROM audit_events WHERE workspace_id = $1 AND subject = 'pickup rules'`, quick.ws); got != "3" {
		t.Errorf("audit rows %s, want one per change", got)
	}
	if got := one(`SELECT array_to_string(fields, '; ') FROM audit_events WHERE workspace_id = $1 AND subject = 'pickup rules' ORDER BY id LIMIT 1`, quick.ws); !strings.Contains(got, "48 to 4 hours") || strings.Contains(got, "Call us") {
		t.Errorf("audit fields %q", got)
	}
	if err := SavePickupRules(ctx, pool, quick.ws, quick.actor, domain.PickupRules{AcceptHours: 0}); err == nil {
		t.Error("0 hours to accept was saved")
	}

	// Only a reminder the mail server took a day ago releases an order. Any
	// other leaves it with staff, and no deadline is shown.
	save(quick, domain.PickupRules{AcceptHours: 4, CollectDays: 2})
	reminder := func(order int, status string, ago int) {
		t.Helper()
		if tag, err := pool.Exec(ctx, `UPDATE pickup_notifications SET status = $2::text, created_at = $3::timestamptz,
			accepted_at = CASE WHEN $2::text = 'accepted' THEN $3::timestamptz END
			WHERE order_id = $1 AND event = 'collect_reminder'`, order, status, hours(-ago)); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set reminder: %v %v", tag, err)
		}
	}
	// deadline is what the customer is told, checked against the staff list.
	deadline := func(order int) *time.Time {
		t.Helper()
		d, err := PickupDeadlinesFor(ctx, pool, quick.ws, order)
		if err != nil {
			t.Fatal(err)
		}
		queue, err := repo.Queue(ctx, quick.ws)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range queue {
			if row.OrderID == order {
				if (row.CancelsAt == nil) != (d.CollectBy == nil) || (d.CollectBy != nil && row.CancelsAt.Sub(*d.CollectBy).Abs() > time.Minute) {
					t.Errorf("order %d: staff see %v, the customer sees %v", order, row.CancelsAt, d.CollectBy)
				}
				return d.CollectBy
			}
		}
		t.Fatalf("order %d is not on the staff list", order)
		return nil
	}
	near := func(at *time.Time, in time.Duration) bool {
		return at != nil && (time.Until(*at)-in).Abs() < 5*time.Minute
	}
	taken, recent, failed, waiting, dropped := place(quick, 100), place(quick, 100), place(quick, 100), place(quick, 100), place(quick, 100)
	all := []int{taken, recent, failed, waiting, dropped}
	for _, order := range all {
		ready(quick, order, 80)
	}
	if at := deadline(taken); !near(at, 24*time.Hour) {
		t.Errorf("not reminded yet: %v, want a day from now", at)
	}
	run()
	reminder(taken, PickupMailAccepted, 25)
	reminder(recent, PickupMailAccepted, 23)
	reminder(failed, PickupMailFailed, 30)
	reminder(waiting, PickupMailPending, 30)
	reminder(dropped, PickupMailSuppressed, 30)
	if at := deadline(recent); !near(at, time.Hour) {
		t.Errorf("reminded 23 hours ago: %v, want an hour from now", at)
	}
	for name, order := range map[string]int{"failed": failed, "waiting": waiting, "dropped": dropped} {
		if at := deadline(order); at != nil {
			t.Errorf("%s reminder: a deadline of %v that nothing keeps", name, at)
		}
	}
	run()
	want("reminded 25 hours ago", taken, true)
	want("reminded 23 hours ago", recent, false)
	want("the reminder failed", failed, false)
	want("the reminder is waiting", waiting, false)
	want("the reminder was dropped", dropped, false)
	for _, order := range all {
		if got := reminders(order); got != "1" {
			t.Errorf("order %d: %s reminders, want one", order, got)
		}
	}
	// The reminder itself gives a full day, however late it goes out.
	if m, err := ClaimPickupMail(ctx, pool, quick.ws, waiting, PickupEventCollectReminder, time.Now()); err != nil || m.CollectBy == "" {
		t.Errorf("the reminder being sent has no deadline: %+v %v", m, err)
	}
	if at := deadline(waiting); !near(at, 24*time.Hour) {
		t.Errorf("reminder being sent: %v, want a day from now", at)
	}

	// Sent back to preparing and made ready again: the old reminder, sent or
	// failed, doesn't count and a new one goes out.
	twice, twiceFailed := place(quick, 100), place(quick, 100)
	ready(quick, twice, 80)
	ready(quick, twiceFailed, 80)
	run()
	for order, status := range map[int]string{twice: PickupMailAccepted, twiceFailed: PickupMailFailed} {
		reminder(order, status, 60)
		for i, a := range []string{"prepare", "ready"} {
			if _, err := repo.Transition(ctx, quick.ws, order, PickupAction{Action: a, Version: 3 + i, EventKey: fmt.Sprintf("again-%s-%s-%d", a, suffix, order), Actor: quick.actor}); err != nil {
				t.Fatal(err)
			}
		}
		if at := deadline(order); !near(at, 48*time.Hour) {
			t.Errorf("ready again: %v, want 2 days from now", at)
		}
		if _, err := pool.Exec(ctx, `UPDATE pickup_workflows SET ready_at = $2 WHERE order_id = $1`, order, hours(-49)); err != nil {
			t.Fatal(err)
		}
		run()
		run()
		want("ready again, reminded only the first time", order, false)
		if got := one(`SELECT count(*) || ' ' || min(status) || ' ' || bool_and(accepted_at IS NULL AND created_at > NOW() - INTERVAL '1 hour')
			FROM pickup_notifications WHERE order_id = $1 AND event = 'collect_reminder'`, order); got != "1 pending true" {
			t.Errorf("ready again: reminder %q, want a fresh one waiting", got)
		}
		reminder(order, PickupMailAccepted, 25)
		run()
		want("ready again and reminded again", order, true)
	}
}
