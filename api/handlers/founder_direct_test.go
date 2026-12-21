package handlers

import (
	"html"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

type directTransport func(*http.Request) (*http.Response, error)

func (f directTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFounderDirectVerification(t *testing.T) {
	const number = "+12025550147"
	const success = `{"success":true,"hostname":"aumkeeper.test","action":"founder_direct"}`
	const post = "cf-turnstile-response=proof"
	t.Setenv("FOUNDER_DIRECT_ENABLED", "true")
	t.Setenv("FOUNDER_DIRECT_AVAILABLE", "true")
	t.Setenv("FOUNDER_DIRECT_NUMBER", number)
	t.Setenv("TURNSTILE_SITE_KEY", "widget-key")
	t.Setenv("TURNSTILE_SECRET_KEY", "private-key")
	tmpl := template.Must(template.ParseFiles("../templates/founder_direct.html", "../templates/partials/app_meta.html"))
	makeHandler := func() *FounderDirect {
		return NewFounderDirect(render.NewRenderer(tmpl, false), "https://aumkeeper.test", nil)
	}
	for key, v := range map[string]string{"FOUNDER_DIRECT_ENABLED": "false", "FOUNDER_DIRECT_AVAILABLE": "false", "FOUNDER_DIRECT_NUMBER": "+123;ext=10", "TURNSTILE_SECRET_KEY": "1x0000000000000000000000000000000AA"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, v)
			if makeHandler() != nil {
				t.Fatal("unsafe configuration enabled")
			}
		})
	}
	for _, tc := range []struct {
		name, form, reply     string
		upstream, want, calls int
	}{
		{"success", post, success, 200, 200, 1},
		{"rejected", post, `{"success":false}`, 200, 403, 1},
		{"wrong host", post, strings.Replace(success, "aumkeeper.test", "other.test", 1), 200, 403, 1},
		{"wrong action", post, strings.Replace(success, "founder_direct", "other", 1), 200, 403, 1},
		{"malformed", post, "{", 200, 403, 1},
		{"outage", post, success, 503, 403, 1},
		{"duplicate", post + "&" + post, success, 200, 403, 0},
		{"oversize", post + strings.Repeat("a", 9000), success, 200, 403, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := makeHandler()
			calls := 0
			h.client.Transport = directTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || r.URL.String() != "https://challenges.cloudflare.com/turnstile/v0/siteverify" || r.PostFormValue("secret") != "private-key" || r.PostFormValue("response") != "proof" || len(r.PostForm) != 2 {
					t.Error("unexpected verification request")
				}
				return &http.Response{StatusCode: tc.upstream, Body: io.NopCloser(strings.NewReader(tc.reply))}, nil
			})
			rec := submitDirect(h, tc.form)
			if rec.Code != tc.want || calls != tc.calls || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
				t.Fatalf("status %d calls %d", rec.Code, calls)
			}
			body := html.UnescapeString(rec.Body.String())
			if strings.Contains(body, "private-key") {
				t.Fatal("secret exposed")
			}
			if tc.want != 200 {
				if strings.Contains(body, number[1:]) {
					t.Fatal("contact exposed")
				}
				return
			}
			if !strings.Contains(body, "tel:"+number) || !strings.Contains(body, "sms:"+number) || strings.Contains(body, "<script") || strings.Contains(body, "ZgotmplZ") {
				t.Fatal("expected both direct links and no scripts")
			}
		})
	}
	for _, limit := range []string{"perIP", "total"} {
		t.Run(limit, func(t *testing.T) {
			h := makeHandler()
			if limit == "total" {
				h.total.Limit = 1
			} else {
				h.perIP.Limit = 1
			}
			h.client.Transport = directTransport(func(*http.Request) (*http.Response, error) {
				t.Fatal("throttled request reached provider")
				return nil, nil
			})
			if submitDirect(h, "").Code != 403 || submitDirect(h, post).Code != 429 {
				t.Error("rate limit not enforced")
			}
		})
	}
}

func submitDirect(h *FounderDirect, form string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "https://aumkeeper.test/founder-direct", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}
