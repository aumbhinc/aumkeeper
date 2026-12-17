package main

import (
	"github.com/jackc/pgx/v5/pgxpool"

	aumtools "aumkeeper/internal/aum"
)

// newAumRegistry registers every typed Aum tool the executor can run
// (#641): the sale draft tools, the read-only reorder_list (#648) and the
// read-only expense_review over the books (#973). One place, so the app and
// its tests use the same list. books nil leaves expense_review out.
func newAumRegistry(sales aumtools.SaleDrafter, products aumtools.ProductLister, books *pgxpool.Pool) (*aumtools.Registry, error) {
	tools := append(aumtools.SaleTools(sales), aumtools.StockTools(products)...)
	if books != nil {
		tools = append(tools, aumtools.ExpenseTools(books, nil)...)
	}
	return aumtools.NewRegistry(tools...)
}
