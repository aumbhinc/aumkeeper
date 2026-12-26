package handlers

import (
	"net/http"

	"aumkeeper/internal/domain"
)

// belowCostMsg explains a selling price under the product's cost. The
// save goes through only once the owner ticks the confirmation box.
const belowCostMsg = "This price is below what you pay for this product, so every sale loses money. Check the price, or tick the box to save it anyway."

// keptPrice is what the business keeps of a price it sets: all of it, or the
// price less the tax inside it when prices include tax (#1339). Margins and
// the below-cost check use it; the price shown stays the price. tax is the
// product's own (#1536), nil for the standard rate.
func keptPrice(r *http.Request, price float64, tax *domain.LineTax) float64 {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return acct.Workspace.SaleTax.At(tax).Net(price)
	}
	return price
}

// belowCost reports whether price sells below a known cost. A cost of 0
// means no cost is recorded, so nothing is flagged.
func belowCost(price, cost float64) bool {
	return domain.Cents(cost) > 0 && domain.Cents(price) < domain.Cents(cost)
}
