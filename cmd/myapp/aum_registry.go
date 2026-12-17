package main

import (
	aumtools "aumkeeper/internal/aum"
)

// newAumRegistry registers every typed Aum tool the executor can run
// (#641): the sale draft tools, the read-only reorder_list (#648) and any
// extra tools, such as the command and photo tools (#961). One place, so
// the app and its tests use the same list.
func newAumRegistry(sales aumtools.SaleDrafter, products aumtools.ProductLister, extra ...aumtools.Tool) (*aumtools.Registry, error) {
	tools := append(aumtools.SaleTools(sales), aumtools.StockTools(products)...)
	tools = append(tools, extra...)
	return aumtools.NewRegistry(tools...)
}
