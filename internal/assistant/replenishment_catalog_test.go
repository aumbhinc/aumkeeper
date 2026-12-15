package assistant

import (
	"context"
	"testing"

	"aumkeeper/internal/domain"
)

type replCatalogStub struct{ products []domain.Product }

func (c replCatalogStub) ListProducts(context.Context, int) ([]domain.Product, error) {
	return c.products, nil
}

type replPurchasingZero struct{}

func (replPurchasingZero) PurchasingState(context.Context, int, int) (int64, int64, int64, error) {
	return 0, 0, 0, nil
}

func replReader(cost float64) CatalogReplenishmentReader {
	return CatalogReplenishmentReader{
		Catalog: replCatalogStub{products: []domain.Product{{
			ID: 1, WorkspaceID: 1, Cost: cost,
			StockQuantity: 2, ReorderLevel: 10, Status: domain.ProductStatusActive,
		}}},
		Purchasing: replPurchasingZero{},
	}
}

func TestCatalogReplenishmentCostRounding(t *testing.T) {
	for _, tc := range []struct {
		cost  float64
		cents int64
	}{
		{0.07, 7},
		{1.10, 110},
		{0.29, 29},
		{19.99, 1999},
		{2.00, 200},
	} {
		in, err := replReader(tc.cost).ReadReplenishment(context.Background(), 1, 1)
		if err != nil {
			t.Fatalf("cost %v: %v", tc.cost, err)
		}
		if in.UnitCostCents != tc.cents {
			t.Fatalf("cost %v: got %d cents; want %d", tc.cost, in.UnitCostCents, tc.cents)
		}
	}
}

func TestCatalogReplenishmentZeroCostNotEligible(t *testing.T) {
	if _, err := replReader(0).ReadReplenishment(context.Background(), 1, 1); err == nil {
		t.Fatal("expected zero-cost product to be rejected")
	}
}
