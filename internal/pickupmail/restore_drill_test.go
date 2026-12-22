package pickupmail

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// TestRestoreDrill rehearses a backup and restore (#548) end to end on
// disposable databases, with synthetic data only:
//
//   - two businesses take online pickup orders, with emails sent, one send
//     whose outcome is unknown (the worker died after the provider took
//     it) and emails still queued;
//   - an interruption before commit leaves nothing behind, and a retry of
//     a committed checkout does not place it twice;
//   - pg_dump, then pg_restore into an isolated database; counts, stock
//     and the email outbox match the moment of the backup;
//   - workers restarted on the restored copy with a fake provider send the
//     queued emails once, never resend sent or uncertain ones, replay no
//     orders or stock, and keep each business's mail to its own people;
//   - restarted long after the backup, queued emails expire instead of
//     going out late.
//
// It needs pg_dump and pg_restore (installed on CI runners); elsewhere it
// is skipped. docs/database-recovery.md has the safe restart sequence.
func TestRestoreDrill(t *testing.T) {
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	// pg_dump and pg_restore must be the server's major version. A newer
	// pg_restore writes settings an older server rejects (for example
	// transaction_timeout on 16), and an older pg_dump refuses a newer
	// server. Production restores need the same match (18 today).
	var serverNum int
	if err := admin.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&serverNum); err != nil {
		t.Fatal(err)
	}
	major := serverNum / 10000
	dump, restore := pgTool("pg_dump", major), pgTool("pg_restore", major)
	if dump == "" || restore == "" {
		if os.Getenv("CI") != "" {
			t.Fatalf("pg_dump and pg_restore %d (the server's version) must be installed on CI runners for the restore drill", major)
		}
		t.Skipf("pg_dump/pg_restore %d not installed", major)
	}

	// Separate databases: a restore never shares a database with anything.
	suffix := fmt.Sprintf("%d", os.Getpid())
	dbURL := func(name string) string {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		return u.String()
	}
	open := func(name string) *pgxpool.Pool {
		t.Helper()
		if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		p, err := pgxpool.New(ctx, dbURL(name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			p.Close()
			admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		})
		return p
	}
	srcName, fastName, lateName := "drill_src_"+suffix, "drill_fast_"+suffix, "drill_late_"+suffix
	src := open(srcName)
	if err := db.Migrate(ctx, src); err != nil {
		t.Fatal(err)
	}

	// Two businesses, each with a pickup store and a product.
	type shop struct {
		ws      int
		owner   string
		slug    string
		product int
	}
	accounts := repository.NewAccountRepository(repository.New(src))
	newShop := func(tag string) shop {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, "drill-"+tag+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		src.Exec(ctx, `UPDATE users SET email_verified_at = NOW() WHERE id = $1`, u.ID) // store alerts need it (#1281)
		ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: "Drill " + tag})
		if err != nil {
			t.Fatal(err)
		}
		src.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID)
		s := shop{ws: ws.ID, owner: u.Email, slug: "drill-" + tag}
		if err := repository.SaveStorefront(ctx, src, ws.ID, repository.Storefront{WorkspaceID: ws.ID, Slug: s.slug, DisplayName: "Drill " + tag, PickupAddress: "1 Main St", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := src.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
			VALUES ($1, 'TEA', 'Tea', 10, 50, 'active', true, true, 10) RETURNING id`, ws.ID).Scan(&s.product); err != nil {
			t.Fatal(err)
		}
		return s
	}
	place := func(s shop, token, email string) (domain.Order, error) {
		return repository.CreateGuestPickup(ctx, src, repository.GuestPickup{
			WorkspaceID: s.ws, Slug: s.slug, Name: "Guest " + token, Email: email, Phone: "555-0100",
			Token: strings.Repeat(token, 32), ExpectedCents: 1000, UnitPrices: []int64{1000},
			Items: []domain.OrderItem{{ProductID: s.product, Quantity: 1}},
		})
	}
	mustPlace := func(s shop, token, email string) domain.Order {
		t.Helper()
		o, err := place(s, token, email)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	shops := []shop{newShop("a"), newShop("b")}

	// Before the backup, per business: one order fully emailed, one whose
	// confirmation was claimed by a worker that then died, one still queued.
	//
	// The worker is not scoped to a business: one RunOnce drains every
	// workspace's queue. So the worker runs only while seeding the sent and
	// uncertain emails, and is stopped before any email is left queued;
	// otherwise a later business's run sends an earlier one's queued mail
	// and the backup no longer holds a queue to resume. A real restore
	// drill likewise snapshots and backs up with the workers stopped.
	sentMail := &fakeMailer{}
	srcSender := &Sender{DB: src, Mail: sentMail, BaseURL: "https://app.test", Now: func() time.Time { return time.Now().Add(time.Second) }}
	tags := map[int]string{}
	for i, s := range shops {
		tag := string(rune('p' + i))
		tags[s.ws] = tag
		mustPlace(s, tag+"1", tag+"1@guest.test")
		if _, err := srcSender.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		uncertain := mustPlace(s, tag+"2", tag+"2@guest.test")
		if _, err := srcSender.RunOnce(ctx); err != nil { // sends its store alert
			t.Fatal(err)
		}
		src.Exec(ctx, `UPDATE pickup_notifications SET status = 'pending', next_attempt_at = NOW() WHERE order_id = $1 AND event = 'received'`, uncertain.ID)
		if _, err := repository.ClaimPickupMail(ctx, src, s.ws, uncertain.ID, repository.PickupEventReceived, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// Workers stopped from here to the backup: nothing runs RunOnce on src
	// again, so these emails stay queued in the dump.
	queued := map[int][]string{} // workspace → recipients still queued
	for _, s := range shops {
		tag := tags[s.ws]
		mustPlace(s, tag+"3", tag+"3@guest.test")
		queued[s.ws] = []string{s.owner, tag + "3@guest.test"}
	}

	type snapshot struct{ orders, stock, pending, accepted, sending, failed int }
	snap := func(p *pgxpool.Pool, ws int) snapshot {
		t.Helper()
		var s snapshot
		if err := p.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM orders WHERE workspace_id = $1),
			(SELECT COALESCE(sum(stock_quantity), 0) FROM products WHERE workspace_id = $1),
			(SELECT count(*) FROM pickup_notifications n JOIN orders o ON o.id = n.order_id WHERE o.workspace_id = $1 AND n.status = 'pending'),
			(SELECT count(*) FROM pickup_notifications n JOIN orders o ON o.id = n.order_id WHERE o.workspace_id = $1 AND n.status = 'accepted'),
			(SELECT count(*) FROM pickup_notifications n JOIN orders o ON o.id = n.order_id WHERE o.workspace_id = $1 AND n.status = 'sending'),
			(SELECT count(*) FROM pickup_notifications n JOIN orders o ON o.id = n.order_id WHERE o.workspace_id = $1 AND n.status = 'failed')`,
			ws).Scan(&s.orders, &s.stock, &s.pending, &s.accepted, &s.sending, &s.failed); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Interrupted before commit: the outbox insert fails, so the whole
	// checkout rolls back: no order, no stock taken.
	before := snap(src, shops[0].ws)
	src.Exec(ctx, `CREATE FUNCTION drill_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'drill: interrupted'; END $$`)
	src.Exec(ctx, `CREATE TRIGGER drill_interrupt BEFORE INSERT ON pickup_notifications FOR EACH ROW EXECUTE FUNCTION drill_fail()`)
	if _, err := place(shops[0], "x", "x@guest.test"); err == nil || !strings.Contains(err.Error(), "drill: interrupted") {
		t.Fatalf("interrupted checkout: %v", err)
	}
	src.Exec(ctx, `DROP TRIGGER drill_interrupt ON pickup_notifications; DROP FUNCTION drill_fail()`)
	if after := snap(src, shops[0].ws); after != before {
		t.Fatalf("interrupted checkout left changes: %+v → %+v", before, after)
	}
	// Committed, then the shopper retries: the same order, placed once.
	var placed *repository.ErrAlreadyPlaced
	if _, err := place(shops[0], "p3", "p3@guest.test"); !errors.As(err, &placed) {
		t.Fatalf("retried checkout: %v", err)
	}
	if after := snap(src, shops[0].ws); after != before {
		t.Fatalf("retried checkout changed data: %+v → %+v", before, after)
	}

	// Back up, then restore into two isolated databases.
	atBackup := map[int]snapshot{}
	for _, s := range shops {
		atBackup[s.ws] = snap(src, s.ws)
		if want := (snapshot{orders: 3, stock: 47, pending: 2, accepted: 3, sending: 1}); atBackup[s.ws] != want {
			t.Fatalf("seeded workspace %d: %+v, want %+v", s.ws, atBackup[s.ws], want)
		}
	}
	file := filepath.Join(t.TempDir(), "drill.dump")
	started := time.Now()
	if out, err := exec.CommandContext(ctx, dump, "--format=custom", "--no-owner", "--file", file, "--dbname", dbURL(srcName)).CombinedOutput(); err != nil {
		t.Fatalf("pg_dump: %v\n%s", err, out)
	}
	restoreInto := func(name string) *pgxpool.Pool {
		t.Helper()
		p := open(name)
		if out, err := exec.CommandContext(ctx, restore, "--no-owner", "--exit-on-error", "--dbname", dbURL(name), file).CombinedOutput(); err != nil {
			t.Fatalf("pg_restore %s: %v\n%s", name, err, out)
		}
		return p
	}
	fast := restoreInto(fastName)
	t.Logf("backup and restore took %s", time.Since(started).Round(time.Millisecond))
	late := restoreInto(lateName)
	for _, s := range shops {
		if got := snap(fast, s.ws); got != atBackup[s.ws] {
			t.Errorf("restored workspace %d: %+v, want %+v (data lost)", s.ws, got, atBackup[s.ws])
		}
	}
	// Migrations on the restored copy find nothing to do.
	if err := db.Migrate(ctx, fast); err != nil {
		t.Fatal(err)
	}

	// Workers restart on the restored copy against a fake provider.
	resumed := &fakeMailer{}
	clock := time.Now().Add(time.Second)
	fastSender := &Sender{DB: fast, Mail: resumed, BaseURL: "https://restored.test", Now: func() time.Time { return clock }}
	if n, err := fastSender.RunOnce(ctx); err != nil || n != 4 {
		t.Fatalf("resumed worker sent %d (%v), want the 4 queued emails", n, err)
	}
	// The dead worker's lease expires: unconfirmed, never sent again.
	clock = clock.Add(repository.PickupMailLease + time.Second)
	if n, err := fastSender.RunOnce(ctx); err != nil || n != 0 {
		t.Fatalf("second run sent %d (%v), want none", n, err)
	}
	for _, s := range shops {
		got := snap(fast, s.ws)
		want := snapshot{orders: 3, stock: 47, accepted: 5, failed: 1}
		if got != want {
			t.Errorf("workspace %d after restart: %+v, want %+v (no replayed orders or stock; uncertain send held for a person)", s.ws, got, want)
		}
	}
	// Each business's queued mail went to its own people only.
	to := map[string]bool{}
	for _, m := range resumed.sent {
		to[m.To] = true
	}
	for _, s := range shops {
		for _, r := range queued[s.ws] {
			if !to[r] {
				t.Errorf("workspace %d: queued email to %s was not sent", s.ws, r)
			}
		}
	}
	if len(to) != 4 || len(resumed.sent) != 4 {
		t.Errorf("resumed sends: %d to %d recipients, want 4 to 4", len(resumed.sent), len(to))
	}

	// Restarted long after the backup, queued emails expire, not go late.
	stale := &fakeMailer{}
	lateSender := &Sender{DB: late, Mail: stale, BaseURL: "https://restored.test",
		Now: func() time.Time { return time.Now().Add(repository.PickupMailMaxAge + time.Hour) }}
	if _, err := lateSender.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(stale.sent) != 0 {
		t.Fatalf("a late restart sent %d stale emails", len(stale.sent))
	}
}

// pgTool finds a PostgreSQL client tool of the given major version: first
// where Debian and Ubuntu install each version, then on PATH. It returns ""
// if neither is that version.
func pgTool(name string, major int) string {
	candidates := []string{filepath.Join("/usr/lib/postgresql", strconv.Itoa(major), "bin", name)}
	if p, err := exec.LookPath(name); err == nil {
		candidates = append(candidates, p)
	}
	for _, p := range candidates {
		out, err := exec.Command(p, "--version").Output()
		if err != nil {
			continue
		}
		// "pg_dump (PostgreSQL) 16.4 (Ubuntu 16.4-1)"
		f := strings.Fields(string(out))
		if len(f) < 3 {
			continue
		}
		if v, err := strconv.Atoi(strings.SplitN(f[2], ".", 2)[0]); err == nil && v == major {
			return p
		}
	}
	return ""
}
