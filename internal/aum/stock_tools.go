package aum

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// ProductLister is the part of services.ProductService the stock tools
// use. It only reads: there is no AdjustStock, and no way to place or
// receive an order here.
type ProductLister interface {
	ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error)
}

// ToolReorderList is the read-only list of products to restock (#648).
const ToolReorderList = "reorder_list"

// Limits on how many products reorder_list returns in one answer.
const (
	defaultReorderRows = 50
	maxReorderRows     = 200
)

// maxCostCents keeps a unit cost in cents well inside an int64.
const maxCostCents = 1e15

// ReorderListInput is reorder_list's input. Limit 0 means the default.
type ReorderListInput struct {
	Limit int `json:"limit"`
}

// ReorderLine is one product that is out of stock or at its reorder level.
type ReorderLine struct {
	ProductID    int    `json:"product_id"`
	SKU          string `json:"sku"`
	Name         string `json:"name"`
	Unit         string `json:"unit"`
	OnHand       int    `json:"on_hand"`
	ReorderLevel int    `json:"reorder_level"`
	OutOfStock   bool   `json:"out_of_stock"`
	// BelowLevelBy is how many units stock is under the reorder level; 0
	// when it is exactly at the level or no level is set.
	BelowLevelBy int `json:"below_level_by"`
	// UnitCostCents is the purchase cost of one unit. It is left out for
	// people who may not see costs, and when no cost is recorded.
	UnitCostCents *int64 `json:"unit_cost_cents,omitempty"`
}

// ReorderListOutput is what reorder_list returns.
type ReorderListOutput struct {
	Currency string        `json:"currency"` // of every cost here
	Products []ReorderLine `json:"products"`
	// Total counts every product to restock, including any left out by
	// the limit.
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
	// NoReorderLevel counts active products with no reorder level set, so
	// an empty list is not read as "everything is fine".
	NoReorderLevel int `json:"no_reorder_level"`
	// NotCounted counts active products left out because nobody has counted
	// them yet, so their stock is unknown rather than 0.
	NotCounted int    `json:"not_counted"`
	Message    string `json:"message"`
}

// StockTools returns reorder_list over products.
//
// reorder_list reads the actor's own catalog and lists the active
// products that are out of stock or at or below their reorder level: the
// same rule as the Products page's low-stock count. It suggests no
// quantity, places no order and changes no stock or money; running it
// again is harmless. Costs are included for owners and admins only, as on
// the product pages. Specialists cannot be granted it: nobody outside the
// business reads its stock or costs through this tool.
func StockTools(products ProductLister) []Tool {
	return []Tool{{
		Name: ToolReorderList, Tier: TierRead, Rerunnable: true, Input: ReorderListInput{},
		Authorize: func(_ context.Context, a Actor) error {
			if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin || a.Role == domain.RoleMember {
				return nil
			}
			return ErrDenied
		},
		Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
			var in ReorderListInput
			if err := strict(input, &in); err != nil {
				return nil, err
			}
			if in.Limit < 0 || in.Limit > maxReorderRows {
				return nil, &Failure{Message: fmt.Sprintf("Ask for 1 to %d products.", maxReorderRows)}
			}
			if in.Limit == 0 {
				in.Limit = defaultReorderRows
			}
			// The role is checked again here: Authorize is skipped for a
			// specialist, and this tool has no specialist form.
			seesCost := a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin
			if !seesCost && a.Role != domain.RoleMember {
				return nil, ErrDenied
			}
			all, err := products.ListProducts(ctx, a.WorkspaceID)
			if err != nil {
				return nil, err
			}
			out := ReorderListOutput{Currency: currency.For(a.Business.Currency).Code, Products: []ReorderLine{}}
			active := 0
			for _, p := range all {
				if p.WorkspaceID != a.WorkspaceID || p.Status != domain.ProductStatusActive {
					continue
				}
				active++
				// A dish is cooked when it's ordered: it has nothing to reorder.
				if p.ReorderLevel <= 0 && !p.MadeToOrder {
					out.NoReorderLevel++
				}
				if p.NotCounted {
					out.NotCounted++
				}
				// The Products page's rule, shared (domain.OnReorderList).
				if !p.OnReorderList() {
					continue
				}
				line := ReorderLine{
					ProductID: p.ID, SKU: p.SKU, Name: p.Name, Unit: p.Unit,
					OnHand: p.StockQuantity, ReorderLevel: p.ReorderLevel, OutOfStock: p.OutOfStock(),
				}
				if p.ReorderLevel > p.StockQuantity {
					line.BelowLevelBy = p.ReorderLevel - p.StockQuantity
				}
				if seesCost {
					line.UnitCostCents = costCents(p.Cost)
				}
				out.Products = append(out.Products, line)
			}
			// Out of stock first, then furthest below the level. The
			// service lists by name, which the stable sort keeps for ties.
			sort.SliceStable(out.Products, func(i, j int) bool {
				x, y := out.Products[i], out.Products[j]
				if x.OutOfStock != y.OutOfStock {
					return x.OutOfStock
				}
				return x.BelowLevelBy > y.BelowLevelBy
			})
			out.Total = len(out.Products)
			if out.Total > in.Limit {
				out.Products, out.Truncated = out.Products[:in.Limit], true
			}
			NoteEvidence(ctx, reorderEvidence(out, active)...)
			switch {
			case out.Total == 0 && out.NoReorderLevel > 0:
				out.Message = "Nothing is out of stock or at its reorder level, but some active products have no reorder level set. Nothing was ordered or changed."
			case out.Total == 0:
				out.Message = "Nothing is out of stock or at its reorder level. Nothing was ordered or changed."
			default:
				out.Message = "These products are out of stock or at their reorder level. This is a list to check: nothing was ordered and no stock was changed."
			}
			if out.NotCounted > 0 {
				out.Message += fmt.Sprintf(" Active products not counted yet, so left out: %d. Count them on the Count stock page.", out.NotCounted)
			}
			return json.Marshal(out)
		},
	}}
}

// reorderEvidence is what reorder_list checked (#918): how many active
// products it read against their reorder level, what it found, and the
// products on the list.
func reorderEvidence(out ReorderListOutput, active int) []Evidence {
	found := Evidence{
		Check:    fmt.Sprintf("Stock of %d active products compared with their reorder levels", active),
		Observed: fmt.Sprintf("%d out of stock or at or below their reorder level", out.Total),
	}
	for _, l := range out.Products {
		found.Sources = append(found.Sources, Source("product", int64(l.ProductID)))
	}
	if len(found.Sources) > maxEvidenceSource {
		found.Sources = found.Sources[:maxEvidenceSource]
		found.Observed += fmt.Sprintf("; the first %d are listed as sources", maxEvidenceSource)
	}
	ev := []Evidence{found}
	if out.NoReorderLevel > 0 {
		ev = append(ev, Evidence{
			Check:    "Active products with no reorder level set",
			Observed: fmt.Sprintf("%d, which this check cannot judge", out.NoReorderLevel),
		})
	}
	if out.NotCounted > 0 {
		ev = append(ev, Evidence{
			Check:    "Active products not counted yet",
			Observed: fmt.Sprintf("%d, whose stock is unknown", out.NotCounted),
		})
	}
	return ev
}

// costCents is a recorded unit cost in cents, or nil when there is none.
func costCents(cost float64) *int64 {
	cents := math.Round(cost * 100)
	if math.IsNaN(cents) || cents <= 0 || cents > maxCostCents {
		return nil
	}
	c := int64(cents)
	return &c
}
