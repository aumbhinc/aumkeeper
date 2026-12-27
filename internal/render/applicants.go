package render

import "html/template"

// ApplicantsView is the Applicants page in the Staff section (#467): the
// business's application link and the people who applied.
type ApplicantsView struct {
	Unavailable bool
	Notice      string
	Error       string

	// HasLink is false until the owner makes the application link.
	HasLink   bool
	Open      bool
	URL       string
	Positions string
	Intro     string

	Show string // "open", "hired" or "declined"
	Tabs []ApplicantTab
	Rows []ApplicantRow
	// Limited: there are more applicants than the list shows.
	Limited bool
}

// ApplicantTab is one list of applicants and how many are in it.
type ApplicantTab struct {
	Key, Label string
	Count      int
}

// ApplicantRow is one person's application.
type ApplicantRow struct {
	ID           int64
	Name         string
	Position     string
	Applied      string // e.g. "Dec 27, 3:04 PM"
	Status       string
	Email        string
	Phone        string
	PhoneURI     template.URL
	SMSURI       template.URL
	Availability string
	Experience   string
	Note         string
	StaffID      int
}
