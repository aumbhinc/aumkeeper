// Package growth measures the journey from a public page through a demo or
// free tool to a first sale (#409), first-party and without identifiers.
//
// The one stored link to a person is users.signup_entry: a page key on the
// user's own row, removed with that user. Three things stay apart:
//   - anonymous visits: daily counts per entry path (growth_journey_counts).
//     No cookie, visitor id, IP address or input is stored (the endpoint's
//     rate limiter is in memory only), so there is nothing to delete. A browser that sends Global Privacy
//     Control or Do Not Track is not counted at all.
//   - activation: workspace_created and first_paid_sale rows in
//     growth_conversion_events, one per business.
//   - paid accounts: in_person_plan_activated rows in the same table.
//
// Events never carry what a visitor typed into a tool or the demo.
package growth

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Event is an anonymous journey event.
type Event string

const (
	LandingEntry  Event = "landing_entry"  // first public page of a browser tab
	DemoCompleted Event = "demo_completed" // finished the sample sale
	ToolCompleted Event = "tool_completed" // got a result from a free tool
)

// Unknown is the entry path of businesses set up before entry paths were
// recorded, or whose visitor declined measurement.
const Unknown = "unknown"

// RetentionDays is how long daily counts are kept.
const RetentionDays = 400

// ReportDays is the window of the entry-path report.
const ReportDays = 30

var fixedPaths = []string{
	"home", "audiences", "sale-demo", "about", "help", "tool-profit-margin", "tool-business-plan",
	"feature-orders", "feature-products", "feature-customers", "feature-staff", "connect",
}

// industrySlugs mirrors handlers.IndustrySlugs (kept here so this package
// does not import handlers); a test keeps them in step.
var industrySlugs = []string{"convenience-stores", "liquor-stores", "smoke-shops", "grocery-stores", "wholesale-distributors"}

// Paths lists every entry path, the only values ever stored.
func Paths() []string {
	out := append([]string{}, fixedPaths...)
	for _, s := range industrySlugs {
		out = append(out, "industry-"+s)
	}
	return out
}

// ValidPath reports whether p is a known entry path.
func ValidPath(p string) bool {
	for _, k := range Paths() {
		if p == k {
			return true
		}
	}
	return false
}

// ParseEvent returns the event named by s.
func ParseEvent(s string) (Event, bool) {
	switch e := Event(s); e {
	case LandingEntry, DemoCompleted, ToolCompleted:
		return e, true
	}
	return "", false
}

// SignupEntry is the entry path to remember for a sign-up: s when known,
// otherwise Unknown.
func SignupEntry(s string) string {
	if ValidPath(s) {
		return s
	}
	return Unknown
}

// Declined reports whether the browser asked not to be measured (Global
// Privacy Control or Do Not Track).
func Declined(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("Sec-GPC")) == "1" || strings.TrimSpace(r.Header.Get("DNT")) == "1"
}

// DB is what this package needs from pgxpool.Pool.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Record counts one anonymous event for a known path. Old days are deleted
// when a new daily counter starts.
func Record(ctx context.Context, db DB, now time.Time, path string, ev Event) error {
	if !ValidPath(path) {
		return fmt.Errorf("growth: unknown entry path")
	}
	if _, ok := ParseEvent(string(ev)); !ok {
		return fmt.Errorf("growth: unknown event")
	}
	day := now.UTC().Truncate(24 * time.Hour)
	var n int64
	err := db.QueryRow(ctx, `
		INSERT INTO growth_journey_counts (day, entry_path, event_type) VALUES ($1, $2, $3)
		ON CONFLICT (day, entry_path, event_type) DO UPDATE SET events = growth_journey_counts.events + 1
		RETURNING events`, day, path, string(ev)).Scan(&n)
	if err != nil {
		return fmt.Errorf("growth: record event: %w", err)
	}
	if n == 1 {
		if _, err := db.Exec(ctx, `DELETE FROM growth_journey_counts WHERE day < $1`, day.AddDate(0, 0, -RetentionDays)); err != nil {
			return fmt.Errorf("growth: purge old counts: %w", err)
		}
	}
	return nil
}

// RecordSignupEntry remembers the tab's first page for a person signing up.
// Only the first valid one is kept, so a later sign-in from another page does not change
// where the business came from.
func RecordSignupEntry(ctx context.Context, db DB, email, path string) error {
	if !ValidPath(path) {
		return nil // never lock in "unknown": a later real entry may still arrive
	}
	_, err := db.Exec(ctx, `UPDATE users SET signup_entry = $2 WHERE email = $1 AND (signup_entry IS NULL OR signup_entry = $3)`, email, path, Unknown)
	if err != nil {
		return fmt.Errorf("growth: record signup entry: %w", err)
	}
	return nil
}

// PathRow is one entry path's journey.
type PathRow struct {
	Path string
	// Anonymous visits (counts only).
	Visits, DemosCompleted, ToolsCompleted int64
	// Activation: businesses set up in the window, and how many of them
	// have taken a first paid sale.
	Workspaces, FirstSales int64
	// Paid: of those businesses, how many have an activated paid plan.
	PlansActivated int64
}

// Report lists every entry path with a count, most visits first, for the
// last ReportDays days ending at now. Conversions are cohorts: businesses
// set up in the window, with the later steps they have reached since.
func Report(ctx context.Context, db DB, now time.Time) ([]PathRow, error) {
	since := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -(ReportDays - 1))
	rows := map[string]*PathRow{}
	get := func(p string) *PathRow {
		if rows[p] == nil {
			rows[p] = &PathRow{Path: p}
		}
		return rows[p]
	}

	r, err := db.Query(ctx, `SELECT entry_path, event_type, SUM(events)::bigint FROM growth_journey_counts WHERE day >= $1 GROUP BY 1, 2`, since)
	if err != nil {
		return nil, fmt.Errorf("growth: visit counts: %w", err)
	}
	for r.Next() {
		var p, ev string
		var n int64
		if err := r.Scan(&p, &ev, &n); err != nil {
			r.Close()
			return nil, fmt.Errorf("growth: visit counts: %w", err)
		}
		switch Event(ev) {
		case LandingEntry:
			get(p).Visits += n
		case DemoCompleted:
			get(p).DemosCompleted += n
		case ToolCompleted:
			get(p).ToolsCompleted += n
		}
	}
	r.Close()
	if err := r.Err(); err != nil {
		return nil, fmt.Errorf("growth: visit counts: %w", err)
	}

	c, err := db.Query(ctx, `
		SELECT COALESCE(w.entry_path, $2), count(*)::bigint, count(fs.workspace_id)::bigint, count(pa.workspace_id)::bigint
		FROM growth_conversion_events w
		LEFT JOIN growth_conversion_events fs ON fs.workspace_id = w.workspace_id AND fs.event_type = 'first_paid_sale'
		LEFT JOIN growth_conversion_events pa ON pa.workspace_id = w.workspace_id AND pa.event_type = 'in_person_plan_activated'
		WHERE w.event_type = 'workspace_created' AND w.occurred_at >= $1
		GROUP BY 1`, since, Unknown)
	if err != nil {
		return nil, fmt.Errorf("growth: conversions: %w", err)
	}
	for c.Next() {
		var p string
		var a, b, d int64
		if err := c.Scan(&p, &a, &b, &d); err != nil {
			c.Close()
			return nil, fmt.Errorf("growth: conversions: %w", err)
		}
		row := get(p)
		row.Workspaces, row.FirstSales, row.PlansActivated = a, b, d
	}
	c.Close()
	if err := c.Err(); err != nil {
		return nil, fmt.Errorf("growth: conversions: %w", err)
	}

	out := make([]PathRow, 0, len(rows))
	for _, v := range rows {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Visits != out[j].Visits {
			return out[i].Visits > out[j].Visits
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

// Rate is n as a whole percent of of, or 0 when of is 0.
func Rate(n, of int64) int64 {
	if of <= 0 {
		return 0
	}
	return n * 100 / of
}

// Funnel is the whole journey for the last ReportDays days (#939), from an
// anonymous visit to a paying business. Visits are counts of browser tabs;
// signups are people who signed up themselves (invited teammates are not
// counted); businesses, first sales and paying businesses are the cohort of
// businesses set up in the window, as in Report. No stage carries anything
// that identifies a person.
type Funnel struct {
	Visits, Signups, Businesses, FirstSales, Paying int64
}

// FunnelStage is one step of a Funnel and how many of the step before it
// reached it.
type FunnelStage struct {
	Name  string
	Count int64
	// Rate is Count as a whole percent of the stage before; the first
	// stage has none.
	Rate    int64
	HasRate bool
}

// Stages lists the funnel in order.
func (f Funnel) Stages() []FunnelStage {
	steps := []struct {
		name string
		n    int64
	}{
		{"Visits", f.Visits},
		{"Sign-ups", f.Signups},
		{"Businesses set up", f.Businesses},
		{"First paid sale", f.FirstSales},
		{"Paying businesses", f.Paying},
	}
	out := make([]FunnelStage, len(steps))
	for i, s := range steps {
		out[i] = FunnelStage{Name: s.name, Count: s.n}
		if i > 0 {
			out[i].Rate, out[i].HasRate = Rate(s.n, steps[i-1].n), true
		}
	}
	return out
}

// Summarize adds the entry-path rows of Report into a Funnel. signups is
// counted separately (SignupCount): entry paths do not record it.
func Summarize(rows []PathRow, signups int64) Funnel {
	f := Funnel{Signups: signups}
	for _, r := range rows {
		f.Visits += r.Visits
		f.Businesses += r.Workspaces
		f.FirstSales += r.FirstSales
		f.Paying += r.PlansActivated
	}
	return f
}

// SignupCount is how many people signed up in the ReportDays days ending at
// now. Someone who joined only by invitation (a member or admin of another
// person's business, and owner of none) is not a sign-up.
func SignupCount(ctx context.Context, db DB, now time.Time) (int64, error) {
	since := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, -(ReportDays - 1))
	var n int64
	err := db.QueryRow(ctx, `
		SELECT count(*)::bigint FROM users u
		WHERE u.created_at >= $1 AND u.created_at < $2
		  AND NOT EXISTS (SELECT 1 FROM workspace_members m WHERE m.user_id = u.id AND m.role <> 'owner')`,
		since, now).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("growth: sign-ups: %w", err)
	}
	return n, nil
}

// FunnelReport is the Funnel for the ReportDays days ending at now.
func FunnelReport(ctx context.Context, db DB, now time.Time) (Funnel, error) {
	rows, err := Report(ctx, db, now)
	if err != nil {
		return Funnel{}, err
	}
	signups, err := SignupCount(ctx, db, now)
	if err != nil {
		return Funnel{}, err
	}
	return Summarize(rows, signups), nil
}
