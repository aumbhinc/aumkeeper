package handlers

import "aumkeeper/internal/domain"

// belowCostMsg explains a selling price under the product's cost. The
// save goes through only once the owner ticks the confirmation box.
const belowCostMsg = "This price is below what you pay for this product, so every sale loses money. Check the price, or tick the box to save it anyway."

// belowCost reports whether price sells below a known cost. A cost of 0
// means no cost is recorded, so nothing is flagged.
func belowCost(price, cost float64) bool {
	return domain.Cents(cost) > 0 && domain.Cents(price) < domain.Cents(cost)
}
