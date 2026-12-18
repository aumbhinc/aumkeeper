package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A GET only shows the button: it never touches the store, so a mail
// scanner that opens the link cannot unsubscribe anyone.
func TestUnsubscribeGetOnlyConfirms(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("GET /unsubscribe/{token}", NewUnsubscribeHandler(nil))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/unsubscribe/abc%22%3E", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `method="post"`) || strings.Contains(body, `abc">`) {
		t.Fatalf("code %d, body %q", rec.Code, body)
	}
}
