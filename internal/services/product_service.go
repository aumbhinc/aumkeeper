package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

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
// Validation errors wrap ErrInvalidInput.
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

	if p.Name == "" {
		return domain.Product{}, fmt.Errorf("%w: product name required", ErrInvalidInput)
	}
	if strings.ContainsAny(p.SKU, " \t") {
		return domain.Product{}, fmt.Errorf("%w: SKU must not contain spaces", ErrInvalidInput)
	}
	if invalidAmount(p.Price) {
		return domain.Product{}, fmt.Errorf("%w: price must be zero or more", ErrInvalidInput)
	}
	if invalidAmount(p.Cost) {
		return domain.Product{}, fmt.Errorf("%w: cost must be zero or more", ErrInvalidInput)
	}
	if p.StockQuantity < 0 {
		return domain.Product{}, fmt.Errorf("%w: stock quantity must be zero or more", ErrInvalidInput)
	}
	if p.ReorderLevel < 0 {
		return domain.Product{}, fmt.Errorf("%w: reorder level must be zero or more", ErrInvalidInput)
	}

	// ==============================
	// 3. DEFAULTS
	// ==============================

	if p.SKU == "" {
		p.SKU = generateSKU()
	}
	if p.Unit == "" {
		p.Unit = "each"
	}
	switch p.Status {
	case "":
		p.Status = domain.ProductStatusActive
	case domain.ProductStatusActive, domain.ProductStatusInactive:
	default:
		return domain.Product{}, fmt.Errorf("%w: unknown status %q", ErrInvalidInput, p.Status)
	}

	// Store money rounded to cents, matching NUMERIC(12,2).
	p.Price = math.Round(p.Price*100) / 100
	p.Cost = math.Round(p.Cost*100) / 100

	// ==============================
	// 4. PERSIST
	// ==============================

	created, err := s.repo.Create(ctx, p)
	if errors.Is(err, repository.ErrDuplicate) {
		return domain.Product{}, fmt.Errorf("%w: a product with SKU %s already exists", ErrInvalidInput, p.SKU)
	}
	return created, err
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

// Simple generator, same approach as generateEmployeeCode.
func generateSKU() string {
	return fmt.Sprintf("SKU-%d", time.Now().UnixNano())
}
