package handlers

import (
	"html/template"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Under no-referrer a browser posts a form with "Origin: null", which is
// refused from one that sends no Sec-Fetch-Site (Safari before 16.4). Every
// page with a form that sets a policy sends strict-origin instead: the
// origin only, never the path or query that holds a private token (#1377).
// The claim page has its own test (TestOwnerClaimWithOriginOnly).
//
// No database: each page is answered before any query.
func TestPagesWithAFormKeepTheOrigin(t *testing.T) {
	const secret = "secret-1377"
	stub := render.NewRenderer(template.Must(template.New("").Parse(
		`{{define "auth_verify"}}{{end}}{{define "invite_accept"}}{{end}}{{define "customer_doc_upload"}}{{end}}`)), false)
	signIn := &OnboardingHandler{Renderer: stub}
	team := &TeamHandler{Renderer: stub, Service: &services.TeamService{}}
	docs := &CustomerDocsHandler{Renderer: stub, Docs: &services.CustomerDocService{}}
	store := repository.Storefront{Slug: "corner", DisplayName: "Corner Shop"}
	var founder *FounderDirect // switched off: the headers are set first

	pages := []struct {
		name, method, target string
		serve                http.HandlerFunc
	}{
		{"sign-in link", http.MethodGet, "/auth/verify?token=" + secret, signIn.confirm},
		{"sign-in post", http.MethodPost, "/auth/verify", signIn.verify},
		{"two-factor code", http.MethodGet, TwoFactorCodePath, signIn.showSecondFactor},
		{"invitation link", http.MethodGet, "/invite?token=" + secret, team.confirm},
		{"invitation post", http.MethodPost, "/invite", team.accept},
		{"document upload link", http.MethodGet, "/docs/" + secret, docs.upload},
		{"unsubscribe link", http.MethodGet, "/unsubscribe/" + secret, NewUnsubscribeHandler(nil).ServeHTTP},
		{"founder contact", http.MethodGet, "/founder-direct", founder.ServeHTTP},
		{"quote request", http.MethodGet, "/shop/corner/ask", func(w http.ResponseWriter, r *http.Request) {
			renderInquiry(w, http.StatusOK, inquiryView{Store: store})
		}},
		{"order recovery", http.MethodGet, "/shop/corner/order?t=" + secret, func(w http.ResponseWriter, r *http.Request) {
			privatePage(w)
			renderPickupRecover(w, http.StatusNotFound, pickupRecoverView{Store: store, Invalid: true})
		}},
	}
	for _, p := range pages {
		t.Run(p.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			p.serve(w, httptest.NewRequest(p.method, p.target, nil))
			// strict-origin and nothing longer: strict-origin-when-cross-origin
			// would send the path to this site.
			if got := w.Header().Get("Referrer-Policy"); got != "strict-origin" {
				t.Errorf("Referrer-Policy %q, want strict-origin", got)
			}
			if strings.Contains(w.Body.String(), `name="referrer" content="no-referrer"`) {
				t.Error("the page's meta tag overrides the header with no-referrer")
			}
		})
	}
}

// A meta tag overrides the header, so no template with a form may carry
// no-referrer.
func TestNoTemplateWithAFormUsesNoReferrer(t *testing.T) {
	for _, dir := range []string{"../templates", "commerce_pages"} {
		files := os.DirFS(dir)
		err := fs.WalkDir(files, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
				return err
			}
			page, err := fs.ReadFile(files, path)
			if err != nil {
				return err
			}
			if s := strings.ToLower(string(page)); strings.Contains(s, "<form") && strings.Contains(s, `content="no-referrer"`) {
				t.Errorf("%s/%s has a form and no-referrer: use strict-origin (#1377)", dir, path)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
