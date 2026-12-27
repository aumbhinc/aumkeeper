package services

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// companyShape is a name that is a business, not a person.
var companyShape = regexp.MustCompile(`(?i)\b(?:llc|l\.l\.c|inc|corp|corporation|ltd|limited|pvt|co|company|store|market|mart|restaurant|cafe|church|school)\b\.?$`)

var usStates = map[string]string{
	"AL": "Alabama", "AK": "Alaska", "AZ": "Arizona", "AR": "Arkansas", "CA": "California", "CO": "Colorado", "CT": "Connecticut",
	"DE": "Delaware", "DC": "District of Columbia", "FL": "Florida", "GA": "Georgia", "HI": "Hawaii", "ID": "Idaho", "IL": "Illinois",
	"IN": "Indiana", "IA": "Iowa", "KS": "Kansas", "KY": "Kentucky", "LA": "Louisiana", "ME": "Maine", "MD": "Maryland",
	"MA": "Massachusetts", "MI": "Michigan", "MN": "Minnesota", "MS": "Mississippi", "MO": "Missouri", "MT": "Montana", "NE": "Nebraska",
	"NV": "Nevada", "NH": "New Hampshire", "NJ": "New Jersey", "NM": "New Mexico", "NY": "New York", "NC": "North Carolina",
	"ND": "North Dakota", "OH": "Ohio", "OK": "Oklahoma", "OR": "Oregon", "PA": "Pennsylvania", "RI": "Rhode Island",
	"SC": "South Carolina", "SD": "South Dakota", "TN": "Tennessee", "TX": "Texas", "UT": "Utah", "VT": "Vermont", "VA": "Virginia",
	"WA": "Washington", "WV": "West Virginia", "WI": "Wisconsin", "WY": "Wyoming",
}

// sameCustomer is the rule repository.AddCustomers applies too: the same
// email, or the same name with no phone number or email that differs.
func sameCustomer(a, b domain.Customer) bool {
	if a.Email != "" && strings.EqualFold(a.Email, b.Email) {
		return true
	}
	return nameKey(CustomerName(a)) == nameKey(CustomerName(b)) &&
		(a.PhoneNumber == "" || b.PhoneNumber == "" || a.PhoneNumber == b.PhoneNumber) &&
		(a.Email == "" || b.Email == "" || strings.EqualFold(a.Email, b.Email))
}

type knownCustomer struct {
	c     domain.Customer
	where string
}

func (s *ListImportService) planCustomers(ctx context.Context, workspaceID int, plan *ListPlan, recs []listRec) error {
	have, err := s.Customers.ListCustomers(ctx, workspaceID)
	if err != nil {
		return err
	}
	// By email and by name, so a long list isn't compared with every customer.
	known := map[string][]knownCustomer{}
	remember := func(c domain.Customer, where string) {
		k := knownCustomer{c, where}
		known["n:"+nameKey(CustomerName(c))] = append(known["n:"+nameKey(CustomerName(c))], k)
		if c.Email != "" {
			e := "e:" + strings.ToLower(c.Email)
			known[e] = append(known[e], k)
		}
	}
	for _, c := range have {
		remember(c, "already in your customers")
	}
	country := config.BusinessCountry(ctx)
	local := currency.LocalFor(country)

	for _, rec := range recs {
		row := ListRow{Line: rec.line, cells: [][]string{rec.cells}}
		note := func(n string) { row.Notes = append(row.Notes, n) }
		c := domain.Customer{WorkspaceID: workspaceID, Status: domain.CustomerActive}
		name, problem := "", ""
		if rec.cols != nil {
			name = rec.get("name")
			c.FirstName, c.LastName, c.Company = rec.get("first"), rec.get("last"), rec.get("company")
			c.Email, c.PhoneNumber, c.Notes = rec.get("email"), rec.get("phone"), rec.get("notes")
			c.Street, c.City, c.State, c.ZipCode = rec.get("street"), rec.get("city"), rec.get("state"), rec.get("zip")
		} else {
			name = rec.cells[0]
			for _, v := range rec.cells[1:] {
				f, what := &c.Company, "company"
				if strings.Contains(v, "@") {
					f, what = &c.Email, "email"
				} else if phoneLike(v) {
					f, what = &c.PhoneNumber, "phone number"
				}
				if v != "" && *f != "" {
					problem = "This line has more than one " + what + ". Put one customer on each line, or name the columns on the first line."
				}
				if v != "" {
					*f = v
				}
			}
		}
		if name != "" && c.FirstName+c.LastName != "" {
			var said string
			said, problem = wholeName(&c, name)
			if said != "" {
				note(said)
			}
		}
		if c.FirstName == "" && c.LastName == "" && name != "" && nameKey(name) != nameKey(c.Company) {
			if companyShape.MatchString(name) && c.Company == "" {
				c.Company = name
			} else {
				c.FirstName, c.LastName = splitName(name)
			}
		}
		if one := c.FirstName + c.LastName; one != "" && (c.FirstName == "" || c.LastName == "") {
			// Customers need a last name; one word is still worth keeping.
			c.FirstName, c.LastName = "", ""
			if c.Company == "" {
				c.Company = one
				note("Saved under Company, because there is only one name.")
			} else {
				c.Notes = strings.TrimSpace("Contact: " + one + "\n" + c.Notes)
				note("The contact's name is kept in the notes, because there is no last name.")
			}
		}
		if full, ok := usStates[strings.ToUpper(c.State)]; ok && local.HasRegion(full) {
			c.State = full
		}
		for _, r := range local.Regions {
			if strings.EqualFold(r, strings.TrimSpace(c.State)) {
				c.State = r
			}
		}
		if z := "0" + c.ZipCode; len(z) == 5 && !local.ValidPostal(c.ZipCode) && local.ValidPostal(z) && (country == "" || country == "US") {
			c.ZipCode = z
			note("ZIP code read as " + z + ", because spreadsheets drop the first 0.")
		}
		normalizeCustomer(&c, local)
		errs := validateCustomer(c, local)
		for _, d := range []struct {
			field, label string
			value        *string
		}{
			{"email", "Email", &c.Email}, {"phoneNumber", "Phone number", &c.PhoneNumber}, {"state", local.RegionName, &c.State},
			{"zipCode", local.PostalName, &c.ZipCode}, {"street", "Address", &c.Street}, {"city", "City", &c.City},
		} {
			if msg, bad := errs[d.field]; bad {
				*d.value = ""
				delete(errs, d.field)
				note(d.label + " left out. " + msg)
			}
		}
		if problem == "" && len(errs) > 0 {
			problem = errs.Error()
		}

		row.Name, row.customer = CustomerName(c), c
		if c.Company != row.Name {
			row.Details = append(row.Details, c.Company)
		}
		row.Details = append(row.Details, c.PhoneNumber, c.Email, strings.Join(strings.Fields(strings.Join([]string{c.Street, c.City, c.State, c.ZipCode}, " ")), " "))
		row.Outcome = ListAdd
		if problem != "" {
			row.Outcome, row.Reason = ListFix, problem
		} else {
			near := known["n:"+nameKey(row.Name)]
			if c.Email != "" {
				near = append(near[:len(near):len(near)], known["e:"+c.Email]...)
			}
			for _, k := range near {
				if sameCustomer(k.c, c) {
					row.Outcome, row.Reason = ListSkip, "This customer is "+k.where+". If it is someone else, use Add customer."
					break
				}
			}
		}
		if row.Outcome == ListAdd {
			remember(c, fmt.Sprintf("already on line %d", rec.line))
		}
		plan.Rows = append(plan.Rows, row)
	}
	return nil
}

// wholeName settles a line that has a whole name beside a first or last
// name, so that no part of either is lost. It returns what to tell the
// owner, or why the line can't be read.
func wholeName(c *domain.Customer, name string) (note, problem string) {
	words := func(s string) []string { return strings.Fields(strings.ReplaceAll(nameKey(s), ",", " ")) }
	in := func(part, whole string) bool {
		w := words(whole)
		return !slices.ContainsFunc(words(part), func(p string) bool { return !slices.Contains(w, p) })
	}
	given := strings.TrimSpace(c.FirstName + " " + c.LastName)
	if in(name, given) || nameKey(name) == nameKey(c.Company) {
		return "", "" // it says nothing more
	}
	if companyShape.MatchString(name) && c.Company == "" {
		c.Company = name
		return "", ""
	}
	if c.FirstName != "" && c.LastName != "" {
		return "“" + name + "” was not used, because the line has a first and last name.", ""
	}
	first, last := splitName(name)
	switch {
	case in(given, name) && last != "":
		c.FirstName, c.LastName = first, last
	case last == "" && c.FirstName != "":
		c.LastName = name // the name column has last names
	case last == "":
		c.FirstName = name
	default:
		return "", "This line has two names, “" + name + "” and “" + given + "”. Keep the right one."
	}
	return "", ""
}
