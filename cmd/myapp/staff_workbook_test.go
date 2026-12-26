package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// staffWorkbook is an .xlsx with one sheet per list of rows. A cell that
// starts with "#" is stored as a number.
func staffWorkbook(t *testing.T, sheets ...[][]string) []byte {
	t.Helper()
	parts := map[string]string{}
	var names, rels strings.Builder
	for i, rows := range sheets {
		var b strings.Builder
		for r, row := range rows {
			fmt.Fprintf(&b, `<row r="%d">`, r+1)
			for _, c := range row {
				if n, ok := strings.CutPrefix(c, "#"); ok {
					fmt.Fprintf(&b, "<c><v>%s</v></c>", n)
					continue
				}
				b.WriteString(`<c t="inlineStr"><is><t>`)
				_ = xml.EscapeText(&b, []byte(c))
				b.WriteString("</t></is></c>")
			}
			b.WriteString("</row>")
		}
		n := i + 1
		parts[fmt.Sprintf("xl/worksheets/sheet%d.xml", n)] = "<worksheet><sheetData>" + b.String() + "</sheetData></worksheet>"
		fmt.Fprintf(&names, `<sheet name="S%d" sheetId="%d" r:id="rId%d"/>`, n, n, n)
		fmt.Fprintf(&rels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, n, n)
	}
	parts["xl/workbook.xml"] = `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` + names.String() + `</sheets></workbook>`
	parts["xl/_rels/workbook.xml.rels"] = `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + rels.String() + `</Relationships>`
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range parts {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// #1399: names alone are saved in one step, an Excel file goes through the
// same checks as a CSV, and an invitation is offered, never sent.
func TestStaffNamesOnlyExcelAndInvite(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_workbook")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewStaffService(repository.NewStaffRepository(repository.New(pool)))
	rd := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	mux := http.NewServeMux()
	bulk := handlers.NewStaffBulkHandler(rd, svc)
	mux.Handle("/staffs/import", bulk)
	mux.Handle("/staffs/import/commit", bulk)
	mux.Handle("/staffs", handlers.NewStaffsHandler(rd, svc))
	send := func(acct domain.Account, list, key string, file []byte) *httptest.ResponseRecorder {
		t.Helper()
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		for k, v := range map[string]string{"list": list, "formKey": key, "save": "1"} {
			_ = m.WriteField(k, v)
		}
		if file != nil {
			f, _ := m.CreateFormFile("file", "staff.xlsx")
			_, _ = f.Write(file)
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, "/staffs/import", &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	get := func(acct domain.Account, path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Body.String()
	}
	count := func(from string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+from).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Names only: one step.
	key := regexp.MustCompile(`name="formKey" value="([0-9a-f]{32})"`).FindStringSubmatch(get(owner, "/staffs/import"))
	if key == nil {
		t.Fatal("the first page has no form key")
	}
	if loc := send(owner, "Ana\nBo Li\n", key[1], nil).Header().Get("Location"); loc != "/staffs?msg=list_added" || count("staff") != 2 {
		t.Fatalf("names only: %q, %d staff", loc, count("staff"))
	}
	// Anything to look at is shown first, and nothing is saved.
	for name, list := range map[string]string{
		"a role": "Cy, Cook", "same name": "Cy\nana", "a repeat": "Cy\nCy", "pay": "Cy, $15", "headings": "Name\nCy", "a number": "Cy 000-12-3456",
	} {
		if rec := send(owner, list, key[1], nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Nothing has been saved yet") || count("staff") != 2 {
			t.Errorf("%s: %d, %d staff", name, rec.Code, count("staff"))
		}
	}
	// A damaged list is refused, not saved as fewer people (review of #1610).
	if rec := send(owner, "Cy\n\"Di\nEm\n\"Flo\nGus", key[1], nil); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Line 2 ") || count("staff") != 2 {
		t.Errorf("damaged list: %d, %d staff", rec.Code, count("staff"))
	}
	if send(owner, "Cy", "", nil); count("staff") != 2 {
		t.Error("saved without a form key")
	}
	if rec := send(member, "Cy", key[1], nil); rec.Code != http.StatusForbidden || count("staff") != 2 {
		t.Errorf("member: %d", rec.Code)
	}

	// Excel: a title row, a notes sheet first, and columns we never read.
	book := staffWorkbook(t,
		[][]string{{"Read me"}},
		[][]string{{"Our crew"}, {"Employee Name", "SSN", "Hourly Rate", "Position", "Phone", "Email"},
			{"Dee Ray", "#123456789", "#19.25", "Cook", "#5551234567", "dee@example.com"},
			{"Eve", "123-45-6789", "21.75", "", "12", ""}})
	rec := send(owner, "", key[1], book)
	page := rec.Body.String()
	for _, want := range []string{"2 to add", "Not used: SSN, Hourly Rate", "Dee Ray", "555", "Phone number left out", "Nothing has been saved yet"} {
		if !strings.Contains(page, want) {
			t.Errorf("Excel check (%d) lacks %q", rec.Code, want)
		}
	}
	for _, secret := range []string{"6789", "19.25", "21.75"} {
		if strings.Contains(page, secret) {
			t.Errorf("Excel check shows %q", secret)
		}
	}
	if count("staff") != 2 {
		t.Error("the Excel check saved someone")
	}
	// Pay typed as $18.50 is stored by Excel as 18.5 and is not a job role.
	// A line break in a cell is a space, not a damaged list.
	page = send(owner, "", key[1], staffWorkbook(t, [][]string{{"Name", "Title"}, {"Hal", "#18.5"}, {"Ida", "Cook\r\nnights"}, {"Jo", "Shift 2 lead"}})).Body.String()
	for _, want := range []string{"3 to add", "Job role: Cook nights", "Job role: Shift 2 lead", "Pay left out"} {
		if !strings.Contains(page, want) {
			t.Errorf("Excel roles lack %q", want)
		}
	}
	if strings.Contains(page, "Job role: 18") {
		t.Error("a number became a job role")
	}
	// With no headings, private numbers are taken out as in a pasted list.
	page = send(owner, "", key[1], staffWorkbook(t, [][]string{{"Flo", "#123456789"}, {"Gus", "$19"}})).Body.String()
	if !strings.Contains(page, "2 to add") || strings.Contains(page, "6789") || strings.Contains(page, "Job role: $19") {
		t.Error("a workbook without headings kept a private number")
	}
	for name, file := range map[string][]byte{
		"broken": []byte("PK\x03\x04 not a workbook"), "too large": append([]byte("PK\x03\x04"), make([]byte, services.MaxStaffFileBytes)...),
		"too many": staffWorkbook(t, func() (rows [][]string) {
			for i := range services.MaxStaffList + 1 {
				rows = append(rows, []string{"P" + strings.Repeat("a", i%26) + string(rune('a'+i/26))})
			}
			return rows
		}()),
	} {
		if rec := send(owner, "", key[1], file); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `role="alert"`) {
			t.Errorf("%s workbook: %d", name, rec.Code)
		}
	}

	// Invitations: offered once there is an email, as a Member, to managers.
	if _, err := pool.Exec(ctx, "UPDATE staff SET email = 'ana@example.com' WHERE first_name = 'Ana'"); err != nil {
		t.Fatal(err)
	}
	list := get(owner, "/staffs")
	if strings.Count(list, `action="/team/invite"`) != 1 || !strings.Contains(list, `name="role" value="member"`) || strings.Contains(list, `value="admin"`) {
		t.Error("the invitation should be offered to Ana only, as a Member")
	}
	if strings.Contains(get(member, "/staffs"), "/team/invite") {
		t.Error("a member can invite")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO invitations (workspace_id, email, role, token_hash, expires_at) VALUES ($1, 'ana@example.com', 'member', 'x', NOW() + interval '1 day')`, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	if list = get(owner, "/staffs"); strings.Contains(list, `action="/team/invite"`) || !strings.Contains(list, "Invited to sign in") {
		t.Error("a waiting invitation is not shown")
	}
	// Someone who joined is not invited; once removed they can be again.
	ana := newAccount(t, ctx, pool, "ana@example.com")
	for _, q := range []string{"DELETE FROM invitations", fmt.Sprintf("UPDATE staff SET user_id = %d WHERE first_name = 'Ana'", ana.User.ID),
		fmt.Sprintf("INSERT INTO workspace_members (workspace_id, user_id, role) VALUES (%d, %d, 'member')", owner.Workspace.ID, ana.User.ID)} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(get(owner, "/staffs"), `action="/team/invite"`) {
		t.Error("a member of the team is offered an invitation")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM workspace_members WHERE workspace_id = $1 AND user_id = $2", owner.Workspace.ID, ana.User.ID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(get(owner, "/staffs"), `action="/team/invite"`) {
		t.Error("someone removed from the team can't be invited again")
	}
}
