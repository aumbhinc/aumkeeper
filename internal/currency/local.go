package currency

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Local is what a business's country decides besides its currency (#1341):
// how addresses and phone numbers there are written, and its time zone.
type Local struct {
	// TimeZone is the country's IANA zone when it has only one, so that a
	// business there never keeps another country's. Empty where it has
	// several (the owner chooses).
	TimeZone string
	// OldTimeZone is another name devices still report for it.
	OldTimeZone string

	RegionName    string   // "State", "Province"
	Regions       []string // the choices for it
	PostalName    string   // "ZIP code", "Postal code"
	PostalExample string
	PostalError   string
	PhoneExample  string
	PhoneError    string

	// USTaxForms is set where employees fill in American payroll forms
	// (W-4, I-9, dependents claimed) and have Social Security numbers.
	USTaxForms bool

	postal *regexp.Regexp
	phone  func(string) (string, bool)
}

var locals = map[string]Local{
	"US": {
		RegionName: "State", USTaxForms: true,
		Regions: []string{
			"Alabama", "Alaska", "Arizona", "Arkansas", "California", "Colorado",
			"Connecticut", "Delaware", "District of Columbia", "Florida", "Georgia",
			"Hawaii", "Idaho", "Illinois", "Indiana", "Iowa", "Kansas", "Kentucky",
			"Louisiana", "Maine", "Maryland", "Massachusetts", "Michigan",
			"Minnesota", "Mississippi", "Missouri", "Montana", "Nebraska", "Nevada",
			"New Hampshire", "New Jersey", "New Mexico", "New York",
			"North Carolina", "North Dakota", "Ohio", "Oklahoma", "Oregon",
			"Pennsylvania", "Rhode Island", "South Carolina", "South Dakota",
			"Tennessee", "Texas", "Utah", "Vermont", "Virginia", "Washington",
			"West Virginia", "Wisconsin", "Wyoming",
		},
		PostalName: "ZIP code", PostalExample: "78701",
		PostalError:  "Enter a ZIP code such as 78701 or 78701-1234.",
		PhoneExample: "555-123-4567",
		PhoneError:   "Enter a 10-digit US phone number, such as 555-123-4567.",
		postal:       regexp.MustCompile(`^\d{5}(-\d{4})?$`),
		phone:        usPhone,
	},
	"NP": {
		TimeZone: "Asia/Kathmandu", OldTimeZone: "Asia/Katmandu",
		RegionName: "Province",
		Regions:    []string{"Koshi", "Madhesh", "Bagmati", "Gandaki", "Lumbini", "Karnali", "Sudurpashchim"},
		PostalName: "Postal code", PostalExample: "44600",
		PostalError:  "Enter a 5-digit postal code, such as 44600, or leave it blank.",
		PhoneExample: "+977 9812345678",
		PhoneError:   "Enter a Nepalese phone number, such as +977 9812345678 or 01-4123456.",
		postal:       regexp.MustCompile(`^\d{5}$`),
		phone:        nepalPhone,
	},
}

// LocalFor returns a country's address and phone rules. An empty or unknown
// country reads as the default one, as every business did before #1341.
func LocalFor(country string) Local {
	if l, ok := locals[country]; ok {
		return l
	}
	return locals[DefaultCountry]
}

// HasRegion reports whether name is one of the country's regions.
func (l Local) HasRegion(name string) bool { return slices.Contains(l.Regions, name) }

// ValidPostal reports whether s is a postal code there.
func (l Local) ValidPostal(s string) bool { return l.postal.MatchString(s) }

// Phone reads a phone number typed in any common format and returns it in
// the one it is stored in, so the same number is not saved two ways.
func (l Local) Phone(s string) (string, bool) { return l.phone(s) }

// phoneDigits returns the digits of a number, or false if it holds anything
// that is not part of one.
func phoneDigits(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case !strings.ContainsRune(" ()-.+", r):
			return "", false
		}
	}
	return b.String(), true
}

// usPhone returns "555-123-4567". US area codes never start with 0 or 1.
func usPhone(s string) (string, bool) {
	d, ok := phoneDigits(s)
	if len(d) == 11 && d[0] == '1' {
		d = d[1:]
	}
	if !ok || len(d) != 10 || d[0] < '2' {
		return "", false
	}
	return d[:3] + "-" + d[3:6] + "-" + d[6:], true
}

// nepalPhone returns "+977 9812345678" for a mobile (10 digits from 9) and
// "+977 14123456" for a landline (area code and number, 8 digits, dialled
// with a 0 in front inside Nepal). The country code is kept so the number
// can be called from abroad.
func nepalPhone(s string) (string, bool) {
	d, ok := phoneDigits(s)
	if !ok {
		return "", false
	}
	switch {
	case strings.HasPrefix(d, "00977"):
		d = d[5:]
	// Without a + it is the country code only when the rest is a whole
	// number: some mobile numbers start with 977 themselves.
	case strings.HasPrefix(d, "977") && (len(d) > 10 || strings.HasPrefix(strings.TrimSpace(s), "+")):
		d = d[3:]
	case strings.HasPrefix(strings.TrimSpace(s), "+"):
		return "", false // another country's number
	}
	d = strings.TrimPrefix(d, "0")
	mobile := len(d) == 10 && d[0] == '9'
	landline := len(d) == 8 && d[0] != '0'
	if !mobile && !landline {
		return "", false
	}
	return "+977 " + d, true
}

// offeredHere holds the countries switched on for this server only.
var offeredHere sync.Map

// Offer lets owners on this server choose a registered country before it is
// offered everywhere: staging tries a country this way, and so do tests. It
// reports whether the country is registered; undo takes it back.
func Offer(code string) (undo func(), ok bool) {
	if _, ok := countries[code]; !ok {
		return func() {}, false
	}
	offeredHere.Store(code, true)
	return func() { offeredHere.Delete(code) }, true
}

// Offered reports whether an owner can choose the country.
func Offered(code string) bool {
	c, ok := countries[code]
	if !ok {
		return false
	}
	_, here := offeredHere.Load(code)
	return c.Offered || here
}
