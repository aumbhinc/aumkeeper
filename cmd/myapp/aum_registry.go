package main

import (
	"github.com/jackc/pgx/v5/pgxpool"

	aumtools "aumkeeper/internal/aum"
	aummemory "aumkeeper/internal/aum/memory"
)

// newAumRegistry registers every typed Aum tool the executor can run
// (#641): the sale draft tools, the read-only reorder_list (#648), the
// read-only expense_review over the books (#973) and, when a memory store is
// given, business memory (#642): recall what the business confirmed and
// propose something to remember. One place, so the app and its tests use the
// same list. books nil leaves expense_review out; mem nil leaves memory out.
func newAumRegistry(sales aumtools.SaleDrafter, products aumtools.ProductLister, books *pgxpool.Pool, mem *aummemory.Store) (*aumtools.Registry, error) {
	tools := append(aumtools.SaleTools(sales), aumtools.StockTools(products)...)
	if books != nil {
		tools = append(tools, aumtools.ExpenseTools(books, nil)...)
	}
	if mem != nil {
		tools = append(tools, aumtools.ContextTools{Memory: mem}.Tools()...)
	}
	return aumtools.NewRegistry(tools...)
}
