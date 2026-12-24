package render

// FoodCostsView is the owner's Food cost & accounting page (#1540).
type FoodCostsView struct {
	Notice, Error string
	IsOwner       bool // only the owner chooses the method
	Period        string

	Any                                 bool // there is food this month
	Sales, Estimate, Bought, Posted     float64
	EstimatedProfit                     float64
	NoEstimate                          int
	BooksGap                            string
	Preview                             []FoodPreview
	PreviewExample                      bool // made-up figures: nothing recorded yet
	PreviewSales, PreviewEst, PreviewIn float64

	Method, CostCode, PayCode, Accountant string
	Current                               string // what is in force, in words
	PostsWhen                             string // which dates go into the books
	CostAccounts, PayAccounts             []FoodAccountOption
	History                               []FoodMethodRow

	Dishes     []DishRow
	MoreDishes bool
}

// FoodPreview is what the month's books would show under one method.
type FoodPreview struct {
	Method  string
	Cost    float64
	Left    float64
	Unknown bool
}

type FoodAccountOption struct{ Code, Name string }

type FoodMethodRow struct{ When, From, What, By string }

// DishRow is one dish's estimate.
type DishRow struct {
	ID        int
	Name      string
	Price     float64
	Cost      string // for the field; "" when none
	Was       int64
	Left      float64 // price less estimate
	HasCost   bool
	OverPrice bool
}
