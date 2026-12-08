package services

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"aumkeeper/internal/domain"
)

func encoded(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{200, 10, 10, 255})
	var buf bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "gif":
		err = gif.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A 1×1 lossless WebP.
var tinyWebP = []byte{
	0x52, 0x49, 0x46, 0x46, 0x1a, 0x00, 0x00, 0x00, 0x57, 0x45, 0x42, 0x50,
	0x56, 0x50, 0x38, 0x4c, 0x0d, 0x00, 0x00, 0x00, 0x2f, 0x00, 0x00, 0x00,
	0x10, 0x07, 0x10, 0x11, 0x11, 0x88, 0x88, 0xfe, 0x07, 0x00,
}

func TestCheckProductImage(t *testing.T) {
	for _, tc := range []struct {
		format, want string
	}{{"png", "image/png"}, {"jpeg", "image/jpeg"}, {"gif", "image/gif"}} {
		img, err := CheckProductImage(encoded(t, tc.format, 30, 20))
		if err != nil || img.ContentType != tc.want || img.Width != 30 || img.Height != 20 {
			t.Errorf("%s: got %+v %v", tc.format, img.ContentType, err)
		}
	}
	if img, err := CheckProductImage(tinyWebP); err != nil || img.ContentType != "image/webp" || img.Width != 1 {
		t.Errorf("webp: got %q %dx%d %v", img.ContentType, img.Width, img.Height, err)
	}

	bad := map[string][]byte{
		"empty":     nil,
		"text":      []byte("hello, not a picture"),
		"svg":       []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"html":      []byte("<html><script>alert(1)</script></html>"),
		"truncated": encoded(t, "png", 10, 10)[:20],
		"too big":   append(encoded(t, "png", 2, 2), make([]byte, MaxProductImageBytes)...),
		"too wide":  encoded(t, "png", MaxProductImageSide+1, 1),
	}
	for name, data := range bad {
		var ie *ImageError
		if _, err := CheckProductImage(data); !errors.As(err, &ie) {
			t.Errorf("%s: want ImageError, got %v", name, err)
		}
	}
}

func TestProductImageLifecycle(t *testing.T) {
	repo := &fakeProductRepo{created: []domain.Product{{ID: 1, WorkspaceID: 7}}}
	svc := NewProductService(repo)
	ctx := context.Background()

	if _, err := svc.SetProductImage(ctx, 7, 1, encoded(t, "png", 4, 4)); err != nil {
		t.Fatal(err)
	}
	if img, err := svc.ProductImage(ctx, 7, 1); err != nil || img.ContentType != "image/png" {
		t.Fatalf("get: %v", err)
	}
	// Another workspace can neither see nor set it.
	if _, err := svc.ProductImage(ctx, 8, 1); !errors.Is(err, ErrImageNotFound) {
		t.Errorf("other workspace get: %v", err)
	}
	if _, err := svc.SetProductImage(ctx, 8, 1, encoded(t, "png", 4, 4)); !errors.Is(err, ErrProductNotFound) {
		t.Errorf("other workspace set: %v", err)
	}
	if err := svc.RemoveProductImage(ctx, 7, 1); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveProductImage(ctx, 7, 1); !errors.Is(err, ErrImageNotFound) {
		t.Errorf("remove twice: %v", err)
	}
}

func TestProductThumb(t *testing.T) {
	repo := &fakeProductRepo{created: []domain.Product{{ID: 1, WorkspaceID: 7}, {ID: 2, WorkspaceID: 7}}}
	svc := NewProductService(repo)
	ctx := context.Background()

	if _, err := svc.SetProductImage(ctx, 7, 1, encoded(t, "png", 1600, 800)); err != nil {
		t.Fatal(err)
	}
	thumb, err := svc.ProductThumb(ctx, 7, 1)
	if err != nil {
		t.Fatal(err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil || format != "jpeg" || cfg.Width != ProductThumbSide || cfg.Height != ProductThumbSide/2 {
		t.Fatalf("thumb: %s %dx%d %v", format, cfg.Width, cfg.Height, err)
	}

	// A picture saved before thumbnails existed gets one on first use.
	repo.images[2] = domain.ProductImage{ProductID: 2, WorkspaceID: 7, ContentType: "image/png", Data: encoded(t, "png", 100, 100)}
	if thumb, err := svc.ProductThumb(ctx, 7, 2); err != nil || len(thumb) == 0 {
		t.Fatalf("legacy thumb: %v", err)
	}
	if repo.images[2].Thumb == nil {
		t.Error("legacy thumb should be stored")
	}
	if _, err := svc.ProductThumb(ctx, 8, 1); !errors.Is(err, ErrImageNotFound) {
		t.Errorf("other workspace: %v", err)
	}
}
