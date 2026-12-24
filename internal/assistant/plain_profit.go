package assistant

import (
	"regexp"
	"strings"
)

// plainProfit matches a whole command that can only mean one thing: the
// gross profit of one named period, such as the suggestion "What was my
// gross profit today?". Anything more or less, such as "net profit", a
// second request or no period, goes to the model.
var plainProfit = regexp.MustCompile(`^(?:(?:what was|what is|what's|show|show me) )?(?:(?:my|our|the) )?gross profit (?:for )?(today|yesterday|this week|this month|last month)$`)

// plainProfitQuestion returns the period (one of periods) that text asks
// the gross profit of.
func plainProfitQuestion(text string) (string, bool) {
	s := strings.ReplaceAll(normalize(text), "’", "'")
	s = strings.TrimSpace(strings.TrimRight(s, "?."))
	m := plainProfit.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	return strings.ReplaceAll(m[1], " ", "_"), true
}
