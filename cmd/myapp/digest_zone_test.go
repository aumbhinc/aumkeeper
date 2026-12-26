package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/digest"
	"aumkeeper/internal/repository"
)

// "Good morning" must arrive in the owner's own morning and count what is
// overdue by the owner's own date, wherever the server's clock is set.
func TestDailyDigestFollowsEachBusinessClock(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_digest_zone")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	for email, zone := range map[string]string{
		"kathmandu@example.com": "Asia/Kathmandu", "chicago@example.com": "America/Chicago", "nozone@example.com": "",
	} {
		ws := newAccount(t, ctx, pool, email).Workspace.ID
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET time_zone = $2 WHERE id = $1`, ws, zone); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO tasks (workspace_id, title, due_date) VALUES ($1, 'Count the till', '2026-12-14')`, ws); err != nil {
			t.Fatal(err)
		}
	}
	server, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	box := &captureMailer{}
	var now time.Time
	sender := &digest.Sender{Store: repository.NewDigestStore(repository.New(pool)), Mail: box,
		BaseURL: "https://app.test", Loc: server, Now: func() time.Time { return now }}
	sentTo := func(at string) string {
		t.Helper()
		box.sent = nil
		if now, err = time.Parse(time.RFC3339, at); err != nil {
			t.Fatal(err)
		}
		if _, err := sender.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var to []string
		for _, m := range box.sent {
			if !strings.Contains(m.Body, "Tuesday, December 15") {
				t.Errorf("%s: the email to %s has the wrong day:\n%s", at, m.To, m.Body)
			}
			to = append(to, m.To)
		}
		return strings.Join(to, " ")
	}

	// 6:15 AM, then 7:15 AM, on Tuesday in Kathmandu; Monday evening in Chicago.
	if got := sentTo("2026-12-15T00:30:00Z"); got != "" {
		t.Errorf("before 7 anywhere: sent to %q", got)
	}
	if got := sentTo("2026-12-15T01:30:00Z"); got != "kathmandu@example.com" {
		t.Errorf("7:15 AM in Kathmandu: sent to %q, want only that owner", got)
	}
	// 7:30 AM on Tuesday in Chicago, 7:15 PM in Kathmandu. A business with no
	// time zone of its own keeps the app's.
	if got := sentTo("2026-12-15T13:30:00Z"); len(strings.Fields(got)) != 2 || strings.Contains(got, "kathmandu") {
		t.Errorf("7:30 AM in Chicago: sent to %q, want the other two", got)
	}
}
