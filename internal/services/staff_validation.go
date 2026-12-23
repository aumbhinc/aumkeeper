package services

import (
	"math"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
)

// StaffErrors maps a form field name ("firstName", "email", ...) to what is
// wrong with it. It is returned by CreateStaff and UpdateStaff so the form
// can show every problem at once, next to its field.
type StaffErrors map[string]string

func (e StaffErrors) Error() string {
	for _, k := range staffFieldOrder {
		if msg, ok := e[k]; ok {
			return msg
		}
	}
	for _, msg := range e {
		return msg
	}
	return "invalid staff record"
}

// staffFieldOrder is the order fields appear on the form; Error reports
// the first problem in this order.
var staffFieldOrder = []string{
	"firstName", "middleName", "lastName", "role", "email", "phoneNumber",
	"street", "city", "state", "zipCode", "dependentClaims", "wage",
	"paymentFrequency", "status", "comments",
}

// PaymentFrequencies are the accepted payment frequency values, in the
// order the form lists them, with their labels.
var PaymentFrequencies = []struct{ Value, Label string }{
	{"hourly", "Hourly"},
	{"weekly", "Weekly"},
	{"biweekly", "Bi-weekly"},
	{"monthly", "Monthly"},
	{"salary", "Salary"},
}

// Staff statuses. Inactive staff stay on record (with their time clock
// history) but are no longer working.
const (
	StaffActive   = "active"
	StaffInactive = "inactive"
)

// DefaultStaffRole is the job title of someone saved without one. A job
// title is a label: it never grants access, which only comes from accepting
// an invitation (TeamService.Invite).
const DefaultStaffRole = "Team member"

// Limits. Wage fits the NUMERIC(12,2) column with room to spare.
const (
	maxNameLen     = 100
	maxFieldLen    = 200
	maxCommentsLen = 2000
	maxDependents  = 50
	maxWage        = 10_000_000
)

var (
	zipRe = regexp.MustCompile(`^\d{5}(-\d{4})?$`)
	// emailRe is a sanity check on top of net/mail: a dot in the domain,
	// no spaces. net/mail alone accepts "a@b" and display names.
	emailRe = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
)

// normalizeStaff trims every text field and puts email and phone in
// one standard format, so the same person is not saved two ways.
func normalizeStaff(s *domain.Staff) {
	for _, f := range []*string{
		&s.FirstName, &s.MiddleName, &s.LastName, &s.Role, &s.Email,
		&s.PhoneNumber, &s.Street, &s.City, &s.State, &s.ZipCode,
		&s.PaymentFrequency, &s.Comments, &s.Status,
	} {
		*f = strings.TrimSpace(*f)
	}
	// Collapse runs of spaces inside names: "Mary  Ann" -> "Mary Ann".
	for _, f := range []*string{&s.FirstName, &s.MiddleName, &s.LastName, &s.Role, &s.City} {
		*f = strings.Join(strings.Fields(*f), " ")
	}
	s.Email = strings.ToLower(s.Email)
	s.PaymentFrequency = strings.ToLower(s.PaymentFrequency)
	s.Status = strings.ToLower(s.Status)
	if p, ok := normalizePhone(s.PhoneNumber); ok {
		s.PhoneNumber = p
	}
	s.Wage = math.Round(s.Wage*100) / 100
	if s.Role == "" {
		s.Role = DefaultStaffRole
	}
}

// validateStaff checks a normalized staff record.
func validateStaff(s domain.Staff) StaffErrors {
	errs := StaffErrors{}

	required := func(field, value, label string) {
		if value == "" {
			errs[field] = "Enter " + label + "."
		}
	}
	maxLen := func(field, value string, n int) {
		if _, set := errs[field]; !set && utf8.RuneCountInString(value) > n {
			errs[field] = "Keep this under " + itoa(n) + " characters."
		}
	}

	// Only a name is needed to save. What a later step needs (an email to
	// invite someone, pay for a pay run) is checked at that step.
	required("firstName", s.FirstName, "a name")
	for field, v := range map[string]string{
		"firstName": s.FirstName, "middleName": s.MiddleName, "lastName": s.LastName,
		"role": s.Role,
	} {
		maxLen(field, v, maxNameLen)
	}
	for field, v := range map[string]string{
		"email": s.Email, "street": s.Street, "city": s.City,
	} {
		maxLen(field, v, maxFieldLen)
	}
	maxLen("comments", s.Comments, maxCommentsLen)

	if _, set := errs["email"]; !set && s.Email != "" && !validEmail(s.Email) {
		errs["email"] = "Enter an email address such as name@example.com."
	}
	if s.PhoneNumber != "" {
		if _, ok := normalizePhone(s.PhoneNumber); !ok {
			errs["phoneNumber"] = "Enter a 10-digit US phone number, such as 555-123-4567."
		}
	}
	if s.State != "" && !contains(USStates, s.State) {
		errs["state"] = "Choose a state from the list."
	}
	if s.ZipCode != "" && !zipRe.MatchString(s.ZipCode) {
		errs["zipCode"] = "Enter a 5-digit ZIP code, such as 78701."
	}
	if s.DependentClaims < 0 || s.DependentClaims > maxDependents {
		errs["dependentClaims"] = "Enter a whole number from 0 to " + itoa(maxDependents) + "."
	}
	if s.Wage < 0 || s.Wage > maxWage || math.IsNaN(s.Wage) || math.IsInf(s.Wage, 0) {
		errs["wage"] = "Enter an amount from 0 to 10,000,000."
	}
	if s.PaymentFrequency != "" && !validFrequency(s.PaymentFrequency) {
		errs["paymentFrequency"] = "Choose a payment frequency from the list."
	}
	if s.Status != "" && s.Status != StaffActive && s.Status != StaffInactive {
		errs["status"] = "Choose Active or Inactive."
	}

	if len(errs) == 0 {
		return nil
	}
	return errs
}

func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && emailRe.MatchString(s)
}

func validFrequency(v string) bool {
	for _, f := range PaymentFrequencies {
		if f.Value == v {
			return true
		}
	}
	return false
}

// normalizePhone accepts a US number in any common format ("(555)
// 123-4567", "+1 555.123.4567", ...) and returns it as "555-123-4567".
func normalizePhone(s string) (string, bool) {
	d := digits(s)
	if len(d) == 11 && d[0] == '1' {
		d = d[1:]
	}
	// US area codes never start with 0 or 1.
	if len(d) != 10 || d[0] < '2' {
		return "", false
	}
	if strings.ContainsFunc(s, func(r rune) bool {
		return !strings.ContainsRune("0123456789 ()-.+", r)
	}) {
		return "", false
	}
	return d[:3] + "-" + d[3:6] + "-" + d[6:], true
}

func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func itoa(n int) string { return strconv.Itoa(n) }

// ValidateStaff runs the same checks as CreateStaff on a copy of s,
// without saving. Handlers use it to report every problem at once.
func ValidateStaff(s domain.Staff) StaffErrors {
	normalizeStaff(&s)
	return validateStaff(s)
}
