package main

import (
	aumtools "aumkeeper/internal/aum"
)

// newAumRegistry registers every typed Aum tool the executor can run
// (#641): the sale draft tools and the read-only reorder_list (#648). One
// place, so the app and its tests use the same list.
func newAumRegistry(sales aumtools.SaleDrafter, products aumtools.ProductLister) (*aumtools.Registry, error) {
	tools := append(aumtools.SaleTools(sales), aumtools.StockTools(products)...)
	return aumtools.NewRegistry(tools...)
}
