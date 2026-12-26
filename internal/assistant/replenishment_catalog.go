package assistant

import (
	"context"
	"errors"
	"math"

	"aumkeeper/internal/domain"
)

// PurchasingInputs supplies outstanding orders, reservations and approved
// budget. Missing records must return an error rather than assumed zeroes.
type PurchasingInputs interface {
	PurchasingState(ctx context.Context, workspaceID, productID int) (incoming, reserved, budgetCents int64, err error)
}

type CatalogReplenishmentReader struct {
	Catalog    Catalog
	Purchasing PurchasingInputs
}

func (r CatalogReplenishmentReader) ReadReplenishment(ctx context.Context, workspaceID, productID int) (ReplenishmentInput, error) {
	if workspaceID <= 0 || productID <= 0 || r.Catalog == nil || r.Purchasing == nil {
		return ReplenishmentInput{}, errors.New("assistant: replenishment data unavailable")
	}
	products, err := r.Catalog.ListProducts(ctx, workspaceID)
	if err != nil {
		return ReplenishmentInput{}, err
	}
	for _, p := range products {
		if p.ID != productID || p.WorkspaceID != workspaceID {
			continue
		}
		if p.NotCounted {
			return ReplenishmentInput{}, errors.New("assistant: product stock not counted yet")
		}
		cents := math.Round(p.Cost * 100)
		if p.Status != domain.ProductStatusActive || p.MadeToOrder || p.ReorderLevel <= 0 || math.IsNaN(cents) || cents <= 0 || cents >= float64(1<<63) {
			return ReplenishmentInput{}, errors.New("assistant: product not eligible for replenishment")
		}
		incoming, reserved, budget, err := r.Purchasing.PurchasingState(ctx, workspaceID, productID)
		if err != nil {
			return ReplenishmentInput{}, err
		}
		return ReplenishmentInput{
			OnHand: int64(p.StockQuantity), Incoming: incoming, Reserved: reserved,
			Target: int64(p.ReorderLevel), UnitCostCents: int64(cents), BudgetCents: budget,
		}, nil
	}
	return ReplenishmentInput{}, errors.New("assistant: product unavailable")
}
