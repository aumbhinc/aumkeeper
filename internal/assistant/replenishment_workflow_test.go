package assistant

import (
	"context"
	"errors"
	"testing"
)

type replenishmentReaderFunc func(context.Context, int, int) (ReplenishmentInput, error)

func (f replenishmentReaderFunc) ReadReplenishment(ctx context.Context, workspaceID, productID int) (ReplenishmentInput, error) {
	return f(ctx, workspaceID, productID)
}

func TestPlanReplenishment(t *testing.T) {
	calls := 0
	reader := replenishmentReaderFunc(func(_ context.Context, workspaceID, productID int) (ReplenishmentInput, error) {
		calls++
		if workspaceID != 7 || productID != 3 {
			return ReplenishmentInput{}, errors.New("not found")
		}
		return ReplenishmentInput{OnHand: 2, Target: 10, UnitCostCents: 100, BudgetCents: 500}, nil
	})
	ctx := context.Background()
	if _, err := PlanReplenishment(ctx, Actor{WorkspaceID: 7, UserID: 1, Role: "member"}, reader, 3); err == nil || calls != 0 {
		t.Fatal("unauthorized read")
	}
	owner := Actor{WorkspaceID: 7, UserID: 1, Role: "owner"}
	got, err := PlanReplenishment(ctx, owner, reader, 3)
	if err != nil || got.Quantity != 5 || got.CostCents != 500 {
		t.Fatalf("unexpected recommendation: %+v, %v", got, err)
	}
	owner.WorkspaceID = 8
	if _, err := PlanReplenishment(ctx, owner, reader, 3); err == nil {
		t.Fatal("expected reader to deny missing tenant product")
	}
}
