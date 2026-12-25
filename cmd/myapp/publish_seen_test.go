package main

import (
	"regexp"
	"testing"
)

var seenField = regexp.MustCompile(`name="seen" value="([^"]*)"`)

// seenOn reads, from a publishing confirmation page, the fingerprint of the
// products it lists (#1639). A test sends it back with the form, as the
// owner's browser does.
func seenOn(t *testing.T, page string) string {
	t.Helper()
	m := seenField.FindStringSubmatch(page)
	if m == nil {
		t.Fatal("the confirmation page carries no fingerprint of the products it lists")
	}
	return m[1]
}
