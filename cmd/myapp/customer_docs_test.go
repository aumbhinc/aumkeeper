package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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

var (
	docTestPDF = []byte("%PDF-1.4\n1 0 obj << /Type /Catalog >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF\n")
	docTestPNG = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{0}, 64)...)
)

// postFile sends a multipart form with one file, from browser b.
func postFile(t *testing.T, b *browser, path string, fields map[string]string, fileName string, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	if data != nil {
		fw, err := w.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(data)
	}
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "https://app.test"+path, &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Origin", "https://app.test")
	for name, value := range b.cookies {
		req.AddCookie(&http.Cookie{Name: name, Value: value})
	}
	rec := httptest.NewRecorder()
	b.app.ServeHTTP(rec, req)
	return rec
}

// TestCustomerDocuments covers wholesale customers' documents: owners
// upload, view and verify resale certificates, ask the customer for
// documents through a link the customer uploads to without an account,
// and nobody outside the business (or below owner/admin) sees them.
func TestCustomerDocuments(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_customer_docs")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	owner := newAccount(t, ctx, pool, "docs-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "docs-neighbor@example.test")
	var cust int
	if err := pool.QueryRow(ctx, `INSERT INTO customers (workspace_id, company, email, price_level, status)
		VALUES ($1, 'Rivera Wholesale', 'buyer@rivera.test', 'wholesale', 'active') RETURNING id`, owner.Workspace.ID).Scan(&cust); err != nil {
		t.Fatal(err)
	}
	member, err := accounts.UpsertUser(ctx, "docs-member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, 'member')`, owner.Workspace.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	logins := 0
	login := func(u domain.User) string {
		t.Helper()
		logins++
		token := strings.Repeat("d", 40) + strconv.Itoa(100+logins)
		hash := sha256Sum(token)
		if err := accounts.CreateSession(ctx, u.ID, hash, time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		return token
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	newBrowser := func(session string) *browser {
		b := &browser{t: t, app: app, cookies: map[string]string{}}
		if session != "" {
			b.cookies["aumkeeper_session"] = session
		}
		return b
	}
	office, other, staff, visitor := newBrowser(login(owner.User)), newBrowser(login(neighbor.User)), newBrowser(login(member)), newBrowser("")
	base := "/customers/" + strconv.Itoa(cust) + "/documents"

	// The customer card shows the missing certificate and links to documents.
	if body := office.page("/customers?customer=" + strconv.Itoa(cust)); !strings.Contains(body, `href="`+base+`"`) || !strings.Contains(body, "No resale certificate") {
		t.Fatal("the customer card should link to documents and say no certificate is on file")
	}
	if body := office.page(base); !strings.Contains(body, "No resale certificate on file") || !strings.Contains(body, "Rivera Wholesale") {
		t.Fatal("the documents page should say no resale certificate is on file")
	}
	if body := office.page(base); !strings.Contains(body, "What's needed") || !strings.Contains(body, "Ask the customer to upload it.") {
		t.Fatal("the documents page should list what is still needed")
	}

	// Uploads: PDFs and photos only, with a valid state and date.
	next := time.Now().AddDate(1, 0, 0).Format("2006-01-02")
	resale := map[string]string{"kind": "resale_certificate", "number": "SR-123-456", "state": "California", "expires": next}
	if rec := postFile(t, office, base, resale, "notes.txt", []byte("just some text")); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Upload a PDF or a photo") {
		t.Fatalf("a text file: got %d", rec.Code)
	}
	bad := map[string]string{"kind": "resale_certificate", "state": "Narnia"}
	if rec := postFile(t, office, base, bad, "cert.pdf", docTestPDF); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Choose a US state") {
		t.Fatalf("an unknown state: got %d", rec.Code)
	}
	if rec := postFile(t, office, base, map[string]string{"kind": "resale_certificate"}, "", nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("no file: got %d", rec.Code)
	}
	if rec := postFile(t, office, base, resale, "../../etc/cert.pdf", docTestPDF); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "msg=added") {
		t.Fatalf("upload: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	var docID int
	var fileName string
	if err := pool.QueryRow(ctx, `SELECT id, file_name FROM customer_documents WHERE customer_id = $1`, cust).Scan(&docID, &fileName); err != nil || fileName != "cert.pdf" {
		t.Fatalf("stored document: %q %v", fileName, err)
	}
	doc := base + "/" + strconv.Itoa(docID)
	page := office.page(base)
	if !strings.Contains(page, "Received, not checked") {
		t.Fatal("after an upload the checklist should show the resale certificate as received, not checked")
	}
	for _, want := range []string{"Resale certificate needs checking", "California", "#SR-123-456", "Mark verified"} {
		if !strings.Contains(page, want) {
			t.Fatalf("documents page should show %q", want)
		}
	}
	rec := office.do(http.MethodGet, doc, nil)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/pdf" || rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), "inline") || !bytes.Equal(rec.Body.Bytes(), docTestPDF) {
		t.Fatalf("viewing the file: %d %v", rec.Code, rec.Header())
	}

	// Verifying it makes the certificate count.
	office.expect(http.MethodPost, doc+"/verify", url.Values{"verified": {"1"}}, base, "msg", "verified")
	if !strings.Contains(office.page(base), "Resale certificate on file") {
		t.Fatal("a verified certificate should be on file")
	}
	if !strings.Contains(office.page("/customers?customer="+strconv.Itoa(cust)), "Resale certificate on file") {
		t.Fatal("the customer card should show the certificate on file")
	}

	// Nobody else can see or change them.
	for _, path := range []string{base, doc} {
		if rec := other.do(http.MethodGet, path, nil); rec.Code != http.StatusNotFound {
			t.Fatalf("another business GET %s: got %d", path, rec.Code)
		}
		if rec := staff.do(http.MethodGet, path, nil); rec.Code != http.StatusForbidden {
			t.Fatalf("a member GET %s: got %d", path, rec.Code)
		}
	}
	if rec := other.do(http.MethodPost, doc+"/delete", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("another business deleting: got %d", rec.Code)
	}
	if strings.Contains(staff.page("/customers?customer="+strconv.Itoa(cust)), `href="`+base+`"`) {
		t.Fatal("members should not get the documents link")
	}

	// Ask the customer: by email, or a link to copy.
	office.expect(http.MethodPost, base+"/request", url.Values{"kinds": {"w9", "business_license"}, "message": {"Needed before Friday"}, "send": {"email"}}, base, "msg", "emailed")
	if len(mailer.sent) != 1 || mailer.sent[0].To != "buyer@rivera.test" || !strings.Contains(mailer.sent[0].Body, "/docs/") || !strings.Contains(mailer.sent[0].Body, "W-9") {
		t.Fatalf("request email: %+v", mailer.sent)
	}
	if rec := office.do(http.MethodPost, base+"/request", url.Values{"send": {"link"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a request with nothing chosen: got %d", rec.Code)
	}
	rec = office.do(http.MethodPost, base+"/request", url.Values{"kinds": {"w9", "resale_certificate"}, "send": {"link"}})
	link := regexp.MustCompile(`/docs/[A-Za-z0-9_-]{43}`).FindString(rec.Body.String())
	if rec.Code != http.StatusOK || link == "" {
		t.Fatalf("creating a link: got %d, link %q", rec.Code, link)
	}

	// The customer uploads without an account.
	up := visitor.page(link)
	for _, want := range []string{"Hi Rivera Wholesale", "W-9", "Resale certificate", "Certificate number"} {
		if !strings.Contains(up, want) {
			t.Fatalf("upload page should show %q", want)
		}
	}
	if rec := postFile(t, visitor, link, map[string]string{"kind": "credit_application"}, "app.pdf", docTestPDF); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a document not asked for: got %d", rec.Code)
	}
	if rec := postFile(t, visitor, link, map[string]string{"kind": "w9"}, "w9.png", docTestPNG); rec.Code != http.StatusSeeOther {
		t.Fatalf("customer upload: got %d %s", rec.Code, rec.Body.String())
	}
	if up := visitor.page(link + "?sent=w9"); !strings.Contains(up, "Thanks! We received your W-9.") || !strings.Contains(up, "Received") {
		t.Fatal("the upload page should confirm the W-9")
	}
	if rec := postFile(t, visitor, link, map[string]string{"kind": "resale_certificate", "state": "Nevada", "number": "NV-9"}, "resale.pdf", docTestPDF); rec.Code != http.StatusSeeOther {
		t.Fatalf("customer resale upload: got %d", rec.Code)
	}
	if !strings.Contains(visitor.page(link), "All set, thank you!") {
		t.Fatal("after every document the page should say all set")
	}
	if page := office.page(base); !strings.Contains(page, "From customer") || !strings.Contains(page, "NV-9") {
		t.Fatal("the owner should see what the customer uploaded")
	}

	// Cancelling the link stops it.
	var reqID int
	if err := pool.QueryRow(ctx, `SELECT id FROM customer_document_requests WHERE customer_id = $1 AND last_upload_at IS NOT NULL`, cust).Scan(&reqID); err != nil {
		t.Fatal(err)
	}
	office.expect(http.MethodPost, base+"/requests/"+strconv.Itoa(reqID)+"/cancel", nil, base, "msg", "cancelled")
	if rec := visitor.do(http.MethodGet, link, nil); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "expired or was cancelled") {
		t.Fatalf("a cancelled link: got %d", rec.Code)
	}
	if rec := visitor.do(http.MethodGet, "/docs/not-a-real-token", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown link: got %d", rec.Code)
	}

	// An expired certificate no longer counts; deleting removes it.
	if _, err := pool.Exec(ctx, `UPDATE customer_documents SET expires_on = CURRENT_DATE - 2 WHERE kind = 'resale_certificate'`); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(office.page(base), "Resale certificate expired") {
		t.Fatal("an expired certificate should say so")
	}
	office.expect(http.MethodPost, doc+"/delete", nil, base, "msg", "deleted")
	if rec := office.do(http.MethodGet, doc, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("a deleted document: got %d", rec.Code)
	}
}

func sha256Sum(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}
