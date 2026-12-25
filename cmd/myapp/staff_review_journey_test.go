package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// reviewOwner is a signed-in owner of a new business, using the real router.
func reviewOwner(t *testing.T, schema string) (*browser, *pgxpool.Pool, int) {
	t.Helper()
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, schema)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "owner@review.test")
	raw := sha256.Sum256([]byte(schema))
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, hash[:], time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, &captureMailer{}), false)
	return &browser{t: t, app: app, cookies: map[string]string{handlers.SessionCookie: token}}, pool, owner.Workspace.ID
}

// The review says work is waiting for the owner's check, and its Open button
// must lead to where they can approve it. It led to the edit form, which
// refuses finished work.
func TestStaffReviewOpensWorkToCheck(t *testing.T) {
	owner, _, _ := reviewOwner(t, "e2e_review_check")
	owner.expect(http.MethodPost, "/addstaff", url.Values{"firstName": {"Ana"}}, "/staffs", "msg", "added")
	owner.expect(http.MethodPost, "/addtask", url.Values{"title": {"Clean the fryer"}, "staff": {"1"}, "priority": {"medium"}, "needsCheck": {"1"}}, "/tasks", "msg", "task_added")
	owner.expect(http.MethodPost, "/tasks/1/action", url.Values{"action": {"done"}}, "/tasks", "msg", "task_done")

	page := owner.page("/staff/review")
	m := regexp.MustCompile(`(?s)“Clean the fryer” is marked done.*?href="([^"]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the review doesn't mention the work waiting for a check")
	}
	path, id, _ := strings.Cut(m[1], "#")
	rec := owner.do(http.MethodGet, path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Open goes to %s, which answers %d %s", m[1], rec.Code, rec.Header().Get("Location"))
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="`+id+`"`) || !strings.Contains(body, `value="approve"`) {
		t.Errorf("%s has no task to approve", m[1])
	}
}
