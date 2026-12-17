package handlers

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

// The binding is read from the header, a form field or a multipart field;
// a matching or missing binding passes, another business is refused with
// 409, and a form body that can't be read is refused before the handler.
func TestOtherBusiness(t *testing.T) {
	form := func(v url.Values) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/addcustomer", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	multi := func(business string) *http.Request {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("firstName", "Ann")
		_ = mw.WriteField(render.BusinessField, business)
		fw, _ := mw.CreateFormFile("image", "a.jpg")
		_, _ = fw.Write([]byte("jpeg"))
		_ = mw.Close()
		r := httptest.NewRequest(http.MethodPost, "/addcustomer", &buf)
		r.Header.Set("Content-Type", mw.FormDataContentType())
		return r
	}
	header := func(business string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/x", strings.NewReader(`{"a":1}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(render.BusinessHeader, business)
		return r
	}
	cases := []struct {
		name   string
		req    *http.Request
		status int // 0: let through
	}{
		{"GET is never checked", httptest.NewRequest(http.MethodGet, "/addcustomer?_business=9", nil), 0},
		{"same business", form(url.Values{render.BusinessField: {"7"}}), 0},
		{"no binding (older page)", form(url.Values{"firstName": {"Ann"}}), 0},
		{"other business", form(url.Values{render.BusinessField: {"9"}}), http.StatusConflict},
		{"multipart, same", multi("7"), 0},
		{"multipart, other", multi("9"), http.StatusConflict},
		{"header, same", header("7"), 0},
		{"header, other", header("9"), http.StatusConflict},
		{"JSON without header", func() *http.Request {
			r := header("")
			r.Header.Del(render.BusinessHeader)
			return r
		}(), 0},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		ran := false
		boundToSession(rec, c.req, 7, func() { ran = true })
		if c.status == 0 && (!ran || rec.Code != http.StatusOK) {
			t.Errorf("%s: should pass, got ran=%v %d", c.name, ran, rec.Code)
		}
		if c.status != 0 && (ran || rec.Code != c.status) {
			t.Errorf("%s: got ran=%v %d, want %d", c.name, ran, rec.Code, c.status)
		}
	}

	// A multipart form keeps its fields and file for the handler.
	r := multi("7")
	boundToSession(httptest.NewRecorder(), r, 7, func() {})
	if err := r.ParseMultipartForm(1 << 20); err != nil || r.FormValue("firstName") != "Ann" || len(r.MultipartForm.File["image"]) != 1 {
		t.Errorf("handler lost the parsed form: %v", err)
	}

	// An oversized form is refused, not passed on as an empty one.
	big := form(url.Values{"notes": {strings.Repeat("x", 64)}})
	rec := httptest.NewRecorder()
	big.Body = http.MaxBytesReader(rec, big.Body, 16)
	ran := false
	boundToSession(rec, big, 7, func() { ran = true })
	if ran || rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized form: ran=%v %d", ran, rec.Code)
	}
}
