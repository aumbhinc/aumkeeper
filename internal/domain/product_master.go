package domain

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

type ProductMaster struct {
	Family, Variant, Manufacturer, PartNumber string
	Attributes                                map[string]string
}

func (m ProductMaster) AttributeText() string {
	lines := make([]string, 0, len(m.Attributes))
	for k, v := range m.Attributes {
		lines = append(lines, k+": "+v)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// ParseAttributes accepts a colon in a value, but only one value per key.
func ParseAttributes(raw string) (map[string]string, error) {
	values := map[string]string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		k, v, _ := strings.Cut(line, ":")
		k = strings.Join(strings.Fields(k), " ")
		v = strings.TrimSpace(v)
		if k == "" || v == "" || utf8.RuneCountInString(k) > 60 || utf8.RuneCountInString(v) > 250 || strings.ContainsAny(k+v, "\x00\r") {
			return nil, fmt.Errorf("Enter one attribute per line, such as Color: Blue. Use up to 60 characters per name and 250 per value.")
		}
		if seen[strings.ToLower(k)] {
			return nil, fmt.Errorf("Use each attribute name only once.")
		}
		if len(values) >= 40 {
			return nil, fmt.Errorf("Enter up to 40 attributes.")
		}
		seen[strings.ToLower(k)] = true
		values[k] = v
	}
	return values, nil
}
