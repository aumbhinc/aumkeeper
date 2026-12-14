package domain

import (
	"strings"
	"testing"
)

func TestProductSpecifications(t *testing.T) {
	attrs, err := ParseAttributes(" Size : Medium\r\nRatio: 2:1\n")
	if err != nil || (ProductMaster{Attributes: attrs}).AttributeText() != "Ratio: 2:1\nSize: Medium" {
		t.Fatalf("%v %v", attrs, err)
	}
	for _, raw := range []string{"Bad", "Size:", "Size: L\nsize: S", ": Missing", "Key: " + strings.Repeat("x", 251)} {
		if _, err := ParseAttributes(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
