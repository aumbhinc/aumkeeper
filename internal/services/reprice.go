package services

import (
	"errors"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/repository"
)

// maxRepriceCents is the most one entered amount can be: what every price
// and wage column can hold.
const maxRepriceCents = 1_000_000_000 // 10,000,000.00

// RepriceAmount reads a new amount an owner typed for one RepriceItem kind.
// given is false for a blank box. A mark of another currency is refused.
func RepriceAmount(c currency.Currency, kind, typed string) (cents int64, given bool, err error) {
	if strings.TrimSpace(typed) == "" {
		return 0, false, nil
	}
	cents, err = c.Parse(typed)
	switch {
	case err != nil:
		return 0, false, err
	case cents < 0:
		return 0, false, errors.New("Enter an amount above 0.")
	case cents > maxRepriceCents:
		return 0, false, errors.New("Enter an amount up to " + c.Cents(maxRepriceCents) + ".")
	case cents == 0 && kind != repository.RepriceCost && kind != repository.RepriceWage:
		return 0, false, errors.New("Enter an amount above 0, or leave it blank.")
	}
	return cents, cents > 0, nil
}
