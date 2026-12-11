package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
)

// With GOOGLE_ADS_TAG_ID set, public pages load the Google tag and the
// security policy allows it; without it, no page mentions Google tags.
func TestGoogleAdsTagOnPublicPages(t *testing.T) {
	pages := []string{"/", "/features/orders", "/help", "/tools/profit-margin-calculator"}
	get := func(path string) string {
		mux := buildRoutes(render.NewRenderer(loadTemplates(t), false), nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	t.Setenv("GOOGLE_ADS_TAG_ID", "")
	for _, p := range pages {
		if strings.Contains(get(p), "googletagmanager") {
			t.Errorf("%s loads the Google tag without GOOGLE_ADS_TAG_ID", p)
		}
	}

	t.Setenv("GOOGLE_ADS_TAG_ID", "AW-123456789")
	t.Setenv("GOOGLE_ADS_SIGNUP_LABEL", "AbC-D_efG12")
	for _, p := range pages {
		body := get(p)
		if !strings.Contains(body, "gtag/js?id=AW-123456789") {
			t.Errorf("%s does not load the Google tag", p)
		}
		if strings.Contains(body, `"conversion"`) {
			t.Errorf("%s reports a sign-up conversion", p)
		}
	}
	// The conversion is only on the welcome dashboard, which needs a
	// signed-in account; other dashboard visits never load the tag.
	if body := get("/dashboard"); strings.Contains(body, "googletagmanager") {
		t.Error("ordinary dashboard visits load the Google tag")
	}
	if !strings.Contains(httpsec.ContentSecurityPolicy, "https://www.googletagmanager.com") {
		t.Error("CSP blocks the Google tag")
	}
}
