package domain

import "net/url"

// PickupDetails are the merchant-approved contact and location shown when a
// pickup order is placed. Later storefront edits do not change this copy.
type PickupDetails struct {
	StoreName    string `json:"store_name"`
	Address      string `json:"address"`
	Phone        string `json:"phone"`
	ContactEmail string `json:"contact_email"`
	Instructions string `json:"instructions"`
}

func (p PickupDetails) DirectionsURL() string {
	if p.Address == "" {
		return ""
	}
	u := url.URL{Scheme: "https", Host: "www.google.com", Path: "/maps/search/",
		RawQuery: url.Values{"api": {"1"}, "query": {p.Address}}.Encode()}
	return u.String()
}
