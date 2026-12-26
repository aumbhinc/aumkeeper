// Package prospectimport validates candidate restaurant data before tenant import.
// It does not publish, create accounts, or execute orders.
package prospectimport

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

type MenuItem struct {
	Name                 string
	Category             string
	HistoricalPriceCents *int64
	Source               string
}

type Draft struct {
	Name     string
	Address  string
	Phone    string
	TimeZone string
	// Category is the kind of business, as an admin would type it.
	Category string `json:",omitempty"`
	// Restricted marks a business that sells age-restricted products
	// (tobacco, vape, alcohol). Such products are never in a draft, and
	// their online checkout stays off until compliance is verified.
	Restricted bool `json:",omitempty"`
	Menu       []MenuItem
}

// Validate rejects ambiguous duplicate entries and missing provenance.
// Historical prices are never promoted to active catalog prices here.
func (d Draft) Validate() error {
	if strings.TrimSpace(d.Name) == "" || strings.TrimSpace(d.Address) == "" {
		return errors.New("business name and address required")
	}
	seen := make(map[string]bool)
	for _, item := range d.Menu {
		name := strings.ToLower(strings.Join(strings.Fields(item.Name), " "))
		category := strings.ToLower(strings.Join(strings.Fields(item.Category), " "))
		if name == "" || category == "" {
			return errors.New("menu name and category required")
		}
		key := category + "\x00" + name
		if seen[key] {
			return fmt.Errorf("duplicate menu item: %s", item.Name)
		}
		seen[key] = true
		u, err := url.Parse(item.Source)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
			return fmt.Errorf("invalid provenance for %s", item.Name)
		}
		if item.HistoricalPriceCents != nil && *item.HistoricalPriceCents < 0 {
			return fmt.Errorf("negative historical price for %s", item.Name)
		}
	}
	return nil
}
