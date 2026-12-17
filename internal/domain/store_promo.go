package domain

import (
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// StorePromo is the store's one promotion banner (Store Studio, #929): a
// short plain-text message shown on certain dates, with an optional link.
// It carries no prices and changes none: it is only words. Dates are
// calendar days (YYYY-MM-DD) in the business's time zone, both inclusive.
// The zero value means no banner. All fields are strings so StoreTheme
// stays comparable.
type StorePromo struct {
	Text string `json:"text,omitempty"`
	// Link is an optional https address; it is shown as a plain link.
	Link   string `json:"link,omitempty"`
	Starts string `json:"starts,omitempty"`
	Ends   string `json:"ends,omitempty"`
}

// Limits on promotion copy.
const (
	MaxStorePromoTextRunes = 120
	MaxStorePromoLinkBytes = 300
	// MaxStorePromoDays bounds how long one banner can run, so a forgotten
	// banner cannot stay up for years.
	MaxStorePromoDays    = 366
	storePromoDateLayout = "2006-01-02"
)

// IsZero reports whether there is no banner at all.
func (p StorePromo) IsZero() bool { return p == StorePromo{} }

func (p StorePromo) trimmed() StorePromo {
	p.Text = strings.TrimSpace(p.Text)
	p.Link = strings.TrimSpace(p.Link)
	p.Starts = strings.TrimSpace(p.Starts)
	p.Ends = strings.TrimSpace(p.Ends)
	return p
}

// validate checks the banner. An empty banner is valid; otherwise it needs
// text and both dates.
func (p StorePromo) validate() error {
	if p.IsZero() {
		return nil
	}
	if p.Text == "" || !plainStoreCopy(p.Text, MaxStorePromoTextRunes) {
		return themeError("promotion text is required and must be plain text of at most %d characters", MaxStorePromoTextRunes)
	}
	start, err := time.Parse(storePromoDateLayout, p.Starts)
	if err != nil || start.Format(storePromoDateLayout) != p.Starts {
		return themeError("promotion start must be a date like 2026-12-24")
	}
	end, err := time.Parse(storePromoDateLayout, p.Ends)
	if err != nil || end.Format(storePromoDateLayout) != p.Ends {
		return themeError("promotion end must be a date like 2026-12-26")
	}
	if end.Before(start) {
		return themeError("promotion end cannot be before its start")
	}
	if end.Sub(start) > time.Duration(MaxStorePromoDays)*24*time.Hour {
		return themeError("a promotion can run at most %d days", MaxStorePromoDays)
	}
	if p.Link != "" && !storePromoLinkOK(p.Link) {
		return themeError("promotion link must be a plain https address")
	}
	return nil
}

// storePromoLinkOK allows only https links with a host, no credentials and
// no characters that could break out of an attribute.
func storePromoLinkOK(s string) bool {
	if len(s) > MaxStorePromoLinkBytes || !utf8.ValidString(s) || strings.ContainsAny(s, "<>\"'` \\") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Hostname() == "" || !strings.Contains(u.Hostname(), ".") {
		return false
	}
	return true
}

// ActiveOn reports whether the banner shows on day (YYYY-MM-DD, in the
// business's time zone).
func (p StorePromo) ActiveOn(day string) bool {
	return !p.IsZero() && p.Starts <= day && day <= p.Ends
}
