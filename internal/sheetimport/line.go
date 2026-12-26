package sheetimport

import (
	"strings"
	"unicode"
)

// SplitLine splits one line of typed or CSV text into its values, by the
// rule Read uses for quotation marks: a value that starts with one has to
// end with one, on the same line. ok is false when one doesn't.
func SplitLine(line string, comma byte) (values []string, ok bool) {
	for {
		// A no-break space before a quotation mark doesn't hide it.
		line = strings.TrimLeftFunc(line, func(r rune) bool { return r != rune(comma) && unicode.IsSpace(r) })
		value, n, ok := csvValue(line, comma)
		if !ok {
			return nil, false
		}
		values = append(values, value)
		if n >= len(line) {
			return values, true
		}
		line = line[n+1:]
	}
}
