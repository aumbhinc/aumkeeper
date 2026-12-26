package services

import (
	"context"
	"reflect"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func (f *fakeProductRepo) AddImage(ctx context.Context, img domain.ProductImage) (domain.ProductImage, error) {
	if _, err := f.Image(ctx, img.WorkspaceID, img.ProductID); err == nil {
		return domain.ProductImage{}, repository.ErrDuplicate
	}
	return f.SetImage(ctx, img)
}

func TestPhotoNameCodes(t *testing.T) {
	for name, want := range map[string][]string{
		"012345678905.jpg":      {"012345678905"},
		"012345678905-1.JPG":    {"012345678905-1", "012345678905"},
		"012345678905_2.png":    {"012345678905_2", "012345678905"},
		"012345678905 (2).jpeg": {"012345678905 (2)", "012345678905"},
		"012345678905(3).webp":  {"012345678905(3)", "012345678905"},
		"  COLA-12 .jpg":        {"COLA-12", "COLA"},
		"COLA-12-1 (2).jpg":     {"COLA-12-1 (2)", "COLA-12-1", "COLA-12", "COLA"},
		"AB-100.gif":            {"AB-100"},
		"IMG_1234.HEIC":         {"IMG_1234"},
		"folder/sub/SKU9.jpg":   {"SKU9"},
		`C:\pictures\SKU9.jpg`:  {"SKU9"},
		"no extension":          {"no extension"},
		"SKU.v2.final.jpg":      {"SKU.v2.final"},
		".jpg":                  nil,
		"   ":                   nil,
	} {
		if got := PhotoNameCodes(name); !reflect.DeepEqual(got, want) {
			t.Errorf("PhotoNameCodes(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestZeroForms(t *testing.T) {
	for code, want := range map[string][]string{
		"012345678905":    {"0012345678905", "12345678905"},
		"12345678905":     {"012345678905"},
		"123456789012":    {"0123456789012"},
		"12":              nil,
		"0012":            nil,
		"ABC1234567":      nil,
		"123456789012345": nil,
	} {
		if got := zeroForms(code); !reflect.DeepEqual(got, want) {
			t.Errorf("zeroForms(%q) = %q, want %q", code, got, want)
		}
	}
}
