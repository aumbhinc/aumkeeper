package main

import (
	aumtools "aumkeeper/internal/aum"
	aummemory "aumkeeper/internal/aum/memory"
)

// newAumRegistry registers every typed Aum tool the executor can run
// (#641): the sale draft tools, the read-only reorder_list (#648) and,
// when a memory store is given, business memory (#642): recall what the
// business confirmed and propose something to remember. One place, so the
// app and its tests use the same list.
func newAumRegistry(sales aumtools.SaleDrafter, products aumtools.ProductLister, mem *aummemory.Store) (*aumtools.Registry, error) {
	tools := append(aumtools.SaleTools(sales), aumtools.StockTools(products)...)
	if mem != nil {
		tools = append(tools, aumtools.ContextTools{Memory: mem}.Tools()...)
	}
	return aumtools.NewRegistry(tools...)
}
