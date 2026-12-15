package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

func invoicePhotoRequest(t *testing.T, acct domain.Account, valid bool) *httptest.ResponseRecorder {
	t.Helper()
	return invoicePhotoPost(t, InvoicePhotoHandler(func(context.Context, domain.ProductImage) (assistant.InvoicePhotoDraft, error) {
		t.Fatal("model must not be called")
		return assistant.InvoicePhotoDraft{}, nil
	}), acct, valid)
}

func invoicePhotoPost(t *testing.T, h func(w http.ResponseWriter, r *http.Request), acct domain.Account, valid bool) *httptest.ResponseRecorder {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	f, err := m.CreateFormFile("image", "invoice.png")
	if err != nil {
		t.Fatal(err)
	}
	if valid {
		if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 4, 4))); err != nil {
			t.Fatal(err)
		}
	} else {
		_, _ = f.Write([]byte("not a picture"))
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", InvoicePhotoPath, &b)
	req.Header.Set("Content-Type", m.FormDataContentType())
	w := httptest.NewRecorder()
	h(w, req.WithContext(WithAccount(req.Context(), acct)))
	return w
}

func decodePhotoReply(t *testing.T, w *httptest.ResponseRecorder) InvoicePhotoReply {
	t.Helper()
	var r InvoicePhotoReply
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("invoice photo answers must not be cached")
	}
	return r
}

func TestInvoicePhotoAccess(t *testing.T) {
	store := assistantAccount(7, domain.RoleOwner)
	store.StoreStaffID = 3
	for name, acct := range map[string]domain.Account{
		"signed out": {},
		"store":      store,
		"member":     assistantAccount(7, domain.RoleMember),
	} {
		w := invoicePhotoRequest(t, acct, true)
		if w.Code != 403 {
			t.Fatalf("%s: got %d", name, w.Code)
		}
		if r := decodePhotoReply(t, w); r.Draft != nil || r.Message == "" {
			t.Fatalf("%s: %+v", name, r)
		}
	}
}

func TestInvoicePhotoRejectsNonImages(t *testing.T) {
	w := invoicePhotoRequest(t, assistantAccount(7, domain.RoleOwner), false)
	if r := decodePhotoReply(t, w); w.Code != 400 || !r.Retake {
		t.Fatalf("got %d %+v", w.Code, r)
	}
}

func TestInvoicePhotoOutcomes(t *testing.T) {
	cost := int64(650)
	ok := assistant.InvoicePhotoDraft{Supplier: "Rivera", Lines: []assistant.InvoicePhotoLine{{Description: "Beans", Quantity: 12, UnitCost: &cost}}}
	for _, tc := range []struct {
		name         string
		draft        assistant.InvoicePhotoDraft
		err          error
		code         int
		retake, more bool
	}{
		{"read", ok, nil, 200, false, false},
		{"blurry", assistant.InvoicePhotoDraft{}, assistant.ErrUnreadable, 422, true, false},
		{"provider down", assistant.InvoicePhotoDraft{}, errors.New("503"), 502, true, true},
	} {
		var gotWS int
		h := InvoicePhotoHandler(func(_ context.Context, img domain.ProductImage) (assistant.InvoicePhotoDraft, error) {
			gotWS = img.WorkspaceID
			return tc.draft, tc.err
		})
		w := invoicePhotoPost(t, h, assistantAccount(9, domain.RoleAdmin), true)
		r := decodePhotoReply(t, w)
		if w.Code != tc.code || r.Retake != tc.retake || r.Retry != tc.more || r.Message == "" {
			t.Fatalf("%s: got %d %+v", tc.name, w.Code, r)
		}
		if gotWS != 9 {
			t.Fatalf("%s: photo tagged with workspace %d", tc.name, gotWS)
		}
		if (r.Draft != nil) != (tc.err == nil) {
			t.Fatalf("%s: draft %v", tc.name, r.Draft)
		}
	}
}
