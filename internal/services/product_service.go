package services

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

type ProductService struct {
	repo repository.ProductRepository
}

func NewProductService(repo repository.ProductRepository) *ProductService {
	return &ProductService{repo: repo}
}

// CreateProduct validates, normalises and stores a new product.
// Validation problems are returned as *FieldError, which also matches
// errors.Is(err, ErrInvalidInput).
func (s *ProductService) CreateProduct(ctx context.Context, p domain.Product) (domain.Product, error) {
	if p.WorkspaceID <= 0 {
		return domain.Product{}, ErrNoWorkspace
	}

	// ==============================
	// 1. NORMALISE
	// ==============================

	p.Name = strings.TrimSpace(p.Name)
	p.Description = strings.TrimSpace(p.Description)
	p.Category = strings.TrimSpace(p.Category)
	p.Unit = strings.TrimSpace(p.Unit)
	p.SKU = strings.ToUpper(strings.TrimSpace(p.SKU))
	p.Status = strings.ToLower(strings.TrimSpace(p.Status))

	// ==============================
	// 2. VALIDATE
	// ==============================

	if err := validateProduct(p); err != nil {
		return domain.Product{}, err
	}

	// ==============================
	// 3. DEFAULTS
	// ==============================

	generated := p.SKU == ""
	if p.Unit == "" {
		p.Unit = "each"
	}
	switch p.Status {
	case "":
		p.Status = domain.ProductStatusActive
	case domain.ProductStatusActive, domain.ProductStatusInactive:
	default:
		return domain.Product{}, &FieldError{"status", fmt.Sprintf("Unknown status %q.", p.Status)}
	}

	// Store money rounded to cents, matching NUMERIC(12,2).
	p.Price = math.Round(p.Price*100) / 100
	p.Cost = math.Round(p.Cost*100) / 100

	// ==============================
	// 4. PERSIST
	// ==============================

	if !generated {
		created, err := s.repo.Create(ctx, p)
		if errors.Is(err, repository.ErrDuplicate) {
			return domain.Product{}, &FieldError{"sku", fmt.Sprintf("A product with SKU %s already exists.", p.SKU)}
		}
		return created, err
	}

	// A generated SKU can, very rarely, match one already in the
	// workspace: the unique index catches it and we try a fresh one.
	for attempt := 0; ; attempt++ {
		sku, err := generateSKU()
		if err != nil {
			return domain.Product{}, err
		}
		p.SKU = sku
		created, err := s.repo.Create(ctx, p)
		if errors.Is(err, repository.ErrDuplicate) && attempt < skuAttempts-1 {
			continue
		}
		if errors.Is(err, repository.ErrDuplicate) {
			return domain.Product{}, fmt.Errorf("generate unique SKU: %w", err)
		}
		return created, err
	}
}

// ListProducts returns a workspace's product catalog ordered by name.
func (s *ProductService) ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error) {
	if workspaceID <= 0 {
		return nil, ErrNoWorkspace
	}
	return s.repo.List(ctx, workspaceID)
}

// NUMERIC(12,2) holds at most 10 digits before the decimal point.
const maxAmount = 9_999_999_999.99

func invalidAmount(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > maxAmount
}

// Product text limits. The form uses the same values as maxlength.
const (
	MaxProductNameLen        = 200
	MaxProductSKULen         = 64
	MaxProductCategoryLen    = 100
	MaxProductUnitLen        = 20
	MaxProductDescriptionLen = 2000
)

// validateProduct checks a normalised product. Problems are returned as
// *FieldError so the form can show them next to the field.
func validateProduct(p domain.Product) error {
	if p.Name == "" {
		return &FieldError{"name", "Enter a product name."}
	}
	for _, c := range []struct {
		field, value, label string
		max                 int
	}{
		{"name", p.Name, "Product name", MaxProductNameLen},
		{"sku", p.SKU, "SKU", MaxProductSKULen},
		{"category", p.Category, "Category", MaxProductCategoryLen},
		{"unit", p.Unit, "Unit", MaxProductUnitLen},
		{"description", p.Description, "Description", MaxProductDescriptionLen},
	} {
		if utf8.RuneCountInString(c.value) > c.max {
			return &FieldError{c.field, fmt.Sprintf("%s must be %d characters or fewer.", c.label, c.max)}
		}
	}
	if strings.ContainsAny(p.SKU, " \t") {
		return &FieldError{"sku", "SKU must not contain spaces."}
	}
	if invalidAmount(p.Price) {
		return &FieldError{"price", "Price must be zero or more."}
	}
	if invalidAmount(p.Cost) {
		return &FieldError{"cost", "Cost must be zero or more."}
	}
	if p.StockQuantity < 0 {
		return &FieldError{"stockQuantity", "Stock must be zero or more."}
	}
	if p.ReorderLevel < 0 {
		return &FieldError{"reorderLevel", "Reorder level must be zero or more."}
	}
	return nil
}

// skuAttempts is how many generated SKUs CreateProduct tries before
// giving up on a run of collisions.
const skuAttempts = 5

// skuAlphabet leaves out 0/O and 1/I/L so a SKU can be read aloud or
// copied from a label without mistakes.
const skuAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

// generateSKU returns a short random code such as "SKU-7KQ2MX".
// 31^6 is about 887 million codes per workspace.
func generateSKU() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate SKU: %w", err)
	}
	for i := range b {
		b[i] = skuAlphabet[int(b[i])%len(skuAlphabet)]
	}
	return "SKU-" + string(b), nil
}
