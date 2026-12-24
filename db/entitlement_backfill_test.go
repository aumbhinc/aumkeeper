package db

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// privateSchemaPool returns a pool on a new, empty schema of the test
// database (other test packages share it) and drops the schema afterwards.
func privateSchemaPool(t *testing.T, ctx context.Context, url, schema string) *pgxpool.Pool {
	t.Helper()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if _, err := admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE; CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// The migrations of #730 run on a database that already has businesses:
// the backfill gives each one a grant counted from the day it was created,
// so older ones are already past the month, a legacy paid plan and an
// in-person agreement keep exactly what they had, and nobody is downgraded
// or charged. The email normalisation that follows (202612151700) then
// re-hashes existing grants without revoking, moving or duplicating any.
func TestEntitlementMigrationsKeepExistingBusinesses(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	// Entitle gives everyone Intelligent while early access is on; the
	// test is about what each business has once it is off.
	early := domain.EarlyAccess
	domain.EarlyAccess = false
	t.Cleanup(func() { domain.EarlyAccess = early })

	ctx := context.Background()
	pool := privateSchemaPool(t, ctx, url, "entitlement_backfill")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	text := func(sql string, args ...any) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The database as it was before the entitlement migrations.
	exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version TEXT PRIMARY KEY,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
	)`)
	ups, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(ups)
	const grantsMigration = "migrations/202612150700_entitlement_grants.up.sql"
	apply := func(name string) {
		t.Helper()
		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		exec(string(sql))
		exec(`INSERT INTO schema_migrations (version) VALUES ($1)`, strings.TrimSuffix(strings.TrimPrefix(name, "migrations/"), ".up.sql"))
	}
	for _, name := range ups {
		if name < grantsMigration {
			apply(name)
		}
	}

	now := time.Now().UTC().Truncate(time.Second)
	seed := func(email string, daysOld int) int {
		t.Helper()
		var user, ws int
		if err := pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, email).Scan(&user); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, created_by, created_at) VALUES ($1, $2, $3) RETURNING id`,
			email, user, now.AddDate(0, 0, -daysOld)).Scan(&ws); err != nil {
			t.Fatal(err)
		}
		return ws
	}
	trial := func(ws, endsInDays int) {
		t.Helper()
		exec(`INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at) VALUES ($1, 'trialing', 'trial', $2)`,
			ws, now.AddDate(0, 0, endsInDays))
	}

	// A legacy Standard subscription paid by card, long past its month.
	legacy := seed("legacy@example.test", 90)
	exec(`INSERT INTO subscriptions (workspace_id, status, plan, stripe_customer_id, stripe_subscription_id, unit_price_cents)
		VALUES ($1, 'active', 'standard', 'cus_legacy', 'sub_legacy', 6900)`, legacy)
	// An in-person agreement: Specialist for two locations, paid ahead, with
	// its activated order.
	inPerson := seed("inperson@example.test", 90)
	exec(`INSERT INTO subscriptions (workspace_id, status, plan, locations, payment_method, paid_through, billing_interval, unit_price_cents)
		VALUES ($1, 'active', 'specialist', 2, 'in_person', CURRENT_DATE + 20, 'week', 50000)`, inPerson)
	exec(`INSERT INTO plan_orders (workspace_id, plan, locations, contact_name, status, months_paid, activated_at, activated_by_email)
		VALUES ($1, 'specialist', 2, 'Ann Lee', 'activated', 3, NOW(), 'staff@aumkeeper.test')`, inPerson)
	// Free: the trial ended long ago.
	expired := seed("expired@example.test", 90)
	trial(expired, -60)
	// Created five days ago, still in its first month.
	recent := seed("recent@example.test", 5)
	trial(recent, 25)
	// Owners whose address has a +tag, and two spellings of one Gmail
	// mailbox that each got a grant before addresses were normalised.
	tagged := seed("tagged+shop@example.test", 40)
	trial(tagged, -10)
	twinA := seed("dot.ted@gmail.com", 60)
	trial(twinA, -30)
	twinB := seed("dotted@gmail.com", 50)
	trial(twinB, -20)
	// An owner who has since deleted their account.
	gone := seed("gone+tag@example.test", 70)
	trial(gone, -40)
	all := []int{legacy, inPerson, expired, recent, tagged, twinA, twinB, gone}

	// entitlement is what the app decides for a workspace right now.
	entitlement := func(ws int) domain.Entitlement {
		t.Helper()
		var sub domain.Subscription
		var trialEnds *time.Time
		if err := pool.QueryRow(ctx, `SELECT status, plan, trial_ends_at FROM subscriptions WHERE workspace_id = $1`, ws).Scan(&sub.Status, &sub.Plan, &trialEnds); err != nil {
			t.Fatal(err)
		}
		if trialEnds != nil {
			sub.TrialEndsAt = *trialEnds
		}
		var g domain.IntroGrant
		err := pool.QueryRow(ctx, `SELECT starts_at, ends_at FROM entitlement_grants WHERE workspace_id = $1 AND kind = $2`, ws, domain.IntroGrantKind).Scan(&g.StartsAt, &g.EndsAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return domain.Entitle(sub, g, time.Now())
	}
	const (
		subscriptions = `SELECT COALESCE(jsonb_agg(to_jsonb(s) - 'updated_at' ORDER BY s.workspace_id), '[]'::jsonb)::text FROM subscriptions s`
		// Columns added later for the payment ledger (#938) are left out:
		// the check is that existing order fields are unchanged.
		orders = `SELECT COALESCE(jsonb_agg(to_jsonb(o) - 'periods_due' - 'paid_through_before' - 'paid_through_after'
			- 'status_before' - 'plan_before' - 'locations_before' - 'billing_interval_before' - 'unit_price_cents_before' - 'payment_method_before' ORDER BY o.id), '[]'::jsonb)::text FROM plan_orders o`
		// Everything about a grant except the hash that is recomputed.
		grants = `SELECT COALESCE(jsonb_agg(to_jsonb(g) - 'owner_email_hash' ORDER BY g.id), '[]'::jsonb)::text FROM entitlement_grants g`
	)
	subsBefore, ordersBefore := text(subscriptions), text(orders)

	// Step 1: the entitlement migration and its backfill.
	apply(grantsMigration)
	for _, ws := range all {
		var created time.Time
		if err := pool.QueryRow(ctx, `SELECT created_at FROM workspaces WHERE id = $1`, ws).Scan(&created); err != nil {
			t.Fatal(err)
		}
		var starts, ends time.Time
		if n := count(`SELECT count(*) FROM entitlement_grants WHERE workspace_id = $1`, ws); n != 1 {
			t.Fatalf("workspace %d has %d grants after the backfill, want 1", ws, n)
		}
		if err := pool.QueryRow(ctx, `SELECT starts_at, ends_at FROM entitlement_grants WHERE workspace_id = $1`, ws).Scan(&starts, &ends); err != nil {
			t.Fatal(err)
		}
		if !starts.Equal(created) || !ends.Equal(domain.IntroEnds(created)) {
			t.Errorf("workspace %d: grant %s to %s, want the month from its creation %s", ws, starts, ends, created)
		}
	}
	// The grants of an owner who later deletes the account stay, unlinked.
	exec(`DELETE FROM users WHERE email = 'gone+tag@example.test'`)
	if n := count(`SELECT count(*) FROM entitlement_grants WHERE workspace_id = $1 AND owner_user_id IS NULL`, gone); n != 1 {
		t.Fatalf("grant of the deleted account: %d rows kept, want 1", n)
	}

	// What each business has, decided from the plan and the grant.
	check := func(when string) {
		t.Helper()
		type want struct {
			ws     int
			name   string
			tier   domain.Tier
			source string
		}
		for _, w := range []want{
			{legacy, "legacy paid plan", domain.TierIntelligent, domain.SourcePlan},
			{inPerson, "in-person agreement", domain.TierSpecialist, domain.SourcePlan},
			{expired, "ended trial", domain.TierFree, domain.SourceFree},
			{recent, "five days old", domain.TierIntelligent, domain.SourceIntro},
			{tagged, "tagged owner", domain.TierFree, domain.SourceFree},
			{twinA, "first Gmail spelling", domain.TierFree, domain.SourceFree},
			{twinB, "second Gmail spelling", domain.TierFree, domain.SourceFree},
			{gone, "deleted account", domain.TierFree, domain.SourceFree},
		} {
			if e := entitlement(w.ws); e.Tier != w.tier || e.Source != w.source {
				t.Errorf("%s, %s: %s from %s, want %s from %s", when, w.name, e.Tier, e.Source, w.tier, w.source)
			}
		}
		// The new business is still in its month, which ends one calendar
		// month after it was created.
		var created time.Time
		if err := pool.QueryRow(ctx, `SELECT created_at FROM workspaces WHERE id = $1`, recent).Scan(&created); err != nil {
			t.Fatal(err)
		}
		if e := entitlement(recent); !e.IntroEndsAt.Equal(domain.IntroEnds(created)) || e.IntroDaysLeft(time.Now()) < 24 {
			t.Errorf("%s, five days old: month ends %s with %d days left", when, e.IntroEndsAt, e.IntroDaysLeft(time.Now()))
		}
	}
	check("after the backfill")
	grantsAfterBackfill := text(grants)
	if got := text(subscriptions); got != subsBefore {
		t.Errorf("the backfill changed subscriptions:\nbefore %s\nafter  %s", subsBefore, got)
	}

	// Step 2: everything after it, including the email normalisation.
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	check("after all migrations")
	if got := text(grants); got != grantsAfterBackfill {
		t.Errorf("normalising emails changed a grant other than its hash:\nbefore %s\nafter  %s", grantsAfterBackfill, got)
	}
	if got := text(subscriptions); got != subsBefore {
		t.Errorf("the migrations changed subscriptions:\nbefore %s\nafter  %s", subsBefore, got)
	}
	if got := text(orders); got != ordersBefore || count(`SELECT count(*) FROM plan_orders`) != 1 {
		t.Errorf("the migrations changed or added plan orders:\nbefore %s\nafter  %s", ordersBefore, got)
	}

	// Existing hashes: recomputed from the owner's address where it is
	// known, the old hash kept where it is not or where it would collide.
	hashIs := func(ws int, email string) bool {
		t.Helper()
		return text(`SELECT (owner_email_hash = entitlement_email_hash($2))::text FROM entitlement_grants WHERE workspace_id = $1`, ws, email) == "true"
	}
	if !hashIs(legacy, "legacy@example.test") || !hashIs(tagged, "tagged@example.test") {
		t.Error("a grant of a known owner was not re-hashed from the normalised address")
	}
	// Two spellings of one mailbox that each hold a grant keep both grants.
	if n := count(`SELECT count(DISTINCT owner_email_hash) FROM entitlement_grants WHERE workspace_id IN ($1, $2)`, twinA, twinB); n != 2 {
		t.Errorf("the two Gmail spellings share a hash after the migration: %d distinct", n)
	}
	// The deleted account's hash cannot be recomputed and stays as it was.
	if text(`SELECT owner_email_hash FROM entitlement_grants WHERE workspace_id = $1`, gone) != text(`SELECT entitlement_email_hash_exact('gone+tag@example.test')`) {
		t.Error("the grant of a deleted account lost its hash")
	}

	// Registration after the migrations: the workspace is always created;
	// it gets a month only if nobody holds one for that mailbox.
	register := func(email string) (grants int) {
		t.Helper()
		var user, ws int
		if err := pool.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1) RETURNING id`, email).Scan(&user); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name, created_by) VALUES ($1, $2) RETURNING id`, email, user).Scan(&ws); err != nil {
			t.Fatalf("registering %s must still succeed: %v", email, err)
		}
		return count(`SELECT count(*) FROM entitlement_grants WHERE workspace_id = $1`, ws)
	}
	for _, c := range []struct {
		email string
		want  int
		why   string
	}{
		{"legacy+promo@example.test", 0, "plus-tag alias of a paid owner"},
		{"Tagged@Example.test", 0, "plain form of an address that held a grant with a tag"},
		{"d.o.t.t.e.d+x@googlemail.com", 0, "googlemail alias of two Gmail owners"},
		{"gone+tag@example.test", 0, "the exact address of a deleted account"},
		{"fresh.person@gmail.com", 1, "a different person at a different mailbox"},
		{"dotted@yahoo.com", 1, "dots are only ignored for Gmail"},
		{"legacy@example.org", 1, "same name at another domain"},
	} {
		if got := register(c.email); got != c.want {
			t.Errorf("registering %s (%s): %d grants, want %d", c.email, c.why, got, c.want)
		}
	}
	// Free either way: an alias gets no month but its workspace exists and
	// nobody who held a grant lost it.
	if got := text(grants); !strings.HasPrefix(got, strings.TrimSuffix(grantsAfterBackfill, "]")) {
		t.Errorf("registrations changed existing grants:\nbefore %s\nafter  %s", grantsAfterBackfill, got)
	}
}

// The address is normalised before it is hashed for the one-grant check:
// lower-case, trimmed, any +tag removed for every domain, dots removed for
// Gmail only, googlemail.com counted as gmail.com.
func TestEntitlementEmailNormalise(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := privateSchemaPool(t, ctx, url, "entitlement_normalise")
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ in, want string }{
		{"jane@example.com", "jane@example.com"},
		{"  Jane@Example.COM ", "jane@example.com"},
		{"jane+shop@example.com", "jane@example.com"},
		{"jane+a+b@example.com", "jane@example.com"},
		{"jane.doe@example.com", "jane.doe@example.com"},
		{"jane.doe+x@example.com", "jane.doe@example.com"},
		{"jane.doe@gmail.com", "janedoe@gmail.com"},
		{"J.a.n.e.D.o.e+Shop@GMail.com", "janedoe@gmail.com"},
		{"jane.doe@googlemail.com", "janedoe@gmail.com"},
		{"jane.doe+x@googlemail.com", "janedoe@gmail.com"},
		{"jane.doe@gmail.com.au", "jane.doe@gmail.com.au"},
		{"jane.doe@mail.gmail.com", "jane.doe@mail.gmail.com"},
		{"+tag@example.com", "+tag@example.com"},
		{"not-an-address", "not-an-address"},
	} {
		var got string
		if err := pool.QueryRow(ctx, `SELECT entitlement_email_normalise($1)`, c.in).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("normalise(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// Aliases hash alike; different mailboxes do not.
	same := func(a, b string, want bool) {
		t.Helper()
		var got bool
		if err := pool.QueryRow(ctx, `SELECT entitlement_email_hash($1) = entitlement_email_hash($2)`, a, b).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("hash(%q) = hash(%q) is %t, want %t", a, b, got, want)
		}
	}
	same("Jane.Doe+shop@googlemail.com", "janedoe@gmail.com", true)
	same("sam+1@example.com", "SAM@example.com ", true)
	same("jane.doe@example.com", "janedoe@example.com", false)
	same("janedoe@gmail.com", "janedoe@example.com", false)
	same("janedoe@gmail.com", "janet.doe@gmail.com", false)
}
