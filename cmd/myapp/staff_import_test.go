package main

import (
	"archive/zip"
	"bytes"
	"context"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// staffWorkbook is a small .xlsx with these rows of text.
func staffWorkbook(t *testing.T, rows ...[]string) []byte {
	t.Helper()
	var sheet strings.Builder
	sheet.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for _, r := range rows {
		sheet.WriteString("<row>")
		for _, c := range r {
			sheet.WriteString(`<c t="inlineStr"><is><t>` + html.EscapeString(c) + `</t></is></c>`)
		}
		sheet.WriteString("</row>")
	}
	sheet.WriteString("</sheetData></worksheet>")
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"xl/workbook.xml":            `<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Staff" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   sheet.String(),
	} {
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

// #1399: staff come in from Excel or CSV after a check, once, with no pay,
// no SSN and no access.
func TestStaffImport(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_staff_import")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewStaffService(repository.NewStaffRepository(repository.New(pool)))
	r := render.NewRenderer(loadTemplates(t), false)
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	member := owner
	member.Role = domain.RoleMember
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner

	mux := http.NewServeMux()
	h := &handlers.StaffImportHandler{Renderer: r, StaffService: svc}
	mux.Handle("/staffs/import", h)
	mux.Handle("/staffs/import/", h)
	send := func(acct domain.Account, target, ctype string, body []byte) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		rec := httptest.NewRecorder()
		asAccount(acct, mux).ServeHTTP(rec, req)
		return rec
	}
	upload := func(acct domain.Account, name string, data []byte) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile("file", name)
		_, _ = fw.Write(data)
		_ = mw.Close()
		return send(acct, "/staffs/import", mw.FormDataContentType(), buf.Bytes())
	}
	save := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return send(acct, "/staffs/import/save", "application/x-www-form-urlencoded", []byte(form.Encode()))
	}
	hidden := func(page string) url.Values {
		t.Helper()
		v := url.Values{}
		for _, n := range []string{"key", "rows"} {
			m := regexp.MustCompile(`name="` + n + `" value="([^"]*)"`).FindStringSubmatch(page)
			if m == nil {
				t.Fatalf("check page has no %s:\n%s", n, page)
			}
			v.Set(n, html.UnescapeString(m[1]))
		}
		return v
	}
	count := func(from string) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+from).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	users := count("users")

	book := staffWorkbook(t,
		[]string{"Full Name", "Position", "SSN", "Hourly Rate", "Phone", "Email"},
		[]string{"Ana <b>Diaz</b>", "Cook", "123-45-6789", "99", "555-123-4567", "ana@example.com"},
		[]string{"Bo", "", "", "", "12", ""})
	if rec := upload(member, "staff.xlsx", book); rec.Code != http.StatusForbidden {
		t.Fatalf("member upload: %d", rec.Code)
	}
	rec := upload(owner, "staff.xlsx", book)
	page := rec.Body.String()
	for _, want := range []string{"2 people to add", "Columns not imported: SSN, Hourly Rate", "Phone “12” left out", "Ana &lt;b&gt;Diaz"} {
		if !strings.Contains(page, want) {
			t.Errorf("check page (%d) missing %q", rec.Code, want)
		}
	}
	if strings.Contains(page, "6789") || strings.Contains(page, "<b>Diaz") {
		t.Fatal("check page shows an SSN or raw HTML")
	}
	if count("staff") != 0 {
		t.Fatal("the check saved someone")
	}

	form := hidden(page)
	if rec := save(member, form); rec.Code != http.StatusForbidden {
		t.Fatalf("member save: %d", rec.Code)
	}
	if loc := save(owner, form).Header().Get("Location"); loc != "/staffs?msg=added_many&n=2" {
		t.Fatalf("save: %q", loc)
	}
	if loc := save(owner, form).Header().Get("Location"); loc != "/staffs?msg=added_before" || count("staff") != 2 {
		t.Fatalf("save twice: %q, %d staff", loc, count("staff"))
	}
	if count("staff WHERE wage IS NULL AND ssn IS NULL AND ssn_last4 IS NULL AND user_id IS NULL AND status = 'active'") != 2 {
		t.Error("import set pay, an SSN or a login")
	}

	// The same people from another file are skipped; another business starts empty.
	csv := []byte("Name,Email\nSomeone Else,ANA@example.com\nBo,\n")
	if page := upload(owner, "staff.csv", csv).Body.String(); !strings.Contains(page, "0 people to add, 2 skipped") {
		t.Error("people already on the list were not skipped")
	}
	page = upload(other, "staff.csv", csv).Body.String()
	if !strings.Contains(page, "2 people to add") {
		t.Error("another business's staff affected this list")
	}
	if save(other, hidden(page)); count("staff") != 4 || count("(SELECT DISTINCT workspace_id FROM staff) x") != 2 {
		t.Error("each business must keep its own staff")
	}

	// Hostile and broken input is refused with a reason, and saves nobody.
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"no name column": upload(owner, "x.csv", []byte("SSN,Rate\n123-45-6789,9\n")),
		"broken list":    save(owner, url.Values{"key": {"k"}, "rows": {"[{"}}),
		"no list":        save(owner, url.Values{"key": {"k"}}),
		"too large":      upload(owner, "x.csv", bytes.Repeat([]byte("a,b\n"), 2<<20)),
	} {
		if rec.Code < 400 || rec.Code >= 500 || !strings.Contains(rec.Body.String(), `role="alert"`) || strings.Contains(rec.Body.String(), "6789") {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if count("staff") != 4 || count("users") != users || count("invitations") != 0 {
		t.Error("import changed something it should not")
	}
}
