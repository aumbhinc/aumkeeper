package handlers

// bestDay reports whether today (amounts[todayIdx]) has the highest net
// sales of the period, above zero and with at least one other day of sales
// to beat. It drives the sunflower "Best day this week" badge, a win in the
// sense of docs/color.md.
func bestDay(amounts []float64, todayIdx int) bool {
	if todayIdx < 0 || todayIdx >= len(amounts) || amounts[todayIdx] <= 0 {
		return false
	}
	others := false
	for i, a := range amounts {
		if i == todayIdx {
			continue
		}
		if a > amounts[todayIdx] {
			return false
		}
		others = others || a > 0
	}
	return others
}
