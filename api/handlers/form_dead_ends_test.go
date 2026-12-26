package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type noMore struct{ key string }

func (l *noMore) Allow(key string) bool { l.key = key; return false }

// #1607: when a form can't be handled, the owner gets a page with a link that
// is an ordinary visit, never a reload that sends the form again.
func TestFormDeadEndsHaveAWayBack(t *testing.T) {
	req := func(method string) *http.Request {
		r := httptest.NewRequest(method, "https://app.test/products/1/stock", nil)
		r.Header.Set("Accept", "text/html")
		r.Header.Set("Referer", "https://app.test/products/1?a=1&b=\"><script>")
		return r
	}
	limit := &noMore{}
	for name, h := range map[string]http.HandlerFunc{
		"session unreadable": serviceUnavailable,
		"too many photos": LimitPhotos(limit, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Error("a refused photo was handled")
		})).ServeHTTP,
	} {
		rec := httptest.NewRecorder()
		h(rec, req(http.MethodPost))
		body := rec.Body.String()
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(body, `href="/products/1?a=1`) {
			t.Errorf("%s: %d, no page with a link back:\n%s", name, rec.Code, body)
		}
		if strings.Contains(body, "Reload") || strings.Contains(body, "<script>") {
			t.Errorf("%s: offers a reload, or didn't escape the address", name)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: no Retry-After", name)
		}
	}
	if !strings.HasPrefix(limit.key, "ws") {
		t.Errorf("photos are counted by %q, want by business", limit.key)
	}

	// A page that was only being read can still be reloaded.
	rec := httptest.NewRecorder()
	serviceUnavailable(rec, req(http.MethodGet))
	if !strings.Contains(rec.Body.String(), "Reload this page") {
		t.Error("a page being read lost its reload link")
	}
}
