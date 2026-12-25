// Package success is the Founder Customer Success Command Center (#1192,
// Operation Aum Customer Success, slice 1): where every business stands on
// the commerce lifecycle, what is in its way and the one next action, read
// only from the business's own records.
//
// Nothing here sends a message, changes a record or calls an AI model. The
// rule is that no customer stays stuck without someone seeing it: a business
// that stops moving is flagged as stalled, and one that needs a person (an
// overdue plan payment, online orders left waiting, a long stall) is sorted
// to the top for the founder.
package success

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/repository"
)

// Stage is a step of the commerce lifecycle, in order.
type Stage int

const (
	Prepared   Stage = iota // unclaimed workspace prepared for a prospect
	Registered              // business set up, no product yet
	Product                 // has a product, none online
	Online                  // a product is online, the store is off
	Live                    // store on with a product for sale
	FirstOrder              // an online order came in, no paid sale yet
	FirstSale               // first paid sale recorded
	Paying                  // paid plan active
	Growing                 // paying and selling steadily
	stageCount
)

var stageLabels = [stageCount]string{
	"Prepared (unclaimed)", "Registered", "First product", "Product online", "Store live",
	"First order", "First paid sale", "Paying plan", "Growing",
}

// Label names the stage for the page.
func (s Stage) Label() string {
	if s < 0 || s >= stageCount {
		return "Unknown"
	}
	return stageLabels[s]
}

// Stages lists every stage in order.
func Stages() []Stage {
	out := make([]Stage, stageCount)
	for i := range out {
		out[i] = Stage(i)
	}
	return out
}

const (
	// StallAfter is how long without progress before a business is stalled.
	StallAfter = 48 * time.Hour
	// EscalateAfter is how long a stall lasts before it needs a person.
	EscalateAfter = 72 * time.Hour
	// OrderWaitLimit is how long an open online order may wait.
	OrderWaitLimit = 24 * time.Hour
	// GrowingSales is the paid sales in the last 30 days that make a paying
	// business "Growing". A working threshold, not a measured benchmark.
	GrowingSales = 10
)

// Signals are one business's facts, each read from its own records.
type Signals struct {
	WorkspaceID int64
	Name        string
	OwnerEmail  string
	Industry    string
	Unclaimed   bool
	CreatedAt   time.Time

	FirstProductAt *time.Time
	// FirstPublishedAt is when the earliest product customers can see now
	// was created. It is not when the business went online.
	FirstPublishedAt *time.Time
	PublishedCount   int // products customers can see in the store now, quote items included
	OrderableCount   int // of those, priced ones with pickup, delivery or shipping
	InquiryCount     int // of those, ones customers can ask a quote for
	StoreEnabled     bool
	StoreUpdatedAt   *time.Time
	FirstOnlineAt    *time.Time
	FirstPaidSaleAt  *time.Time // read from the orders, counter and online
	PaidSaleUntimed  bool       // has a paid sale whose time wasn't recorded
	WentOnlineAt     *time.Time // the recorded went_online event
	StaffPrepared    bool       // prepared by our team, claimed by the owner later
	PlanPaidAt       *time.Time // first activated plan order, or card subscription start
	PlanPastDue      bool
	PlanActive       bool
	OrdersWaiting    int // open online orders waiting longer than OrderWaitLimit, from their booked pickup time if any
	OpenPickups      int // open online orders of any age (cancelled and finished ones excluded)
	SalesLast30      int // fulfilled orders in the last 30 days
	LastActivityAt   *time.Time
}

// Customer is one business as the command center shows it.
type Customer struct {
	Signals
	Stage       Stage
	StageSince  time.Time
	Idle        time.Duration // since the last recorded activity
	Stalled     bool
	NeedsPerson bool
	Obstacle    string // empty when nothing is in the way
	Next        string // the one recommended next action
	Why         string // why it needs a person, when it does
}

// Classify places a business on the lifecycle at now.
func Classify(s Signals, now time.Time) Customer {
	c := Customer{Signals: s}
	at := func(t *time.Time) time.Time {
		if t == nil {
			return s.CreatedAt
		}
		return *t
	}

	switch {
	case s.Unclaimed:
		c.Stage, c.StageSince = Prepared, s.CreatedAt
	case s.PlanActive && s.SalesLast30 >= GrowingSales:
		c.Stage, c.StageSince = Growing, at(s.PlanPaidAt)
	case s.PlanActive || s.PlanPastDue:
		c.Stage, c.StageSince = Paying, at(s.PlanPaidAt)
	case s.HasPaidSale():
		c.Stage, c.StageSince = FirstSale, at(s.FirstPaidSaleAt)
	case s.FirstOnlineAt != nil:
		c.Stage, c.StageSince = FirstOrder, *s.FirstOnlineAt
	case s.StoreEnabled && s.PublishedCount > 0:
		since := at(s.FirstPublishedAt)
		if s.StoreUpdatedAt != nil && s.StoreUpdatedAt.After(since) {
			since = *s.StoreUpdatedAt
		}
		c.Stage, c.StageSince = Live, since
	case s.PublishedCount > 0:
		c.Stage, c.StageSince = Online, at(s.FirstPublishedAt)
	case s.FirstProductAt != nil:
		c.Stage, c.StageSince = Product, *s.FirstProductAt
	default:
		c.Stage, c.StageSince = Registered, s.CreatedAt
	}

	last := at(s.LastActivityAt)
	if c.StageSince.After(last) {
		last = c.StageSince
	}
	if now.After(last) {
		c.Idle = now.Sub(last)
	}
	c.Stalled = c.Stage != Prepared && c.Stage < Paying && c.Idle >= StallAfter

	c.Obstacle, c.Next = obstacle(c)
	switch {
	case s.PlanPastDue:
		c.NeedsPerson, c.Why = true, "Plan payment overdue"
	case s.OrdersWaiting > 0:
		c.NeedsPerson, c.Why = true, "Customers' orders are waiting"
	case c.Stalled && c.Idle >= EscalateAfter:
		c.NeedsPerson, c.Why = true, "No progress for "+Ago(c.Idle)
	}
	return c
}

// obstacle names what is in the business's way and the next action.
func obstacle(c Customer) (string, string) {
	s := c.Signals
	switch {
	case s.PlanPastDue:
		return "Plan payment is overdue", "Call the owner about the overdue plan payment"
	case s.OrdersWaiting > 0:
		return plural(s.OrdersWaiting, "online order") + " waiting over 24 hours",
			"Help the owner fulfill or cancel the waiting orders today"
	case c.Stage == Prepared:
		return "", "Demonstrate the prepared store and invite the owner to claim it"
	case s.StoreEnabled && s.PublishedCount == 0:
		return "Store is on but shows nothing", "Put one product online"
	case s.PublishedCount > 0 && s.OrderableCount == 0 && s.InquiryCount == 0:
		return "Every online product is show only, so nobody can order or ask",
			"Ask whether that is what the owner wants; if not, set products to Order online or Ask for a quote"
	}
	switch c.Stage {
	case Registered:
		return "No product yet", "Add the first product with a price"
	case Product:
		return "No product is online", "Publish one product to the online store"
	case Online:
		return "Store is off", "Choose the store web address and turn the store on"
	case Live:
		return "", "Share the store link with the owner's first customers"
	case FirstOrder:
		if s.OpenPickups > 0 {
			// Online pickups are handed over in the pickup queue; the
			// general order fulfilment action doesn't apply to them.
			return "First online order is waiting in the pickup queue",
				"Help the owner hand it over from the pickup queue (Orders, then Pickup queue)"
		}
		return "First online order finished without a recorded paid sale",
			"Check with the owner how the first online order was paid"
	case FirstSale:
		return "", "Check the first results with the owner; plan ordering opens when early access ends"
	case Paying:
		return "", "Review profit and repeat sales with the owner"
	case Growing:
		return "", "Ask what would help them grow next"
	}
	return "", ""
}

// OwnerDraft is a short email to the business owner about its blocker, for
// the founder to review and send from their own mail app. It is never sent
// automatically. ok is false when there is nothing to ask the owner to do.
func OwnerDraft(c Customer) (subject, body string, ok bool) {
	var problem, step string
	s := c.Signals
	switch {
	case s.PlanPastDue:
		problem, step = "your AumKeeper plan payment is overdue", "let me know a good time to settle it, or if anything about the plan isn't working for you"
	case s.OrdersWaiting > 0:
		problem, step = "you have "+plural(s.OrdersWaiting, "online order")+" waiting for more than a day", "open Orders in AumKeeper, then Pickup queue, and mark each order ready or hand it over, or cancel it, so your customers know where they stand"
	case c.Stage == Prepared:
		return "", "", false
	case s.StoreEnabled && s.PublishedCount == 0:
		problem, step = "your online store is on but shows nothing yet", "open a product and tick Show in online store"
	case s.PublishedCount > 0 && s.OrderableCount == 0 && s.InquiryCount == 0:
		problem, step = "customers can see your items online but can't order or ask about them yet", "if that isn't what you want, open a product and choose Order online, or Ask for a quote if it's a service"
	case c.Stage == Registered:
		problem, step = "your business is set up but has no products yet", "add your first product or service with a price; it takes about a minute"
	case c.Stage == Product:
		problem, step = "your products aren't online yet", "open a product and tick Show in online store"
	case c.Stage == Online:
		problem, step = "your online store is still switched off", "open Online store, choose your web address and turn the store on"
	case c.Stage == Live:
		problem, step = "your store is live and ready for its first customer", "share your store link with a few regular customers"
	case c.Stage == FirstOrder && s.OpenPickups > 0:
		problem, step = "you have your first online order", "when the customer collects it, open Orders, then Pickup queue, and hand it over with the payment so it counts as a sale"
	default:
		return "", "", false
	}
	subject = "Your AumKeeper store: one next step"
	body = "Hi,\n\nI noticed " + problem + ". The quickest next step: " + step + ".\n\n" +
		"Reply to this email or call me and I'll help you do it.\n\nThank you,\nAumKeeper"
	return subject, body, true
}

// Sort puts businesses that need a person first, then stalled ones (idle
// longest first), then the rest, newest progress first.
func Sort(list []Customer) {
	rank := func(c Customer) int {
		switch {
		case c.NeedsPerson:
			return 0
		case c.Stalled:
			return 1
		}
		return 2
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra < rb
		}
		if rank(a) < 2 && a.Idle != b.Idle {
			return a.Idle > b.Idle
		}
		return a.StageSince.After(b.StageSince)
	})
}

// Summary counts businesses by stage and by attention.
type Summary struct {
	ByStage     [stageCount]int
	NeedsPerson int
	Stalled     int
}

// Summarize counts list.
func Summarize(list []Customer) Summary {
	var s Summary
	for _, c := range list {
		s.ByStage[c.Stage]++
		if c.NeedsPerson {
			s.NeedsPerson++
		}
		if c.Stalled {
			s.Stalled++
		}
	}
	return s
}

// Count returns how many businesses are at stage st.
func (s Summary) Count(st Stage) int {
	if st < 0 || st >= stageCount {
		return 0
	}
	return s.ByStage[st]
}

// Ago is a short duration: "5 min", "3 h", "4 days".
func Ago(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// Limit is the most businesses one page loads.
const Limit = 500

// DB is what Load needs from pgxpool.Pool.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Load reads every business's signals (up to Limit, newest first) and
// classifies them at now. truncated is true when there were more.
func Load(ctx context.Context, db DB, now time.Time) (list []Customer, truncated bool, err error) {
	list, truncated, err = loadPage(ctx, db, now, nil)
	if err != nil {
		return nil, false, err
	}
	Sort(list)
	return list, truncated, nil
}

// LoadAll reads every business, Limit at a time, for background checks that
// must not stop at the newest Limit businesses. The list is not sorted.
func LoadAll(ctx context.Context, db DB, now time.Time) ([]Customer, error) {
	var all []Customer
	var after *Customer
	for {
		page, more, err := loadPage(ctx, db, now, after)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if !more || len(page) == 0 {
			return all, nil
		}
		after = &page[len(page)-1]
	}
}

// loadPage reads up to Limit businesses, newest first, that come after
// after in that order (nil for the first page). more is true when there are
// further businesses.
func loadPage(ctx context.Context, db DB, now time.Time, after *Customer) (list []Customer, more bool, err error) {
	var afterCreated *time.Time
	var afterID int64
	if after != nil {
		afterCreated, afterID = &after.CreatedAt, after.WorkspaceID
	}
	status := repository.EffectiveStatusSQL("s", "$2::timestamptz")
	// The same rule the public store uses to show a product: quote items
	// with no price count, age-restricted ones don't (#1164).
	const visible = `p.online_published AND p.status = 'active' AND p.online_price IS NOT NULL AND p.min_age IS NULL`
	rows, err := db.Query(ctx, `
		SELECT w.id, w.name, COALESCE(w.industry, ''), COALESCE(u.email, ''), COALESCE(w.unclaimed, false), w.created_at,
		       `+firstProductSQL+`,
		       (SELECT min(p.created_at) FROM products p WHERE p.workspace_id = w.id AND `+visible+`),
		       (SELECT count(*) FROM products p WHERE p.workspace_id = w.id AND `+visible+`),
		       (SELECT count(*) FROM products p WHERE p.workspace_id = w.id AND `+visible+`
		           AND p.online_price > 0 AND (p.online_pickup OR p.online_delivery OR p.online_shipping)),
		       (SELECT count(*) FROM products p WHERE p.workspace_id = w.id AND `+visible+` AND p.online_inquiry),
		       COALESCE(sf.enabled, false), sf.updated_at,
		       (SELECT min(o.created_at) FROM orders o WHERE o.workspace_id = w.id AND o.channel <> 'counter'
		           AND o.status <> 'cancelled'),
		       ps.first_at, COALESCE(ps.has AND ps.first_at IS NULL, false),
		       `+wentOnlineSQL("$6")+`,
		       `+preparedByStaffSQL+`,
		       LEAST((SELECT min(po.activated_at) FROM plan_orders po WHERE po.workspace_id = w.id),
		             CASE WHEN s.stripe_subscription_id IS NOT NULL THEN s.updated_at END),
		       COALESCE(`+status+` = 'past_due', false),
		       COALESCE(`+status+` = 'active', false),
		       (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id AND o.channel <> 'counter'
		           AND o.status = 'open'
		           -- The wait starts at the pickup time the customer booked, if
		           -- any: an order for Saturday isn't late on Thursday.
		           AND COALESCE((SELECT ps.slot_start FROM pickup_order_slots ps WHERE ps.order_id = o.id), o.created_at)
		               < $2::timestamptz - $3::interval
		           -- Marked ready: it waits for the customer, not the owner.
		           AND NOT EXISTS (SELECT 1 FROM pickup_workflows pw WHERE pw.order_id = o.id AND pw.stage = 'ready')),
		       (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id AND o.channel <> 'counter'
		           AND o.status = 'open'),
		       (SELECT count(*) FROM orders o WHERE o.workspace_id = w.id AND o.status = 'fulfilled'
		           AND o.updated_at >= $2::timestamptz - interval '30 days'),
		       GREATEST((SELECT max(o.updated_at) FROM orders o WHERE o.workspace_id = w.id),
		                (SELECT max(p.updated_at) FROM products p WHERE p.workspace_id = w.id),
		                sf.updated_at)
		FROM workspaces w
		LEFT JOIN users u ON u.id = w.created_by
		LEFT JOIN storefronts sf ON sf.workspace_id = w.id
		LEFT JOIN subscriptions s ON s.workspace_id = w.id`+paidSaleJoin+`
		WHERE $4::timestamptz IS NULL OR (w.created_at, w.id) < ($4::timestamptz, $5::bigint)
		ORDER BY w.created_at DESC, w.id DESC
		LIMIT $1`, Limit+1, now, fmt.Sprintf("%d seconds", int(OrderWaitLimit.Seconds())), afterCreated, afterID, repository.WentOnlineTrackedFrom)
	if err != nil {
		return nil, false, fmt.Errorf("success: load: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s Signals
		if err := rows.Scan(&s.WorkspaceID, &s.Name, &s.Industry, &s.OwnerEmail, &s.Unclaimed, &s.CreatedAt,
			&s.FirstProductAt, &s.FirstPublishedAt, &s.PublishedCount, &s.OrderableCount, &s.InquiryCount,
			&s.StoreEnabled, &s.StoreUpdatedAt, &s.FirstOnlineAt, &s.FirstPaidSaleAt, &s.PaidSaleUntimed, &s.WentOnlineAt, &s.StaffPrepared, &s.PlanPaidAt,
			&s.PlanPastDue, &s.PlanActive, &s.OrdersWaiting, &s.OpenPickups, &s.SalesLast30, &s.LastActivityAt); err != nil {
			return nil, false, fmt.Errorf("success: load: %w", err)
		}
		list = append(list, Classify(s, now))
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("success: load: %w", err)
	}
	if len(list) > Limit {
		list, more = list[:Limit], true
	}
	return list, more, nil
}
