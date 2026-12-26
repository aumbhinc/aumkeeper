package main

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"html"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/services"
)

// twoSheets is a workbook with a sheet of notes, a sheet of routines and a
// hidden sheet of old ones.
func twoSheets(t *testing.T) []byte {
	t.Helper()
	cell := func(ref, v string) string { return `<c r="` + ref + `" t="inlineStr"><is><t>` + v + `</t></is></c>` }
	sheet := func(rows ...string) string {
		return `<worksheet><sheetData>` + strings.Join(rows, "") + `</sheetData></worksheet>`
	}
	head := `<row r="1">` + cell("A1", "Title") + cell("B1", "How often") + cell("C1", "Steps") + `</row>`
	parts := map[string]string{
		"xl/workbook.xml": `<workbook xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets>` +
			`<sheet name="Notes" sheetId="1" r:id="a"/><sheet name="Night list" sheetId="2" r:id="b"/><sheet name="Old list" sheetId="3" r:id="c" state="hidden"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": `<Relationships><Relationship Id="a" Target="worksheets/sheet1.xml"/><Relationship Id="b" Target="worksheets/sheet2.xml"/><Relationship Id="c" Target="worksheets/sheet3.xml"/></Relationships>`,
		"xl/worksheets/sheet1.xml":   sheet(`<row r="1">` + cell("A1", "Call the ice man on Fridays") + `</row>`),
		"xl/worksheets/sheet2.xml": sheet(head, `<row r="2">`+cell("A2", "Face the shelves")+cell("B2", "every 2 hours night")+cell("C2", "Pull items forward&#10;Check the price tags")+`</row>`,
			`<row r="3" hidden="1">`+cell("A3", "Mop the floor")+cell("B3", "daily at 04:00")+cell("C3", "Mop")+`</row>`),
		"xl/worksheets/sheet3.xml": sheet(head, `<row r="2">`+cell("A2", "Old job")+cell("B2", "daily")+cell("C2", "Do it")+`</row>`),
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for name, body := range parts {
		w, _ := z.Create(name)
		_, _ = w.Write([]byte(body))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// An owner imports the Excel sheet they keep (#1427): they see what it
// adds before anything is saved, pick the sheet when there are several,
// and what is added waits as drafts.
func TestImportRoutinesFromExcel(t *testing.T) {
	s := newStation(t, "e2e_routines_excel")
	routines := func() int { return s.count(`SELECT count(*) FROM routines`) }

	// The blank sheet, in Excel and CSV, is read back whole.
	for _, as := range []string{"", "?as=csv"} {
		rec := s.serve(s.owner, httptest.NewRequest(http.MethodGet, "/routines/template"+as, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Disposition"), "routines-template") {
			t.Fatalf("template%s: %d", as, rec.Code)
		}
		page := s.upload(s.owner, "/routines/import", "file", rec.Body.Bytes(), nil)
		if body := html.UnescapeString(page.Body.String()); page.Code != http.StatusOK || !strings.Contains(body, "Add 11 as drafts") || !strings.Contains(body, "When reported: dry or drinks delivery") {
			t.Fatalf("template%s preview: %d %s", as, page.Code, body)
		}
	}
	if rec := s.serve(s.cashier, httptest.NewRequest(http.MethodGet, "/routines/template", nil)); rec.Code != http.StatusSeeOther {
		t.Errorf("a cashier downloaded the template: %d", rec.Code)
	}
	if routines() != 0 {
		t.Fatal("a preview saved something")
	}

	// Two sheets: nothing is read until the owner picks one.
	book := twoSheets(t)
	page := s.upload(s.admin, "/routines/import", "file", book, nil)
	body := html.UnescapeString(page.Body.String())
	if page.Code != http.StatusOK || !strings.Contains(body, "Which sheet has your routines?") || !strings.Contains(body, `value="Night list"`) || !strings.Contains(body, "hidden in Excel") || strings.Contains(body, `name="save"`) {
		t.Fatalf("no choice of sheet: %d %s", page.Code, body)
	}
	data := regexpValue(t, page.Body.String(), "data")
	page = s.post(s.admin, "/routines/import", url.Values{"data": {data}, "sheet": {"Night list"}})
	body = html.UnescapeString(page.Body.String())
	for _, want := range []string{"From the sheet <b>Night list</b>", "Face the shelves", "Every 2 hours during the night shift", "<li>Pull items forward</li><li>Check the price tags</li>",
		"Not read: Old list, hidden in Excel", "Also in the file, not read: Notes", "Rows 3 are hidden or filtered out", "Add 2 as drafts"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview lacks %q", want)
		}
	}
	if routines() != 0 {
		t.Fatal("choosing a sheet saved something")
	}
	// Only an owner or admin can add them; they wait for the owner.
	if rec := s.post(s.cashier, "/routines/import", url.Values{"data": {data}, "sheet": {"Night list"}, "save": {"1"}}); rec.Code != http.StatusForbidden || routines() != 0 {
		t.Fatalf("a cashier imported: %d", rec.Code)
	}
	if rec := s.post(s.admin, "/routines/import", url.Values{"data": {data}, "sheet": {"Night list"}, "save": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if n := s.count(`SELECT count(*) FROM routines WHERE status = 'draft' AND key IN ('own:face the shelves', 'own:mop the floor')`); n != 2 || routines() != 2 {
		t.Errorf("%d drafts of %d routines, want 2", n, routines())
	}
	// The same file again adds nothing and changes nothing.
	page = s.post(s.admin, "/routines/import", url.Values{"data": {data}, "sheet": {"Night list"}})
	if body := html.UnescapeString(page.Body.String()); !strings.Contains(body, "There is nothing new to add") || strings.Count(body, "You have it already") != 2 {
		t.Errorf("a second import: %s", body)
	}
	if rec := s.post(s.admin, "/routines/import", url.Values{"data": {"not a file"}, "save": {"1"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a damaged form: %d", rec.Code)
	}

	// An Excel time where minutes belong is refused with its row.
	csvTime := "title,how_often,steps,due_minutes\nX,daily,Do it,0:30\n"
	if body := html.UnescapeString(s.upload(s.owner, "/routines/import", "file", []byte(csvTime), nil).Body.String()); !strings.Contains(body, "Row 2: due_minutes must be a whole number") {
		t.Errorf("a time in minutes: %s", body)
	}
}

func regexpValue(t *testing.T, page, name string) string {
	t.Helper()
	at := strings.Index(page, `name="`+name+`" value="`)
	if at < 0 {
		t.Fatalf("no %s on the page", name)
	}
	v := page[at+len(`name="`+name+`" value="`):]
	return html.UnescapeString(v[:strings.IndexByte(v, '"')])
}

// withPicture is the two-sheet workbook with a stored picture added, so
// the file is size bytes or a little more, as an owner's own workbook
// with a logo or a photo can be.
func withPicture(t *testing.T, size int) []byte {
	t.Helper()
	book := twoSheets(t)
	in, err := zip.NewReader(bytes.NewReader(book), int64(len(book)))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range in.File {
		if err := z.Copy(f); err != nil {
			t.Fatal(err)
		}
	}
	w, err := z.CreateHeader(&zip.FileHeader{Name: "xl/media/image1.png", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	pic := make([]byte, max(size-len(book)-200, 0))
	_, _ = rand.NewChaCha8([32]byte{1}).Read(pic) // a photo does not compress
	_, _ = w.Write(pic)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A workbook just under the 1 MB the page offers goes all the way through
// the site's real middleware (#1778 review): the preview sends the file
// back as text, a third larger, which a plain form could not carry under
// the site-wide 1 MB form cap.
func TestImportRoutinesNearTheLimit(t *testing.T) {
	s := newStation(t, "e2e_routines_excel_limit")
	app := secureHandler(asAccount(s.admin, s.mux), false)
	send := func(form map[string]string, file []byte) *httptest.ResponseRecorder {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		for k, v := range form {
			_ = m.WriteField(k, v)
		}
		if file != nil {
			f, _ := m.CreateFormFile("file", "routines.xlsx")
			_, _ = f.Write(file)
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, "/routines/import", &b)
		req.Header.Set("Content-Type", m.FormDataContentType())
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}
	multipartForms := func(page string) {
		t.Helper()
		forms := regexp.MustCompile(`<form[^>]*action="/routines/import"[^>]*>`).FindAllString(page, -1)
		if len(forms) == 0 {
			t.Fatalf("no form: %s", page)
		}
		for _, f := range forms {
			if !strings.Contains(f, `enctype="multipart/form-data"`) {
				t.Errorf("a form the browser would send as a plain form: %s", f)
			}
		}
	}

	book := withPicture(t, 1_000_000)
	if len(book) > services.MaxRoutineFileBytes || len(book) < 990_000 {
		t.Fatalf("the workbook is %d bytes", len(book))
	}
	page := send(nil, book)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Which sheet has your routines?") {
		t.Fatalf("upload: %d %s", page.Code, page.Body)
	}
	multipartForms(page.Body.String())
	data := regexpValue(t, page.Body.String(), "data")
	if plain := (url.Values{"data": {data}, "sheet": {"Night list"}}).Encode(); len(plain) <= httpsec.MaxFormBody {
		t.Fatalf("the file sent back fits a plain form (%d bytes): not near the limit", len(plain))
	}

	page = send(map[string]string{"data": data, "sheet": "Night list"}, nil)
	if body := html.UnescapeString(page.Body.String()); page.Code != http.StatusOK || !strings.Contains(body, "Add 2 as drafts") {
		t.Fatalf("read this sheet: %d %s", page.Code, body)
	}
	multipartForms(page.Body.String())
	if rec := send(map[string]string{"data": regexpValue(t, page.Body.String(), "data"), "sheet": "Night list", "save": "1"}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	if n := s.count(`SELECT count(*) FROM routines WHERE status = 'draft'`); n != 2 {
		t.Errorf("%d drafts, want 2", n)
	}

	// A file over the limit is told so, in words, whether uploaded or sent back.
	big := withPicture(t, services.MaxRoutineFileBytes+50_000)
	if rec := send(nil, big); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose a file up to 1 MB.") {
		t.Errorf("a file over 1 MB: %d %s", rec.Code, rec.Body)
	}
	if rec := send(map[string]string{"data": base64.StdEncoding.EncodeToString(big), "save": "1"}, nil); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose a file up to 1 MB.") {
		t.Errorf("a file over 1 MB sent back: %d %s", rec.Code, rec.Body)
	}
	if n := s.count(`SELECT count(*) FROM routines`); n != 2 {
		t.Errorf("%d routines after the refused files, want 2", n)
	}
}
