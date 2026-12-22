package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// #1198: only a plain local page is ever remembered or returned to. The
// values below include the one a review found: "/../\evil.test" passes a
// prefix check, but http.Redirect cleans it to "/\evil.test", which browsers
// read as another site.
func TestReturnPath(t *testing.T) {
	for _, ok := range []string{"/online-store", "/online-store?first=1", "/products/12"} {
		if !returnPath(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		"", "/", "online-store", "//evil.test", "/\\evil.test", "/../\\evil.test", "/x/../\\evil.test",
		"/%5Cevil.test", "/%2E%2E/%5Cevil.test", "/a/../b", "/./a", "/a//b", "https://evil.test/", "/auth/logout",
		"/x\r\nSet-Cookie: a=b", "/x\x7f", "/\tx",
	} {
		if returnPath(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRememberOnlyPageLoads(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		headers map[string]string
		want    bool
	}{
		{"navigation", http.MethodGet, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{"old browser page", http.MethodGet, map[string]string{"Accept": "text/html,application/xhtml+xml"}, true},
		{"background poll", http.MethodGet, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Accept": "*/*"}, false},
		{"iframe", http.MethodGet, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}, false},
		{"no hints", http.MethodGet, nil, false},
		{"form post", http.MethodPost, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, false},
	}
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "/online-store", nil)
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		rememberReturn(w, r)
		got := false
		for _, ck := range w.Result().Cookies() {
			got = got || (ck.Name == returnCookie && ck.MaxAge > 0)
		}
		if got != c.want {
			t.Errorf("%s: remembered=%v, want %v", c.name, got, c.want)
		}
	}
}

func TestTakeReturnRefusesForgedValues(t *testing.T) {
	for raw, want := range map[string]string{
		url.QueryEscape("/online-store"):     "/online-store",
		url.QueryEscape("/../\\evil.test"):   "",
		url.QueryEscape("//evil.test"):       "",
		url.QueryEscape("https://evil.test"): "",
		"%ZZ":                                "",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: returnCookie, Value: raw})
		w := httptest.NewRecorder()
		if got := takeReturn(w, r); got != want {
			t.Errorf("cookie %q: %q, want %q", raw, got, want)
		}
		if len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].MaxAge >= 0 {
			t.Errorf("cookie %q was not cleared", raw)
		}
	}
	// Signed-in destinations: a business owner goes back; others don't.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: returnCookie, Value: url.QueryEscape("/online-store")})
	if got := signedInDestination(httptest.NewRecorder(), r, "/onboarding"); got != "/onboarding" {
		t.Errorf("new person: %q", got)
	}
	if got := signedInDestination(httptest.NewRecorder(), r, "/dashboard"); got != "/online-store" {
		t.Errorf("owner: %q", got)
	}
}
