package main

import (
	"log"
	"strings"

	"aumkeeper/internal/currency"
)

// offerCountries switches on countries for this server only, from
// OFFER_COUNTRIES ("NP"). Staging uses it to try a country before it is
// offered to every owner (#1341); production leaves it unset.
func offerCountries(list string) {
	for _, code := range strings.Split(list, ",") {
		if code = strings.TrimSpace(code); code == "" {
			continue
		}
		if _, ok := currency.Offer(code); !ok {
			log.Printf("⚠️ OFFER_COUNTRIES: %q is not a registered country; ignored", code)
		}
	}
}
