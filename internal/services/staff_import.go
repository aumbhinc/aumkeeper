package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"
)

// Staff import (#1399): a spreadsheet of people becomes staff records with
// no account, no permissions and no pay. Only a name is needed on a row.
// A detail that can't be used (a phone number with too few digits) is left
// out and reported, and never stops the person being added.

// MaxImportStaff is how many people one file can hold.
const MaxImportStaff = 500

// ErrStaffFile means a file can't be used. StaffFileProblem says why.
var ErrStaffFile = errors.New("staff file")

func staffFile(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrStaffFile}, a...)...)
}

// StaffFileProblem is a file error in the owner's words, or "".
func StaffFileProblem(err error) string {
	if !errors.Is(err, ErrStaffFile) {
		return ""
	}
	return strings.TrimPrefix(err.Error(), ErrStaffFile.Error()+": ")
}

// StaffFile is what was read from an upload: only the columns that can be
// imported. Pay, Social Security numbers and anything unknown are left
// behind here, so they never reach the check page or the database.
type StaffFile struct {
	Rows    []StaffFileRow
	Ignored []string // headings that are not imported
}

// StaffFileRow is one person as written in the file.
type StaffFileRow struct {
	Line   int    `json:"n"`
	Name   string `json:"name,omitempty"`
	First  string `json:"first,omitempty"`
	Middle string `json:"middle,omitempty"`
	Last   string `json:"last,omitempty"`
	Job    string `json:"job,omitempty"`
	Email  string `json:"email,omitempty"`
	Phone  string `json:"phone,omitempty"`
	Street string `json:"street,omitempty"`
	City   string `json:"city,omitempty"`
	State  string `json:"state,omitempty"`
	Zip    string `json:"zip,omitempty"`
	Status string `json:"status,omitempty"`
}

// staffColumns are the headings each field is known by, as
// sheetimport.NormalizeHeader writes them.
var staffColumns = []struct {
	names []string
	set   func(*StaffFileRow, string)
}{
	{[]string{"name", "full name", "employee name", "staff name", "employee", "staff", "team member", "staff member", "legal name", "display name", "worker"}, func(r *StaffFileRow, v string) { r.Name = v }},
	{[]string{"first name", "first", "firstname", "given name", "employee first name", "legal first name"}, func(r *StaffFileRow, v string) { r.First = v }},
	{[]string{"middle name", "middle", "middle initial", "mi"}, func(r *StaffFileRow, v string) { r.Middle = v }},
	{[]string{"last name", "last", "lastname", "surname", "family name", "employee last name", "legal last name"}, func(r *StaffFileRow, v string) { r.Last = v }},
	{[]string{"job", "job title", "title", "position", "role", "job role", "primary job"}, func(r *StaffFileRow, v string) { r.Job = v }},
	{[]string{"email", "e mail", "email address", "work email", "personal email"}, func(r *StaffFileRow, v string) { r.Email = v }},
	{[]string{"phone", "phone number", "mobile", "mobile phone", "mobile number", "cell", "cell phone", "cell number", "telephone"}, func(r *StaffFileRow, v string) { r.Phone = v }},
	{[]string{"address", "street", "street address", "address 1", "address line 1", "home address"}, func(r *StaffFileRow, v string) { r.Street = v }},
	{[]string{"city", "town"}, func(r *StaffFileRow, v string) { r.City = v }},
	{[]string{"state"}, func(r *StaffFileRow, v string) { r.State = v }},
	{[]string{"zip", "zip code", "zipcode", "postal code"}, func(r *StaffFileRow, v string) { r.Zip = v }},
	{[]string{"status", "employment status", "employee status"}, func(r *StaffFileRow, v string) { r.Status = v }},
}

const (
	colName, colFirst, colLast = 0, 1, 3
	headerWithin               = 10 // a title or two may sit above the headings
)

// ReadStaffFile reads an Excel (.xlsx) or CSV file. A file with one column
// and no heading is a plain list of names.
func ReadStaffFile(src []byte) (StaffFile, error) {
	rows, err := sheetimport.Read(src)
	if err != nil {
		msg := strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": ")
		return StaffFile{}, staffFile("%s", strings.ReplaceAll(msg, "products", "people"))
	}
	var f StaffFile
	head, cols := staffHeader(rows)
	switch {
	case head < 0 && slices.ContainsFunc(rows, func(r sheetimport.Row) bool { return len(r.Cells) > 1 }):
		return StaffFile{}, staffFile("no column is headed Name or First name. Add that heading to the first row and upload the file again")
	case head < 0:
		for _, r := range rows {
			f.Rows = append(f.Rows, StaffFileRow{Line: r.Line, Name: r.Cells[0]})
		}
	default:
		for c, h := range rows[head].Cells {
			if _, ok := cols[c]; !ok && h != "" {
				f.Ignored = append(f.Ignored, h)
			}
		}
		for _, r := range rows[head+1:] {
			row := StaffFileRow{Line: r.Line}
			for c, v := range r.Cells {
				if field, ok := cols[c]; ok {
					staffColumns[field].set(&row, v)
				}
			}
			if row != (StaffFileRow{Line: r.Line}) {
				f.Rows = append(f.Rows, row)
			}
		}
	}
	return f, checkStaffRows(f.Rows)
}

func checkStaffRows(rows []StaffFileRow) error {
	switch {
	case len(rows) == 0:
		return staffFile("it has headings but no people")
	case len(rows) > MaxImportStaff:
		return staffFile("it has more than %d people. Split it into smaller files", MaxImportStaff)
	}
	return nil
}

// staffHeader finds the heading row and which field each column holds. The
// first column with a known heading wins when two mean the same.
func staffHeader(rows []sheetimport.Row) (int, map[int]int) {
	for i, r := range rows[:min(len(rows), headerWithin)] {
		cols, taken := map[int]int{}, map[int]bool{}
		for c, h := range r.Cells {
			key := sheetimport.NormalizeHeader(h)
			for f, col := range staffColumns {
				if !taken[f] && slices.Contains(col.names, key) {
					cols[c], taken[f] = f, true
					break
				}
			}
		}
		if taken[colName] || taken[colFirst] || taken[colLast] {
			return i, cols
		}
	}
	return -1, nil
}

// EncodeStaffRows and DecodeStaffRows carry the rows through the check page.
func EncodeStaffRows(rows []StaffFileRow) string {
	b, _ := json.Marshal(rows) // strings and ints always encode
	return string(b)
}

func DecodeStaffRows(s string) ([]StaffFileRow, error) {
	var rows []StaffFileRow
	if err := json.Unmarshal([]byte(s), &rows); err != nil {
		return nil, staffFile("the list did not arrive in full. Upload it again")
	}
	return rows, checkStaffRows(rows)
}

// StaffPlanRow is what will happen to one row.
type StaffPlanRow struct {
	Line  int
	Name  string
	Staff domain.Staff
	Notes []string // details left out, which can be added later
	Skip  string   // why the person won't be added; "" adds them
	Same  bool     // skipped only for sharing a name; the owner can add them
}

// StaffPlan is the check before anything is saved.
type StaffPlan struct {
	Rows      []StaffPlanRow
	Add, Skip int
	Same      int  // skipped only for sharing a name
	Repeated  bool // this same form was already saved
}

// PlanImport checks rows against the workspace's staff and saves nothing.
func (s *StaffService) PlanImport(ctx context.Context, workspaceID int, key string, rows []StaffFileRow, sameNameOK bool) (StaffPlan, error) {
	if workspaceID <= 0 {
		return StaffPlan{}, ErrNoWorkspace
	}
	current, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return StaffPlan{}, err
	}
	codes, names, emails := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, c := range current {
		codes[c.EmployeeCode] = true
		if c.Email != "" {
			emails[strings.ToLower(c.Email)] = true
		}
		if c.Status != StaffInactive {
			names[strings.ToLower(StaffName(c))] = true
		}
	}
	var plan StaffPlan
	seen := map[string]int{}
	for _, r := range rows {
		p := planStaffRow(workspaceID, r)
		name := strings.ToLower(p.Name)
		seen[name]++
		p.Staff.EmployeeCode = formEmployeeCode(key, name, seen[name])
		email := p.Staff.Email
		switch {
		case p.Skip != "":
		case codes[p.Staff.EmployeeCode]:
			p.Skip, plan.Repeated = "Already added from this file", true
		case email != "" && emails[email]:
			p.Skip = "Someone on your list has this email"
		case names[name] && !sameNameOK:
			p.Skip, p.Same = "Already on your staff list", true
		}
		if p.Skip == "" {
			plan.Add++
			names[name] = true
			if email != "" {
				emails[email] = true
			}
		} else {
			plan.Skip++
			if p.Same {
				plan.Same++
			}
		}
		plan.Rows = append(plan.Rows, p)
	}
	return plan, nil
}

// ImportStaff saves the people a plan adds, all or none. The plan is made
// again here, so the list is checked against the staff as they are now.
func (s *StaffService) ImportStaff(ctx context.Context, workspaceID int, key string, rows []StaffFileRow, sameNameOK bool) (int, StaffPlan, error) {
	if err := checkStaffRows(rows); err != nil {
		return 0, StaffPlan{}, err
	}
	// Twice, in case someone with one of these emails is added in between.
	for try := 0; ; try++ {
		plan, err := s.PlanImport(ctx, workspaceID, key, rows, sameNameOK)
		if err != nil || plan.Add == 0 {
			return 0, plan, err
		}
		var add []domain.Staff
		for _, p := range plan.Rows {
			if p.Skip == "" {
				add = append(add, p.Staff)
			}
		}
		added, _, err := s.repo.CreateMany(ctx, add)
		if errors.Is(err, repository.ErrDuplicate) && try == 0 {
			continue
		}
		return added, plan, err
	}
}

// leftStatuses mark people who no longer work there.
var leftStatuses = []string{"inactive", "terminated", "former", "left", "resigned", "deactivated", "archived", "dismissed", "quit"}

func planStaffRow(workspaceID int, r StaffFileRow) StaffPlanRow {
	s := domain.Staff{WorkspaceID: workspaceID, Status: StaffActive, TaxFileStatus: "not_filed",
		FirstName: r.First, MiddleName: r.Middle, LastName: r.Last, Role: r.Job,
		Email: r.Email, PhoneNumber: r.Phone, Street: r.Street, City: r.City, State: r.State, ZipCode: r.Zip}
	if strings.TrimSpace(r.First+r.Last) == "" {
		s.FirstName, s.LastName = splitFileName(r.Name)
	} else if strings.TrimSpace(r.First) == "" {
		s.FirstName, s.LastName = r.Last, "" // a last name alone is still a name
	}
	if full, ok := usStateCodes[strings.ToUpper(strings.TrimSpace(s.State))]; ok {
		s.State = full
	}
	for _, st := range USStates {
		if strings.EqualFold(st, strings.TrimSpace(s.State)) {
			s.State = st
		}
	}
	normalizeStaff(&s)
	p := StaffPlanRow{Line: r.Line}
	if slices.Contains(leftStatuses, strings.ToLower(strings.TrimSpace(r.Status))) {
		p.Skip = "Marked as " + strings.ToLower(strings.TrimSpace(r.Status))
	}
	for field, msg := range validateStaff(s) {
		drop := func(v *string, what string) {
			p.Notes = append(p.Notes, what+" “"+shorten(*v, 40)+"” left out")
			*v = ""
		}
		switch field {
		case "email":
			drop(&s.Email, "Email")
		case "phoneNumber":
			drop(&s.PhoneNumber, "Phone")
		case "street":
			drop(&s.Street, "Address")
		case "city":
			drop(&s.City, "City")
		case "state":
			drop(&s.State, "State")
		case "zipCode":
			drop(&s.ZipCode, "ZIP")
		case "role":
			drop(&s.Role, "Job")
			s.Role = DefaultStaffRole
		case "firstName":
			if s.FirstName == "" {
				msg = "No name on this row"
			}
			p.Skip = msg
		default:
			p.Skip = msg
		}
	}
	slices.Sort(p.Notes)
	p.Staff, p.Name = s, StaffName(s)
	return p
}

// splitFileName also reads "Lopez, Maria", as many systems export names.
// "Sam King, Jr." is not turned around.
func splitFileName(name string) (first, last string) {
	l, f, ok := strings.Cut(name, ",")
	l, f = strings.TrimSpace(l), strings.TrimSpace(f)
	suffix := strings.ToLower(strings.Trim(f, ". "))
	if ok && l != "" && f != "" && !strings.Contains(f, ",") && !slices.Contains([]string{"jr", "sr", "ii", "iii", "iv", "phd", "md", "cpa"}, suffix) {
		return f, l
	}
	return SplitStaffName(name)
}

func shorten(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// usStateCodes are the two-letter codes spreadsheets use for USStates.
var usStateCodes = map[string]string{
	"AL": "Alabama", "AK": "Alaska", "AZ": "Arizona", "AR": "Arkansas", "CA": "California", "CO": "Colorado",
	"CT": "Connecticut", "DE": "Delaware", "DC": "District of Columbia", "FL": "Florida", "GA": "Georgia", "HI": "Hawaii",
	"ID": "Idaho", "IL": "Illinois", "IN": "Indiana", "IA": "Iowa", "KS": "Kansas", "KY": "Kentucky", "LA": "Louisiana",
	"ME": "Maine", "MD": "Maryland", "MA": "Massachusetts", "MI": "Michigan", "MN": "Minnesota", "MS": "Mississippi",
	"MO": "Missouri", "MT": "Montana", "NE": "Nebraska", "NV": "Nevada", "NH": "New Hampshire", "NJ": "New Jersey",
	"NM": "New Mexico", "NY": "New York", "NC": "North Carolina", "ND": "North Dakota", "OH": "Ohio", "OK": "Oklahoma",
	"OR": "Oregon", "PA": "Pennsylvania", "RI": "Rhode Island", "SC": "South Carolina", "SD": "South Dakota",
	"TN": "Tennessee", "TX": "Texas", "UT": "Utah", "VT": "Vermont", "VA": "Virginia", "WA": "Washington",
	"WV": "West Virginia", "WI": "Wisconsin", "WY": "Wyoming",
}
