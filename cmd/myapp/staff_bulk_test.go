package main

import (
	"bytes"
	"context"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An owner pastes a crew list, checks it and adds everyone once (#1397).
func TestAddStaffList(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_bulk")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	h := handlers.NewStaffBulkHandler(render.NewRenderer(loadTemplates(t), false),
		services.NewStaffService(repository.NewStaffRepository(repository.New(pool))))
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner

	send := func(acct domain.Account, target, list, key, file string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		_ = m.WriteField("list", list)
		_ = m.WriteField("formKey", key)
		if file != "" {
			f, _ := m.CreateFormFile("file", "staff.csv")
			_, _ = f.Write([]byte(file))
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	count := func(acct domain.Account) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM staff WHERE workspace_id = $1", acct.Workspace.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Jose's phone number is left out; Ana's line has two people's numbers.
	const list = "Maria Lopez, Cook, 555-123-4567\r\nJose, 12\r\n<b>Ana</b>, 555-123-4567, 555-123-4568\r\n"
	rec := send(owner, "/staffs/import", list, "", "")
	page := rec.Body.String()
	for _, want := range []string{"2 to add", "1 to fix", "Add 2 people", "Phone number left out", "more than one phone number", "&lt;b&gt;Ana"} {
		if !strings.Contains(page, want) {
			t.Errorf("check page missing %q", want)
		}
	}
	if count(owner) != 0 {
		t.Fatal("checking saved someone")
	}
	key := regexp.MustCompile(`name="formKey" value="([0-9a-f]{32})"`).FindStringSubmatch(page)
	if key == nil {
		t.Fatal("no form key on the check page")
	}

	// Sent four times at once, each person is added once.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			// Ana's line has two phone numbers, so the page says so.
			rec := send(owner, "/staffs/import/commit", list, key[1], "")
			if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "not saved") || !strings.Contains(body, "more than one phone number") || strings.Contains(body, "Maria") {
				t.Errorf("commit: %d", rec.Code)
			}
		})
	}
	wg.Wait()
	if n := count(owner); n != 2 {
		t.Fatalf("staff = %d, want 2", n)
	}
	var invites int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM invitations").Scan(&invites); err != nil || invites != 0 {
		t.Errorf("invitations = %d %v", invites, err)
	}

	if loc := send(owner, "/staffs/import/commit", "Maria Lopez\nJose", key[1], "").Header().Get("Location"); loc != "/staffs?msg=list_added" {
		t.Errorf("everyone already there: %q", loc)
	}

	// A CSV file works the same, and people already there are skipped.
	if page := send(owner, "/staffs/import", "", "", "Name,Role\nmaria lopez,Cook\nEva Diaz,Cashier\n").Body.String(); !strings.Contains(page, "1 to add") || !strings.Contains(page, "already on your staff list") {
		t.Error("CSV check should skip Maria and add Eva")
	}
	// A name from Excel's Windows CSV is saved as the check showed it. This
	// sends the page's own list and key, as a browser does.
	page = send(owner, "/staffs/import", "", "", "Jos\xe9 N\xfa\xf1ez,Cook\n").Body.String()
	sent := regexp.MustCompile(`(?s)<textarea name="list" hidden>\n?(.*?)</textarea>\s*<input type="hidden" name="formKey" value="([0-9a-f]{32})"`).FindStringSubmatch(page)
	if sent == nil {
		t.Fatal("no list on the check page")
	}
	send(owner, "/staffs/import/commit", html.UnescapeString(strings.ToValidUTF8(sent[1], "\uFFFD")), sent[2], "")
	var saved int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM staff WHERE first_name = 'José' AND last_name = 'Núñez'").Scan(&saved); err != nil || saved != 1 {
		t.Errorf("José Núñez saved %d times %v", saved, err)
	}

	// Social Security numbers and pay never come back, whatever happens to
	// the list, and are never saved. These numbers are made up.
	const private = "Name,SSN,Pay,Phone\nPat Roe,000-12-3456,19.25,12\nKim Poe,000123456,21.75,000 12 3456\n"
	for name, c := range map[string]struct {
		target, list, file string
		code               int
		want               string
	}{
		"check a file":      {"/staffs/import", "", private, http.StatusOK, "2 to add"},
		"check a paste":     {"/staffs/import", private, "", http.StatusOK, "looked like a Social Security number"},
		"no headings":       {"/staffs/import", "Pat Roe,000-12-3456\nKim Poe,000123456", "", http.StatusOK, "looked like a Social Security number"},
		"typed and a file":  {"/staffs/import", private, "Name\nEva Diaz\n", http.StatusUnprocessableEntity, "Send one at a time"},
		"never closed":      {"/staffs/import", "", private + "\"Lee,000-12-3456,19.25\n", http.StatusUnprocessableEntity, "never closed"},
		"too many":          {"/staffs/import", private + strings.Repeat("Lee,000-12-3456,19.25\n", services.MaxStaffList), "", http.StatusUnprocessableEntity, "up to 200"},
		"too many to add":   {"/staffs/import/commit", private + strings.Repeat("Lee,000-12-3456,19.25\n", services.MaxStaffList), "", http.StatusUnprocessableEntity, "up to 200"},
		"a line to correct": {"/staffs/import/commit", "Mo,555-123-4567,555-123-4568,000-12-3456", "", http.StatusOK, "not saved"},
	} {
		rec := send(owner, c.target, c.list, key[1], c.file)
		body := rec.Body.String()
		if rec.Code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d, want %d with %q", name, rec.Code, c.code, c.want)
		}
		for _, secret := range []string{"000-12", "000 12", "0001234", "12-3456", "19.25", "21.75"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s: %q came back on the page", name, secret)
			}
		}
	}
	if loc := send(owner, "/staffs/import/commit", private, key[1], "").Header().Get("Location"); loc != "/staffs?msg=list_added" {
		t.Errorf("add a list with private columns: %q", loc)
	}
	var clean int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM staff WHERE first_name IN ('Pat', 'Kim') AND phone_number = ''
		AND COALESCE(wage, 0) = 0 AND first_name || last_name || job_role || email NOT LIKE '%3456%'`).Scan(&clean); err != nil || clean < 2 {
		t.Errorf("clean records = %d %v", clean, err)
	}

	if rec := send(owner, "/staffs/import", "Zoe", "", "Name\nEva Diaz\n"); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Zoe") {
		t.Errorf("a list and a file together: %d", rec.Code)
	}
	// Another business has its own list; members can't use the page.
	if page := send(other, "/staffs/import", "Maria Lopez", "", "").Body.String(); !strings.Contains(page, "1 to add") {
		t.Error("another business's staff were compared")
	}
	for _, target := range []string{"/staffs/import", "/staffs/import/commit"} {
		if rec := send(member, target, "Mia", "", ""); rec.Code != http.StatusForbidden {
			t.Errorf("member %s: %d", target, rec.Code)
		}
	}
	// A list that can't be used comes back with what was typed.
	if rec := send(owner, "/staffs/import", " \n", "", ""); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Enter at least one name") {
		t.Errorf("empty list: %d", rec.Code)
	}
}
