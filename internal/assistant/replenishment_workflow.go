package assistant

import (
	"context"
	"errors"
)

// ReplenishmentReader must load reconciled stock and approved available
// budget for the specified workspace and product, never model-supplied costs.
type ReplenishmentReader interface {
	ReadReplenishment(ctx context.Context, workspaceID, productID int) (ReplenishmentInput, error)
}

type ReplenishmentRecommendation struct {
	ProductID int
	Quantity  int64
	CostCents int64
}

// PlanReplenishment is a read-only workflow. A separate approved purchase
// transaction must revalidate stock, price and budget before committing.
func PlanReplenishment(ctx context.Context, actor Actor, reader ReplenishmentReader, productID int) (ReplenishmentRecommendation, error) {
	if actor.WorkspaceID <= 0 || actor.UserID <= 0 || !actor.seesCost() || productID <= 0 || reader == nil {
		return ReplenishmentRecommendation{}, errors.New("assistant: replenishment denied")
	}
	if err := ctx.Err(); err != nil {
		return ReplenishmentRecommendation{}, err
	}
	in, err := reader.ReadReplenishment(ctx, actor.WorkspaceID, productID)
	if err != nil {
		return ReplenishmentRecommendation{}, err
	}
	q, cost, err := RecommendReplenishment(in)
	if err != nil {
		return ReplenishmentRecommendation{}, err
	}
	return ReplenishmentRecommendation{ProductID: productID, Quantity: q, CostCents: cost}, nil
}
