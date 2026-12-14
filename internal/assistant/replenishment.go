package assistant

import "errors"

// ReplenishmentInput uses reconciled quantities in the same stock unit.
// BudgetCents is the available approved purchasing budget, not cash balance.
type ReplenishmentInput struct {
	OnHand, Incoming, Reserved, Target int64
	UnitCostCents, BudgetCents         int64
}

// RecommendReplenishment returns an advisory quantity and estimated cost.
// It does not place orders, reserve funds or modify inventory.
func RecommendReplenishment(in ReplenishmentInput) (quantity, cost int64, err error) {
	const max = int64(1<<63 - 1)
	if in.OnHand < 0 || in.Incoming < 0 || in.Reserved < 0 || in.Target < 0 || in.UnitCostCents <= 0 || in.BudgetCents < 0 || in.OnHand > max-in.Incoming || in.Target > max-in.Reserved {
		return 0, 0, errors.New("assistant: invalid replenishment inputs")
	}
	need := in.Target + in.Reserved - (in.OnHand + in.Incoming)
	if need <= 0 {
		return 0, 0, nil
	}
	quantity = min(need, in.BudgetCents/in.UnitCostCents)
	return quantity, quantity * in.UnitCostCents, nil
}
