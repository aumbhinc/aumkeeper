package domain

import "strings"

// WorkspaceSettings are a workspace's editable business details.
type WorkspaceSettings struct {
	WorkspaceID      int
	Name             string
	Industry         string
	TeamSize         string
	Street           string
	City             string
	State            string
	ZipCode          string
	PhoneNumber      string
	Email            string
	InvoiceTermsDays int
}

// ContactLines is the business's address and contact details, one item
// per printed line, skipping blanks: e.g. ["1 Main St", "Austin, Texas
// 78701", "555-0100", "hi@shop.co"].
func (s WorkspaceSettings) ContactLines() []string {
	var lines []string
	add := func(v string) {
		if v = strings.TrimSpace(v); v != "" {
			lines = append(lines, v)
		}
	}
	add(s.Street)
	place := strings.TrimSpace(s.City)
	if s.State != "" {
		if place != "" {
			place += ", "
		}
		place += s.State
	}
	if s.ZipCode != "" {
		place = strings.TrimSpace(place + " " + s.ZipCode)
	}
	add(place)
	add(s.PhoneNumber)
	add(s.Email)
	return lines
}
