package domain

import (
	"errors"
	"math/big"
)

type PriceChangeKind string

const (
	AddCents                PriceChangeKind = "amount"
	ChangeBasisPoints       PriceChangeKind = "percent"
	TargetMarginBasisPoints PriceChangeKind = "margin"
)

type PricePreview struct {
	OldCents, NewCents               int64
	MissingCost, BelowCost, OverHalf bool
}

// PreviewPrice works in the product's currency. A nil cost is unknown.
// Amounts and percentage changes are signed. 100 basis points is 1%.
// Percent changes round the final price half up. Margin targets round
// up to the first cent that meets the target. Callers enforce catalog limits.
func PreviewPrice(old int64, cost *int64, kind PriceChangeKind, value int64) (PricePreview, error) {
	p := PricePreview{OldCents: old, MissingCost: cost == nil}
	invalid := errors.New("invalid price change")
	if old < 0 || (cost != nil && *cost < 0) {
		return p, invalid
	}
	n := big.NewInt(old)
	switch kind {
	case AddCents:
		n.Add(n, big.NewInt(value))
	case ChangeBasisPoints:
		if value < -10000 {
			return p, invalid
		}
		factor := new(big.Int).Add(big.NewInt(10000), big.NewInt(value))
		n.Mul(n, factor).Add(n, big.NewInt(5000)).Quo(n, big.NewInt(10000))
	case TargetMarginBasisPoints:
		if cost == nil || *cost == 0 {
			return p, errors.New("a positive cost is required for a target margin")
		}
		if value < 0 || value >= 10000 {
			return p, invalid
		}
		divisor := 10000 - value
		n.Mul(big.NewInt(*cost), big.NewInt(10000)).Add(n, big.NewInt(divisor-1)).Quo(n, big.NewInt(divisor))
	default:
		return p, invalid
	}
	if !n.IsInt64() || n.Sign() < 0 {
		return p, invalid
	}
	p.NewCents = n.Int64()
	p.BelowCost = cost != nil && p.NewCents < *cost
	delta := p.NewCents - old
	p.OverHalf = delta > old/2 || delta < -(old/2)
	return p, nil
}
