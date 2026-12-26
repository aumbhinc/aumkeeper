package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// The dashboard's forgotten clock-out alert takes an owner or admin to where
// the real end time is entered, even for a shift from an earlier week, and
// the hours saved are the ones worked. A member is told who can fix it and
// lands on a page they may open (#1693).
func TestForgottenClockOutAlertLeadsToTheRealEndTime(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_forgotten_out")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	owner := newAccount(t, ctx, pool, "forgot-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "forgot-neighbor@example.test")
	ws := owner.Workspace.ID
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = 'UTC'`); err != nil {
		t.Fatal(err)
	}
	join := func(email, role string) domain.User {
		t.Helper()
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, ws, u.ID, role); err != nil {
			t.Fatal(err)
		}
		return u
	}
	admin, member := join("forgot-admin@example.test", "admin"), join("forgot-member@example.test", "member")
	in := time.Now().UTC().Truncate(time.Minute).AddDate(0, 0, -8) // always an earlier week
	var entry int
	if err := pool.QueryRow(ctx, `
		WITH s AS (INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status)
		           VALUES ($1, 'Ana', 'Lee', 'Clerk', 'ana@forgot.test', 'active') RETURNING id)
		INSERT INTO time_entries (staff_id, clock_in) SELECT id, $2 FROM s RETURNING id`, ws, in).Scan(&entry); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	logins := 0
	signIn := func(u domain.User) *browser {
		t.Helper()
		logins++
		token := strings.Repeat("f", 40) + strconv.Itoa(100+logins)
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	}
	follow := func(b *browser) (href, text string) {
		t.Helper()
		for _, row := range strings.Split(b.page("/dashboard"), `<a class="row" href="`)[1:] {
			if href, text, _ = strings.Cut(row, `"`); strings.Contains(text, "1 shift open over 12 hours") {
				text, _, _ = strings.Cut(text, "</a>")
				return href, text
			}
		}
		t.Fatal("the dashboard should warn about the open shift")
		return "", ""
	}

	fix := "/timesheet/shifts/" + strconv.Itoa(entry)
	var office *browser
	var href, text string
	for _, u := range []domain.User{admin, owner.User} {
		office = signIn(u)
		if href, text = follow(office); href != "/timesheet/review" || !strings.Contains(text, "Enter the time they left") {
			t.Fatalf("manager's alert goes to %q: %s", href, text)
		}
		if body := office.page(href); !strings.Contains(body, "Ana Lee") || !strings.Contains(body, `href="`+fix+`"`) {
			t.Fatal("this week's review should list the shift still open from an earlier week")
		}
	}
	memberB := signIn(member)
	href, text = follow(memberB)
	if href != "/timeclock" || !strings.Contains(text, "Ask an owner or admin") {
		t.Fatalf("member's alert goes to %q: %s", href, text)
	}
	if body := memberB.page(href); !strings.Contains(body, "Ana Lee") {
		t.Fatal("the member should see whose shift is open")
	}

	// The owner's Long shifts recommendation is the same alert.
	if err := repository.NewOwnerDecisionRepository(repository.New(pool)).Refresh(ctx, ws); err != nil {
		t.Fatal(err)
	}
	if body := office.page("/dashboard"); !strings.Contains(body, `<a href="/timesheet/review">Long shifts</a>`) {
		t.Fatal("the Long shifts recommendation should lead to the same page")
	}
	if rec := signIn(neighbor.User).do(http.MethodGet, fix, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("another business opened the shift: %d", rec.Code)
	}

	version := regexp.MustCompile(`name="version" value="(\d+)"`).FindStringSubmatch(office.page(fix))
	if version == nil {
		t.Fatal("the correction form should open for a shift still running")
	}
	const local = "2006-01-02T15:04"
	office.expect(http.MethodPost, fix, url.Values{"action": {"correct"}, "version": {version[1]}, "clock_in": {in.Format(local)},
		"clock_out": {in.Add(8 * time.Hour).Format(local)}, "reason": {"Forgot to clock out"}}, "/timesheet/review", "saved", "corrected")
	var minutes int
	if err := pool.QueryRow(ctx, `SELECT extract(epoch FROM clock_out - clock_in)::int / 60 FROM time_entries WHERE id = $1`, entry).Scan(&minutes); err != nil || minutes != 480 {
		t.Fatalf("saved %d minutes (%v), want the 8 hours worked", minutes, err)
	}
	if strings.Contains(office.page("/dashboard"), "open over 12 hours") {
		t.Fatal("the alert should be gone once the end time is entered")
	}
}
