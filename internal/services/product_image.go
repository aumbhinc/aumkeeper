package services

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/gif"  // register GIF for image.DecodeConfig
	_ "image/jpeg" // register JPEG
	_ "image/png"  // register PNG
	"net/http"

	_ "golang.org/x/image/webp" // register WebP

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Product image limits.
const (
	ProductThumbSide     = 480     // pixels: sharp at 2x in lists and cards
	MaxProductImageBytes = 5 << 20 // 5 MB
	MaxProductImageSide  = 8000    // pixels, width or height
)

var (
	// ErrImageNotFound means the product has no picture, or the product
	// is not in the workspace.
	ErrImageNotFound = errors.New("product image not found")
	// ErrProductNotFound means the product is not in the workspace.
	ErrProductNotFound = errors.New("product not found")
)

// ImageError is a problem with an uploaded picture, worded for the person
// who chose it.
type ImageError struct{ Msg string }

func (e *ImageError) Error() string { return e.Msg }

// allowedImageTypes maps a sniffed content type to the format name that
// image.DecodeConfig reports for it. SVG is not allowed: it can carry
// scripts.
var allowedImageTypes = map[string]string{
	"image/jpeg": "jpeg",
	"image/png":  "png",
	"image/gif":  "gif",
	"image/webp": "webp",
}

// CheckProductImage makes sure data is a JPEG, PNG, GIF or WebP picture
// within the size limits. The type comes from the file's contents, never
// from its name or what the browser claimed.
func CheckProductImage(data []byte) (domain.ProductImage, error) {
	if len(data) == 0 {
		return domain.ProductImage{}, &ImageError{"Choose a picture to upload."}
	}
	if len(data) > MaxProductImageBytes {
		return domain.ProductImage{}, &ImageError{"Pictures can be up to 5 MB. Choose a smaller one."}
	}
	contentType := http.DetectContentType(data)
	format, ok := allowedImageTypes[contentType]
	if !ok {
		return domain.ProductImage{}, &ImageError{"Choose a JPEG, PNG, GIF or WebP picture."}
	}
	cfg, got, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || got != format {
		return domain.ProductImage{}, &ImageError{"This picture could not be read. Try saving it again as a JPEG or PNG."}
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxProductImageSide || cfg.Height > MaxProductImageSide {
		return domain.ProductImage{}, &ImageError{"Pictures can be up to 8000 × 8000 pixels."}
	}
	if pictureMemory(data, cfg, got, ProductThumbSide) > maxPictureMemory {
		return domain.ProductImage{}, errPictureMemory
	}
	return domain.ProductImage{ContentType: contentType, Data: data, Width: cfg.Width, Height: cfg.Height}, nil
}

// SetProductImage checks data and stores it as the product's picture,
// replacing any earlier one.
func (s *ProductService) SetProductImage(ctx context.Context, workspaceID, productID int, data []byte) (domain.ProductImage, error) {
	if workspaceID <= 0 {
		return domain.ProductImage{}, ErrNoWorkspace
	}
	img, err := CheckProductImage(data)
	if err != nil {
		return domain.ProductImage{}, err
	}
	img.WorkspaceID, img.ProductID = workspaceID, productID
	if thumb, err := shrinkJPEG(img.Data, ProductThumbSide); err == nil {
		img.Thumb = thumb
	}
	saved, err := s.repo.SetImage(ctx, img)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ProductImage{}, ErrProductNotFound
	}
	return saved, err
}

// ProductImage returns a product's picture.
func (s *ProductService) ProductImage(ctx context.Context, workspaceID, productID int) (domain.ProductImage, error) {
	if workspaceID <= 0 || productID <= 0 {
		return domain.ProductImage{}, ErrImageNotFound
	}
	img, err := s.repo.Image(ctx, workspaceID, productID)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.ProductImage{}, ErrImageNotFound
	}
	return img, err
}

// RemoveProductImage deletes a product's picture.
func (s *ProductService) RemoveProductImage(ctx context.Context, workspaceID, productID int) error {
	if workspaceID <= 0 || productID <= 0 {
		return ErrImageNotFound
	}
	err := s.repo.DeleteImage(ctx, workspaceID, productID)
	if errors.Is(err, repository.ErrNotFound) {
		return ErrImageNotFound
	}
	return err
}

// ProductThumb returns a small JPEG of a product's picture, making and
// storing it the first time for pictures saved before thumbnails existed.
func (s *ProductService) ProductThumb(ctx context.Context, workspaceID, productID int) ([]byte, error) {
	if workspaceID <= 0 || productID <= 0 {
		return nil, ErrImageNotFound
	}
	thumb, savedAt, err := s.repo.Thumb(ctx, workspaceID, productID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, ErrImageNotFound
	}
	if err != nil || thumb != nil {
		return thumb, err
	}
	img, err := s.ProductImage(ctx, workspaceID, productID)
	if err != nil {
		return nil, err
	}
	thumb, err = shrinkJPEG(img.Data, ProductThumbSide)
	if err != nil {
		return nil, err
	}
	if err := s.repo.SetThumb(ctx, workspaceID, productID, savedAt, thumb); err != nil {
		return nil, err
	}
	return thumb, nil
}
