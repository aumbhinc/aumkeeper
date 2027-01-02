package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// LearnInput is what a person says about a barcode that no product has yet,
// while counting the shelf.
type LearnInput struct {
	Code string
	// ProductID is the product it belongs to, or 0 to add one with Name,
	// Category and Price.
	ProductID      int
	Name, Category string
	Price          float64 // 0 when not known: then the product is not for sale
	// Units is how many of the product one scan is: 1 for the item itself,
	// more for a carton, box or pack called PackName.
	Units    int
	PackName string
}

// LearnCode gives a barcode a meaning, so the next scan of it counts. What
// has no price yet can be counted but never sold: a new product stays a
// draft, and a new pack size is off sale. Prices, packs and codes that are
// already there are never changed. When the code has a meaning by now (the
// same form sent twice, or another phone was first) that is the answer, and
// nothing is saved. ProductErrors for bad fields.
func (s *ProductService) LearnCode(ctx context.Context, workspaceID int, in LearnInput, by domain.User) (repository.CodeOwner, error) {
	in.Code = strings.TrimSpace(in.Code)
	in.Name = strings.Join(strings.Fields(in.Name), " ")
	in.PackName = strings.Join(strings.Fields(in.PackName), " ")
	if in.Code == "" || len(in.Code) > 64 || strings.Contains(in.Code, ",") || strings.ContainsFunc(in.Code, unicode.IsSpace) {
		return repository.CodeOwner{}, ProductErrors{"code": "That is not a barcode. Scan it again."}
	}
	if o, found, err := s.ScanCode(ctx, workspaceID, in.Code); err != nil || found {
		return o, err
	}
	pack := in.Units != 1
	switch {
	case pack && (in.Units < 2 || in.Units > 100000):
		return repository.CodeOwner{}, ProductErrors{"units": "Enter how many are in it: 2 or more."}
	case utf8.RuneCountInString(in.PackName) > 60:
		return repository.CodeOwner{}, ProductErrors{"packName": "Keep the pack name under 60 characters."}
	case in.ProductID == 0 && in.Name == "":
		return repository.CodeOwner{}, ProductErrors{"name": "Enter the product's name, or choose one you have."}
	}
	if in.PackName == "" {
		in.PackName = fmt.Sprintf("Pack of %d", in.Units)
	}

	var p domain.Product
	var err error
	if in.ProductID != 0 {
		p, err = s.GetProduct(ctx, workspaceID, in.ProductID)
	} else {
		p = domain.Product{WorkspaceID: workspaceID, Name: in.Name, Category: in.Category, Price: in.Price, Status: domain.ProductStatusDraft}
		if math.Round(in.Price*100) > 0 {
			p.Status = domain.ProductStatusActive
		}
		if !pack {
			p.Barcodes = []string{in.Code}
		}
		// Two taps at once add one product.
		sum := sha256.Sum256([]byte("learn\n" + in.Code + "\n" + strings.ToLower(in.Name)))
		p.RequestKey = hex.EncodeToString(sum[:16])
		p, err = s.CreateProductAs(ctx, p, by)
	}
	if err != nil {
		return s.learnedMeanwhile(ctx, workspaceID, in.Code, err)
	}
	switch {
	case pack:
		err = s.learnPack(ctx, workspaceID, p, in, by)
	case in.ProductID != 0:
		if len(p.Barcodes) >= MaxBarcodes {
			return repository.CodeOwner{}, ProductErrors{"code": fmt.Sprintf("%s already has %d barcodes.", p.Name, MaxBarcodes)}
		}
		p.Barcodes = append(slices.Clone(p.Barcodes), in.Code)
		_, err = s.repo.Update(ctx, p, p.UpdatedAt, by, []string{"Added barcode " + in.Code + " while counting"})
	}
	if err != nil {
		return s.learnedMeanwhile(ctx, workspaceID, in.Code, err)
	}
	o, found, err := s.ScanCode(ctx, workspaceID, in.Code)
	if err == nil && !found {
		err = fmt.Errorf("barcode %s was not saved", in.Code)
	}
	return o, err
}

// learnPack gives the code to the product's pack of that many units, adding
// the pack when there is none.
func (s *ProductService) learnPack(ctx context.Context, workspaceID int, p domain.Product, in LearnInput, by domain.User) error {
	pk := domain.Pack{Name: in.PackName, Units: in.Units}
	summary := fmt.Sprintf("Added %s (%d %s) while counting. Not for sale until it has a price.", in.PackName, in.Units, p.Unit)
	for _, have := range p.Packs {
		if have.Units == in.Units {
			pk, summary = have, fmt.Sprintf("Added barcode %s to %s while counting", in.Code, have.Name)
		}
	}
	if len(pk.Barcodes) >= MaxBarcodes {
		return ProductErrors{"code": fmt.Sprintf("%s already has %d barcodes.", pk.Name, MaxBarcodes)}
	}
	pk.Barcodes = append(slices.Clone(pk.Barcodes), in.Code)
	_, err := s.repo.SavePack(ctx, workspaceID, p.ID, pk, by, summary)
	return err
}

// learnedMeanwhile answers err, unless someone else gave the code a meaning
// at the same moment: then that is the answer.
func (s *ProductService) learnedMeanwhile(ctx context.Context, workspaceID int, code string, err error) (repository.CodeOwner, error) {
	if !errors.Is(err, repository.ErrDuplicate) && !errors.Is(err, ErrInvalidInput) {
		if errors.Is(err, repository.ErrEditConflict) {
			return repository.CodeOwner{}, ErrEditConflict
		}
		return repository.CodeOwner{}, err
	}
	if o, found, lookErr := s.ScanCode(ctx, workspaceID, code); lookErr == nil && found {
		return o, nil
	}
	return repository.CodeOwner{}, err
}
