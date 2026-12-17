package handlers

import (
	"aumkeeper/internal/domain"
	"bytes"
	"context"
	"image"
	"image/png"
	"mime/multipart"
	"net/http/httptest"
	"testing"
)

func TestPhotoDraftAccessAndUpload(t *testing.T) {
	owner := assistantAccount(7, domain.RoleOwner)
	store := owner
	store.StoreStaffID = 1
	member := assistantAccount(7, domain.RoleMember)
	// Signed in with the workspace but no member role, as support access
	// or a specialist would be (#962).
	nonMember := assistantAccount(7, "")
	calls := 0
	h := ProductPhotoHandler(func(_ context.Context, img domain.ProductImage) (map[string]string, error) {
		calls++
		if img.ContentType != "image/png" {
			t.Fatal(img.ContentType)
		}
		return map[string]string{"name": "Tea"}, nil
	})
	for _, tc := range []struct {
		account domain.Account
		valid   bool
		want    int
	}{
		{domain.Account{}, true, 403}, {store, true, 403}, {nonMember, true, 403},
		{owner, false, 400}, {owner, true, 200}, {member, true, 200},
	} {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		f, err := m.CreateFormFile("image", "tea.png")
		if err != nil {
			t.Fatal(err)
		}
		if tc.valid {
			if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
				t.Fatal(err)
			}
		} else {
			_, _ = f.Write([]byte("invalid"))
		}
		if err := m.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/assistant/product-photo", &b)
		req.Header.Set("Content-Type", m.FormDataContentType())
		w := httptest.NewRecorder()
		h(w, req.WithContext(WithAccount(req.Context(), tc.account)))
		if w.Code != tc.want {
			t.Fatalf("got %d, want %d", w.Code, tc.want)
		}
	}
	if calls != 2 {
		t.Fatalf("model calls %d", calls)
	}
}
