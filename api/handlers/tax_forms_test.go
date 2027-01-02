package handlers

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestTaxFormIsolation(t *testing.T) {
	pool, ctx := prospectPool(t)
	a, b := newBusiness(t, ctx, "w9a"), newBusiness(t, ctx, "w9b")
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	h := NewTaxForms(pool, key)
	request := func(user domain.Account, query string, form url.Values, code int) string {
		t.Helper()
		method := "GET"
		if form != nil {
			method = "POST"
		}
		r := httptest.NewRequest(method, "/settings/tax-forms"+query, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(WithAccount(ctx, user)))
		if w.Code != code {
			t.Fatalf("got %d, want %d", w.Code, code)
		}
		return w.Body.String()
	}
	admin := a
	admin.Role = domain.RoleAdmin
	request(admin, "", nil, 403)
	form := url.Values{"action": {"profile"}, "name": {"Sample"}, "type": {"EIN"}, "tin": {"123456789"}, "address": {"123 Test"}, "city": {"Example LA 71111"}, "class": {"Partnership"}, "revision": {"0"}, "signer": {"Test Person"}}
	request(a, "", form, 400)
	form.Set("status", "subject")
	request(a, "", form, 303)
	request(a, "", form, 400)
	page := request(a, "", nil, 200)
	if strings.Contains(page, "123456789") || !strings.Contains(page, "6789") || !strings.Contains(page, "Omitted because") {
		t.Fatal("mask or certification")
	}
	var id int64
	var payload []byte
	if err := pool.QueryRow(ctx, "SELECT id,payload FROM tax_records WHERE workspace_id=$1", a.Workspace.ID).Scan(&id, &payload); err != nil || bytes.Contains(payload, []byte("123456789")) {
		t.Fatal("storage", err)
	}
	sign := url.Values{"action": {"signed"}, "revision": {fmt.Sprint(id)}, "signature": {"Test Person"}, "review": {"yes"}}
	request(a, "", sign, 400)
	sign.Set("confirm", "yes")
	request(b, "", sign, 400)
	request(a, "", sign, 303)
	request(a, "", sign, 303)
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*),max(id) FROM tax_records WHERE workspace_id=$1 AND kind='signed'", a.Workspace.ID).Scan(&count, &id); err != nil || count != 1 {
		t.Fatal("signed copies", count, err)
	}
	query := fmt.Sprintf("?document=%d", id)
	request(b, query, nil, 404)
	if !strings.HasPrefix(request(a, query, nil, 200), "%PDF-") {
		t.Fatal("missing PDF")
	}
	if err := pool.QueryRow(ctx, "INSERT INTO suppliers(workspace_id,name) VALUES($1,'Example Vendor') RETURNING id", a.Workspace.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	vendor := url.Values{"action": {"requested"}, "vendor": {fmt.Sprint(id)}}
	request(b, "", vendor, 400)
	request(a, "", vendor, 303)
	if !strings.Contains(request(a, "", nil, 200), "requested") {
		t.Fatal("missing request")
	}

	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	_ = m.WriteField("action", "received")
	_ = m.WriteField("vendor", fmt.Sprint(id))
	part, err := m.CreateFormFile("file", "sample.pdf")
	if err != nil {
		t.Fatal(err)
	}
	pdf := request(a, query, nil, 200)
	_, _ = part.Write([]byte(pdf))
	_ = m.Close()
	r := httptest.NewRequest("POST", "/settings/tax-forms", &body)
	r.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r.WithContext(WithAccount(ctx, a)))
	if w.Code != 303 {
		t.Fatal(w.Code)
	}
	if err := pool.QueryRow(ctx, "SELECT id FROM tax_records WHERE workspace_id=$1 AND supplier_id=$2 AND kind='received'", a.Workspace.ID, id).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("?document=%d", id)
	request(b, path, nil, 404)
	if request(a, path, nil, 200) != pdf {
		t.Fatal("vendor PDF changed")
	}
}

func TestTaxGuideOnlyForwardsFixedQuestion(t *testing.T) {
	called := false
	h := TaxGuide(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		b, err := io.ReadAll(r.Body)
		if err != nil || bytes.Contains(b, []byte("private-value")) || !bytes.Contains(b, []byte("certification")) || r.URL.RawQuery != "" {
			t.Fatal("unexpected prompt")
		}
	}))
	r := httptest.NewRequest("POST", "/settings/tax-forms/help/certification?private-value", strings.NewReader("private-value"))
	r.SetPathValue("topic", "certification")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 || called {
		t.Fatal("unauthenticated request")
	}
	h.ServeHTTP(httptest.NewRecorder(), r.WithContext(WithAccount(r.Context(), domain.Account{Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner})))
	if !called {
		t.Fatal("missing prompt")
	}
}

func TestTaxFormsRequireKey(t *testing.T) {
	r := httptest.NewRequest("GET", "/settings/tax-forms", nil)
	w := httptest.NewRecorder()
	acct := domain.Account{User: domain.User{ID: 1}, Workspace: &domain.Workspace{ID: 1}, Role: domain.RoleOwner}
	NewTaxForms(nil, "invalid").ServeHTTP(w, r.WithContext(WithAccount(r.Context(), acct)))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestTaxFormGuideOmitsWorkspace(t *testing.T) {
	model := &ctxGuide{}
	handler := GuideHandler(TaxEducation{GuideModel: model}, NewRateLimiter(1, time.Minute), nil)
	owner := domain.Account{Workspace: &domain.Workspace{ID: 42, Name: "Private business"}, Role: domain.RoleOwner}
	if guideAskAs(handler, `{"question":"Explain certification"}`, &owner) != 200 || len(model.ok) != 1 || model.ok[0] {
		t.Fatal("workspace leaked to guide")
	}
}
