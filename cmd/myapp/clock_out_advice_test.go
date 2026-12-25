package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Clocking someone out saves the current time, so no page may offer that as
// the way to fix a forgotten clock-out. Owners and admins are sent to Review
// hours, where the real time is entered; members are told who can (#1693).
func TestForgottenClockOutAdvice(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_clock_out_advice")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "advice-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "advice-neighbor@example.test")
	ws := owner.Workspace.ID
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE workspaces SET time_zone = 'UTC'`)
	member, err := accounts.UpsertUser(ctx, "advice-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, ws, member.ID)
	in := time.Now().UTC().AddDate(0, 0, -8) // always inside or before the last full week
	for name, email := range map[string]string{"Olive": owner.User.Email, "Mina": member.Email} {
		exec(`WITH s AS (INSERT INTO staff (workspace_id, first_name, last_name, job_role, email, status, wage, payment_frequency)
		                 VALUES ($1, $2, 'Lee', 'Clerk', $3, 'active', 20, 'hourly') RETURNING id)
		      INSERT INTO time_entries (staff_id, clock_in) SELECT id, $4 FROM s`, ws, name, email, in)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	signIn := func(u domain.User, letter string) *browser {
		t.Helper()
		token := strings.Repeat(letter, 43)
		if err := accounts.CreateSession(ctx, u.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	}
	office, clerk, stranger := signIn(owner.User, "o"), signIn(member, "c"), signIn(neighbor.User, "s")
	const review = `<a href="/timesheet/review">Review hours</a>`
	check := func(name, body string, want, not []string) {
		t.Helper()
		body = strings.ReplaceAll(body, "&#39;", "'")
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s: missing %q", name, s)
			}
		}
		for _, s := range not {
			if strings.Contains(body, s) {
				t.Errorf("%s: should not say %q", name, s)
			}
		}
	}

	// My day: the button stays, and says what it saves.
	from := "You're still clocked in from " + in.Format("Mon, Jan 2") + ". Clocking out now saves the current time."
	const button = `<button class="btn" type="submit">Clock out</button>`
	check("owner's My day", office.page("/myday"),
		[]string{from, "If you finished earlier, enter the real time in " + review, button}, []string{"Clock out when you finish", "ask an owner"})
	check("member's My day", clerk.page("/myday"),
		[]string{from, "If you finished earlier, ask an owner or admin to enter the real time.", button}, []string{"Clock out when you finish", "/timesheet/review"})

	// The Staff page.
	check("owner's Staff page", office.page("/staffs"),
		[]string{"If they left earlier, enter that time in " + review, `value="out"`}, []string{"Forgot to clock out?"})
	check("member's Staff page", clerk.page("/staffs"),
		[]string{"If they left earlier, ask an owner or admin to enter that time."}, []string{"Forgot to clock out?", "/timesheet/review", `value="out"`})

	// Payroll: the preview, and a save that is refused.
	const advice = "Some staff are still clocked in during this period. Enter the time they left in Review hours."
	start := services.NewPayrollService(repository.NewPayrollRepository(repos), repository.NewTimeEntryRepository(repos), time.UTC).
		LastFullWeek(ctx).Format(time.DateOnly)
	check("pay run preview", office.page("/payroll?weeks=1&start="+start),
		[]string{advice, "Still clocked in: Mina Lee, Olive Lee. " + review}, []string{"on the time clock", "Save pay run"})
	rec := office.do(http.MethodPost, "/payroll", url.Values{"start": {start}, "weeks": {"1"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("saving with open shifts: %d", rec.Code)
	}
	if n := strings.Count(rec.Body.String(), advice); n != 2 {
		t.Errorf("the refused save should give the same advice as the preview: %d times", n)
	}
	check("refused pay run", rec.Body.String(), nil, []string{"on the time clock"})

	// Where they are sent, both shifts can be fixed. Nobody else sees them.
	check("Review hours", office.page("/timesheet/review"), []string{"Mina Lee", "Olive Lee"}, nil)
	for _, path := range []string{"/staffs", "/timesheet/review", "/payroll?weeks=1&start=" + start} {
		check("another business's "+path, stranger.page(path), nil, []string{"Mina Lee", "Olive Lee", "still clocked in"})
	}

	// Someone who clocked in today gets none of this.
	exec(`UPDATE time_entries SET clock_in = NOW()`)
	check("My day, clocked in today", clerk.page("/myday"), []string{button}, []string{"still clocked in", "If you finished earlier"})
	check("Staff page, clocked in today", office.page("/staffs"), nil, []string{"If they left earlier"})
}
