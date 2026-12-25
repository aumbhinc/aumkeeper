package domain

import (
	"strings"
	"unicode"
)

// NameWords splits text into lower-case words of letters and digits.
func NameWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}
