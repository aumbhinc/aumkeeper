package services

import (
	"context"
	"errors"
	"path"
	"regexp"
	"strings"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Many product pictures at once (#1652): each file is matched to a product
// by the barcode or SKU in its name.

// ErrPictureExists means the product already has a picture and it was not
// to be replaced.
var ErrPictureExists = errors.New("product already has a picture")

// copyEnding is what phones and computers add to tell copies of one name
// apart: "-1", "_2" or " (2)".
var copyEnding = regexp.MustCompile(`(\s*\(\d{1,3}\)|[-_]\d{1,2})$`)

// PhotoNameCodes are the codes a picture's file name may stand for, the
// most exact first: the name without its extension, then without each
// ending such as "-1" or " (2)". A SKU may itself end in "-1", so the whole
// name is tried before any ending is dropped.
func PhotoNameCodes(filename string) []string {
	name := filename[strings.LastIndexAny(filename, `/\`)+1:]
	name = strings.TrimSpace(strings.TrimSuffix(name, path.Ext(name)))
	var out []string
	for name != "" {
		out = append(out, name)
		shorter := strings.TrimSpace(copyEnding.ReplaceAllString(name, ""))
		if shorter == name {
			break
		}
		name = shorter
	}
	return out
}

// zeroForms are the other ways a numeric barcode may be written: a UPC-A
// and its EAN-13 differ by one leading zero, and spreadsheets drop it.
// Short numbers are left alone, so SKU "12" never means "012".
func zeroForms(code string) []string {
	if len(code) < 7 || len(code) > 14 || strings.Trim(code, "0123456789") != "" {
		return nil
	}
	out := []string{"0" + code}
	if code[0] == '0' {
		out = append(out, code[1:])
	}
	return out
}

// matchPhotoName is the product a file name stands for, or 0. When the two
// leading-zero forms belong to different products nothing is guessed.
func (s *ProductService) matchPhotoName(ctx context.Context, workspaceID int, filename string) (int, error) {
	for _, code := range PhotoNameCodes(filename) {
		o, ok, err := s.LookupCode(ctx, workspaceID, code)
		if err != nil {
			return 0, err
		}
		if ok {
			return o.ProductID, nil
		}
		id := 0
		for _, form := range zeroForms(code) {
			o, ok, err := s.LookupCode(ctx, workspaceID, form)
			if err != nil {
				return 0, err
			}
			if !ok {
				continue
			}
			if id != 0 && id != o.ProductID {
				return 0, nil
			}
			id = o.ProductID
		}
		if id != 0 {
			return id, nil
		}
	}
	return 0, nil
}

// PhotoMatches says, for each file name, which of the workspace's products
// it stands for. The result is in the order of names; a zero ID means none.
func (s *ProductService) PhotoMatches(ctx context.Context, workspaceID int, names []string) ([]domain.Product, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	out := make([]domain.Product, len(names))
	var ids []int
	seen := map[int]bool{}
	for i, name := range names {
		// Postgres refuses text it can't store; nothing could match it.
		if strings.ContainsRune(name, 0) {
			continue
		}
		id, err := s.matchPhotoName(ctx, workspaceID, strings.ToValidUTF8(name, "\uFFFD"))
		if err != nil {
			return nil, err
		}
		out[i].ID = id
		if id != 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	products, _, err := s.SearchProducts(ctx, workspaceID, repository.ProductQuery{IDs: ids})
	if err != nil {
		return nil, err
	}
	byID := map[int]domain.Product{}
	for _, p := range products {
		byID[p.ID] = p
	}
	for i := range out {
		out[i] = byID[out[i].ID]
	}
	return out, nil
}

// AddProductImage is SetProductImage for a product that has no picture yet:
// with one already, it returns ErrPictureExists and changes nothing.
func (s *ProductService) AddProductImage(ctx context.Context, workspaceID, productID int, data []byte) (domain.ProductImage, error) {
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
	saved, err := s.repo.AddImage(ctx, img)
	switch {
	case errors.Is(err, repository.ErrDuplicate):
		return domain.ProductImage{}, ErrPictureExists
	case errors.Is(err, repository.ErrNotFound):
		return domain.ProductImage{}, ErrProductNotFound
	}
	return saved, err
}
