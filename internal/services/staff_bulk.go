package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

// Limits on one pasted or uploaded staff list.
const (
	MaxStaffList      = 200
	MaxStaffListBytes = 64 << 10
)

// ErrStaffList is a problem with the whole list; its text is for the owner.
var ErrStaffList = errors.New("the list could not be read")

type staffListError string

func (e staffListError) Error() string        { return string(e) }
func (e staffListError) Is(target error) bool { return target == ErrStaffList }

// What happens to one line of the list.
const (
	StaffLineAdd  = "add"
	StaffLineSkip = "skip"
	StaffLineFix  = "fix"
)

// StaffLine is one line of the list and what adding it would do.
type StaffLine struct {
	Line    int
	Staff   domain.Staff
	Outcome string
	Reason  string
	// Notes are details that can't be used and are left out. They never
	// stop the person being added.
	Notes []string
	// Text is the line again, to correct and send back.
	Text string
	// HasDetails is set when the line had more than a name.
	HasDetails bool
}

// StaffListPlan is what adding the list would do. Nothing is saved yet.
type StaffListPlan struct {
	Lines          []StaffLine
	Add, Skip, Fix int
	// Headings is set when the first line named the columns; Ignored are
	// the ones not used.
	Headings bool
	Ignored  []string
	// Text is the list to send back to the owner, also when there is an
	// error. It holds only the columns that are used and no number that
	// looks like a Social Security number. Never send back the list itself.
	Text string
	// Removed is set when such a number was taken out.
	Removed bool
}

// StaffListResult is what adding the list did.
type StaffListResult struct {
	Added int
	// Failed holds the lines that were not saved, with the reason. People
	// already on the staff list are not among them.
	Failed []StaffLine
	// Text and Removed are as in StaffListPlan.
	Text    string
	Removed bool
}

// staffHeadings are the column names a spreadsheet's first row may use.
var staffHeadings = map[string]string{
	"name": "name", "full name": "name", "employee name": "name", "staff name": "name",
	"first name": "first", "first": "first", "last name": "last", "last": "last", "surname": "last",
	"middle name": "middle", "middle": "middle",
	"role": "role", "job": "role", "job role": "role", "job title": "role", "title": "role", "position": "role",
	"phone": "phone", "phone number": "phone", "phone #": "phone", "mobile": "phone", "mobile number": "phone", "cell": "phone", "cell phone": "phone",
	"email": "email", "e-mail": "email", "email address": "email", "e-mail address": "email",
}

// StaffListText returns the list as UTF-8 with plain line ends. Excel's
// ordinary "CSV" on Windows is not UTF-8: "José" arrives as one odd byte.
func StaffListText(src []byte) (string, error) {
	if len(src) > MaxStaffListBytes {
		return "", staffListError("The list is too large. Add up to 200 people at a time.")
	}
	if bytes.IndexByte(src, 0) >= 0 {
		return "", staffListError("That file is not a text list. Save the spreadsheet as CSV, or paste the names.")
	}
	text := string(bytes.TrimPrefix(src, []byte{0xEF, 0xBB, 0xBF}))
	if !utf8.ValidString(text) {
		var b strings.Builder
		for _, c := range []byte(text) {
			switch {
			case c == 0x91 || c == 0x92: // curly apostrophes, as in O'Neil
				b.WriteByte('\'')
			case c == 0x96 || c == 0x97: // dashes
				b.WriteByte('-')
			case c >= 0x80 && c < 0xA0:
				return "", staffListError("Some letters in that file could not be read. Save it as CSV UTF-8, or paste the names.")
			default:
				b.WriteRune(rune(c)) // the same letters as Latin-1
			}
		}
		text = b.String()
	}
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), nil
}

// staffListComma is what separates the values on a line. Tabs count only
// when most lines have one, as in cells pasted from a spreadsheet; a stray
// tab in a typed list is a space.
func staffListComma(text string) (comma rune, out string) {
	lines, tabs, first := 0, 0, ""
	for l := range strings.SplitSeq(text, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if lines++; lines == 1 {
			first = l
		}
		if strings.Contains(l, "\t") {
			tabs++
		}
	}
	switch {
	case tabs*2 > lines && !(lines == 1 && strings.Contains(first, ",")):
		return '\t', text
	case strings.Contains(first, ";") && !strings.Contains(first, ","):
		return ';', strings.ReplaceAll(text, "\t", " ")
	}
	return ',', strings.ReplaceAll(text, "\t", " ")
}

// parseStaffList reads one person per line. Without a heading row the name
// comes first, and an email, a phone number and a job role may follow in
// any order. With one, its columns are used and the others are reported.
// Plan.Text is set with an error too.
func parseStaffList(src []byte) (StaffListPlan, error) {
	var plan StaffListPlan
	if isWorkbook(src) {
		var err error
		if src, err = staffWorkbookText(src); err != nil {
			return plan, err
		}
	}
	text, err := StaffListText(src)
	if err != nil {
		return plan, err
	}
	comma, text := staffListComma(text)

	var (
		cols    []string // what each column holds, when there is a heading row
		kept    staffListWriter
		tooMany bool
	)
	start := true
	for i, raw := range strings.Split(text, "\n") {
		// One person on each line, so a quoted value ends on its own line.
		// Read on past one that doesn't, people run together or vanish.
		line := i + 1
		rec, ok := sheetimport.SplitLine(raw, byte(comma))
		if !ok {
			return brokenStaffList(text, comma, fmt.Sprintf("Line %d has a quotation mark (\") that is never closed properly. Each person goes on one line. Nothing was added. Remove the mark, or save your original list as an Excel file (.xlsx).", line))
		}
		for i := range rec {
			rec[i] = strings.TrimSpace(cellBreaks.Replace(rec[i]))
		}
		if allBlank(rec) {
			continue
		}
		if start {
			start = false
			if cols, plan.Ignored = staffColumns(rec); cols != nil {
				plan.Headings = true
				kept.write(line, usedCells(cols, rec))
				continue
			}
		}
		if cols != nil {
			// From here on, the other columns are gone.
			rec = usedCells(cols, rec)
		}
		gap := false
		for i, v := range rec {
			var found bool
			if rec[i], found = dropSSN(v); found {
				plan.Removed = true
				gap = gap || i == 0 && rec[i] == ""
			}
		}
		if allBlank(rec) {
			continue
		}
		if cols == nil {
			rec = nameFirst(rec, gap)
		}
		kept.write(line, rec)
		if len(plan.Lines) == MaxStaffList {
			tooMany = true // read on, so the whole list can be sent back
			continue
		}
		l := StaffLine{Line: line, HasDetails: len(rec) > 1 && !allBlank(rec[1:])}
		if rec, l.Notes = withoutPay(cols, rec); cols != nil {
			l.Staff = staffFromColumns(usedCells(cols, cols), rec)
			name := strings.Join(strings.Fields(l.Staff.FirstName+" "+l.Staff.MiddleName+" "+l.Staff.LastName), " ")
			rec = []string{name, l.Staff.Role, l.Staff.PhoneNumber, l.Staff.Email}
		} else if l.Staff, err = staffFromFields(rec); err != nil {
			l.Outcome, l.Reason = StaffLineFix, err.Error()
		}
		l.Text = staffLineText(rec)
		plan.Lines = append(plan.Lines, l)
	}
	if plan.Text = text; plan.Headings || plan.Removed {
		plan.Text = kept.String()
	}
	if tooMany {
		return plan, staffListError("Add up to 200 people at a time.")
	}
	if len(plan.Lines) == 0 {
		return plan, staffListError("Enter at least one name.")
	}
	return plan, nil
}

// brokenStaffList is the answer to a list that can't be split into cells.
// Its lines are sent back to correct, unless a column may be one we don't
// use: then there is no telling which cells to leave out.
func brokenStaffList(text string, comma rune, problem string) (StaffListPlan, error) {
	var plan StaffListPlan
	// A number split over two lines of one quoted value can't be taken out
	// line by line.
	for _, v := range strings.Split(text, string(comma)) {
		if strings.Contains(v, `"`) && strings.Contains(v, "\n") {
			if _, found := dropSSN(cellBreaks.Replace(strings.ReplaceAll(v, `"`, ""))); found {
				plan.Removed = true
				return plan, staffListError(problem + " The list is not shown again because it has a number that looks like a Social Security number. Paste it or choose the file again.")
			}
		}
	}
	lines, first := strings.Split(text, "\n"), true
	for i, l := range lines {
		cells := strings.Split(l, string(comma))
		if first && strings.TrimSpace(l) != "" {
			first = false
			heads := strings.Split(strings.ReplaceAll(l, `"`, ""), string(comma))
			for j := range heads {
				heads[j] = strings.TrimSpace(heads[j])
			}
			if cols, _ := staffColumns(heads); slices.Contains(cols, "") {
				return plan, staffListError(problem + " The list is not shown again because it has columns we don't use. Paste it or choose the file again.")
			}
		}
		for j, c := range cells {
			var found bool
			if cells[j], found = dropSSN(c); found {
				plan.Removed = true
			}
		}
		lines[i] = strings.Join(cells, string(comma))
	}
	plan.Text = strings.Join(lines, "\n")
	return plan, staffListError(problem)
}

// StaffListShown is a list as it may be sent back: see StaffListPlan.Text.
func StaffListShown(src []byte) (text string, removed bool) {
	plan, _ := parseStaffList(src)
	return plan.Text, plan.Removed
}

// staffListWriter writes a list again, each person on the line they had, so
// a line number means the same in both.
type staffListWriter struct {
	strings.Builder
	line int // lines written
}

func (w *staffListWriter) write(line int, rec []string) {
	first := w.Len() == 0
	for ; w.line < line-1; w.line++ {
		w.WriteByte('\n')
	}
	n := len(rec)
	for n > 1 && rec[n-1] == "" {
		n--
	}
	rec = slices.Clone(rec[:n])
	if first && n == 1 {
		// Without a comma on the first line, a semicolon is read as one.
		if strings.Contains(rec[0], ";") {
			rec = append(rec, "")
		}
	}
	c := csv.NewWriter(w)
	_ = c.Write(rec) // a strings.Builder never fails
	c.Flush()
	w.line++
}

// A spreadsheet cell can hold a line break.
var cellBreaks = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\t", " ")

func allBlank(rec []string) bool {
	return !slices.ContainsFunc(rec, func(v string) bool { return v != "" })
}

// usedCells are rec's cells in the columns that are used, "" when missing.
func usedCells(cols, rec []string) []string {
	var out []string
	for i, c := range cols {
		if c == "" {
			continue
		}
		v := ""
		if i < len(rec) {
			v = rec[i]
		}
		out = append(out, v)
	}
	return out
}

// nameFirst puts the whole name first on a line with no headings: gap is
// set when a number was taken out before it, and in "Sam King, Jr., Cook"
// the name goes on after the comma.
func nameFirst(rec []string, gap bool) []string {
	for gap && rec[0] == "" {
		rec = rec[1:]
	}
	if len(rec) > 1 && rec[0] != "" && nameSuffix(rec[1]) {
		return append([]string{rec[0] + ", " + rec[1]}, rec[2:]...)
	}
	return rec
}

// ssnShape is a Social Security number as people write it, with dashes,
// dots or spaces, also half hidden (XXX-XX-1234), or nine digits together.
var (
	ssnShape  = regexp.MustCompile(`[0-9xX*•#]{3}(?: ?[-./_\x{2010}-\x{2015}\x{2212}] ?| )[0-9xX*•#]{2}(?: ?[-./_\x{2010}-\x{2015}\x{2212}] ?| )[0-9]{4}|[0-9]{9}`)
	ssnGroups = regexp.MustCompile(`(^|[^\p{Nd}])(?:\p{Nd}{3}[^\p{Nd}\p{L}]{1,3}\p{Nd}{2}[^\p{Nd}\p{L}]{1,3}\p{Nd}{4}|\p{Nd}{5}[^\p{Nd}\p{L}]{1,3}\p{Nd}{4}|\p{Nd}{3}[^\p{Nd}\p{L}]{1,3}\p{Nd}{6})($|[^\p{Nd}])`)
	ssnLabel  = regexp.MustCompile(`(?i)\b(?:ssn|ss|social security(?: number| no)?)\b[ .:#-]*`)
)

// dropSSN takes what looks like a Social Security number out of one cell.
// They are never stored, shown or logged (founder rule), so it takes out
// more rather than less: no US phone number has nine digits, and Excel
// makes eight of a number that starts with 0.
func dropSSN(cell string) (string, bool) {
	if n := len(digits(cell)); (n == 9 && phoneLike(cell)) || (n == 8 && n == len(cell)) {
		return "", true
	}
	s, found := strings.Join(strings.Fields(cell), " "), false
	for from := 0; from < len(s); {
		m := ssnShape.FindStringIndex(s[from:])
		if m == nil {
			break
		}
		a, b := from+m[0], from+m[1]
		if a > 0 && isDigit(s[a-1]) || b < len(s) && isDigit(s[b]) {
			_, n := utf8.DecodeRuneInString(s[a:])
			from = a + n // part of a longer number, such as a phone
			continue
		}
		// Inside an email address, the address goes too. Nine digits alone
		// can be a whole mailbox name.
		lo, hi := strings.LastIndexByte(s[:a], ' ')+1, len(s)
		if i := strings.IndexByte(s[b:], ' '); i >= 0 {
			hi = b + i
		}
		if strings.Contains(s[lo:hi], "@") {
			if b-a == 9 {
				from = b
				continue
			}
			a, b = lo, hi
		}
		s, found, from = s[:a]+" "+s[b:], true, a
	}
	if t, ok := dropNineDigits(s); ok {
		s, found = t, true
	}
	// Beside another number, as in "12345-6789 19.50", the run is longer
	// than nine digits, but its first or last groups still give it away.
	for ssnGroups.MatchString(s) {
		s, found = ssnGroups.ReplaceAllString(s, "$1 $2"), true
	}
	if !found {
		return cell, false
	}
	s = strings.NewReplacer("( )", "", "()", "").Replace(ssnLabel.ReplaceAllString(s, ""))
	return strings.TrimRight(strings.Trim(strings.Join(strings.Fields(s), " "), " -:;,/#"), " ("), true
}

// dropNineDigits takes out any nine digits written together or with up to
// three marks or spaces between them, however they are grouped and in any
// script: 123--45--6789, 12345-6789, 123:45:6789. A longer run, such as a
// phone number, stays, and so does a mailbox name of nine digits.
func dropNineDigits(s string) (string, bool) {
	rs, found := []rune(s), false
	var out []rune
	for i := 0; i < len(rs); {
		if !unicode.IsDigit(rs[i]) {
			out = append(out, rs[i])
			i++
			continue
		}
		n, end := 0, i // end is just past the run's last digit
		for j := i; j < len(rs) && j-end <= 3 && !unicode.IsLetter(rs[j]); j++ {
			if unicode.IsDigit(rs[j]) {
				n, end = n+1, j+1
			}
		}
		mailbox := end-i == 9 && end < len(rs) && rs[end] == '@'
		if n == 9 && !mailbox {
			out, found = append(out, ' '), true
		} else {
			out = append(out, rs[i:end]...)
		}
		i = end
	}
	return string(out), found
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// phoneLike reports whether v holds only what a phone number may.
func phoneLike(v string) bool {
	return strings.ContainsAny(v, "0123456789") && !strings.ContainsFunc(v, func(r rune) bool {
		return !strings.ContainsRune("0123456789 ()-.+", r)
	})
}

func staffLineText(rec []string) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	// The name comes first, so a missing one keeps its place.
	_ = w.Write(append([]string{rec[0]}, slices.DeleteFunc(slices.Clone(rec[1:]), func(v string) bool { return v == "" })...))
	w.Flush()
	return strings.TrimSpace(b.String())
}

var (
	// firstNameHeading is a word that names the first column when another
	// heading is beside it; alone it can be a job role.
	firstNameHeading = regexp.MustCompile(`(?i)^(?:staff|employee|worker|crew|(?:staff|team|crew) member)s?$`)
	// privateHeading is a column of a payroll or personnel list we don't use.
	privateHeading = regexp.MustCompile(`(?i)\b(?:pay|rate|wages?|hourly|salary|earnings|compensation|ssn|social security|hours|hired?|start date|dob|birth(?:day|date)?|address|department|dept)\b`)
	// payShape is an amount of pay: $15, 15.00 USD, 15/hr, 30k, 18 an hour, 15.50.
	payShape = regexp.MustCompile(`(?i)\p{Sc} ?\p{Nd}|\p{Nd} ?\p{Sc}|\b(?:usd|dollars?) ?\p{Nd}|\p{Nd} ?(?:usd|dollars?|bucks|k)\b|` +
		`\p{Nd} ?(?:/|per|an?|each|every)? ?(?:h|hr|hrs|hour|hourly|day|daily|wk|week|weekly|biweekly|mo|month|monthly|yr|year|yearly|annual|annually|salary)\b|` +
		`\b(?:hourly|salary|wage|pay|rate)s?\b[ :=-]*\p{Nd}` +
		`|(?:^|[^\p{Nd}.,])\p{Nd}{1,3}(?:,?\p{Nd}{3})*[.,]\p{Nd}{2}(?:$|[^\p{Nd}.,])`)
)

// withoutPay leaves pay out of the cells that could become a job role.
// Every member sees job roles, and only owners and admins may see pay.
func withoutPay(cols, rec []string) ([]string, []string) {
	var notes []string
	used := usedCells(cols, cols)
	rec = slices.Clone(rec)
	for i, v := range rec {
		role := cols == nil && i > 0 || cols != nil && i < len(used) && used[i] == "role"
		// A bare number is pay too: Excel stores $18.50 as 18.5. Without
		// headings, one that looks like a phone number is read as one.
		bare := numberOnly(v) && (cols != nil || !phoneLike(v))
		if role && !strings.Contains(v, "@") && (bare || payShape.MatchString(v)) {
			rec[i], notes = "", []string{"Pay left out, because job roles are seen by the whole team. Add it on their page."}
		}
	}
	return rec, notes
}

// numberOnly reports a value with digits and no letters.
func numberOnly(v string) bool {
	return strings.ContainsFunc(v, unicode.IsDigit) && !strings.ContainsFunc(v, unicode.IsLetter)
}

// staffColumns reads a heading row and the headings not used, or returns
// nil when rec isn't one. Staff and Employee are also job roles, so they
// name the first column only beside another heading: "Employee, Role" and
// "Employee, Rate" are heading rows and "Maria Lopez, Staff" is a person.
func staffColumns(rec []string) (cols, ignored []string) {
	cols, named := make([]string, len(rec)), false
	for i, h := range rec {
		if strings.Contains(h, "@") || len(digits(h)) >= 7 {
			return nil, nil
		}
		cols[i] = staffHeadings[strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(h, "_", " ")), " "))]
		named = named || cols[i] == "name" || cols[i] == "first"
		if cols[i] == "" && h != "" {
			ignored = append(ignored, h)
		}
	}
	if firstNameHeading.MatchString(rec[0]) && !named && (slices.ContainsFunc(cols, func(c string) bool { return c != "" }) || slices.ContainsFunc(rec[1:], privateHeading.MatchString)) {
		cols[0], ignored, named = "name", ignored[1:], true
	}
	if !named {
		return nil, nil
	}
	return cols, ignored
}

func staffFromColumns(cols, rec []string) domain.Staff {
	var s domain.Staff
	for i, v := range rec {
		if i >= len(cols) || v == "" || cols[i] == "phone" && s.PhoneNumber != "" || cols[i] == "email" && s.Email != "" {
			continue // of a Phone and a Mobile column, the first filled one
		}
		switch cols[i] {
		case "name":
			s.FirstName, s.LastName = splitName(v)
		case "first":
			s.FirstName = v
		case "middle":
			s.MiddleName = v
		case "last":
			s.LastName = v
		case "role":
			s.Role = v
		case "phone":
			s.PhoneNumber = v
		case "email":
			s.Email = v
		}
	}
	return s
}

func staffFromFields(rec []string) (domain.Staff, error) {
	var s domain.Staff
	s.FirstName, s.LastName = splitName(rec[0])
	var problem error
	set := func(f *string, v, what string) {
		if *f != "" && problem == nil {
			problem = staffListError("This line has more than one " + what + ". Put one person on each line.")
		}
		*f = v
	}
	for _, v := range rec[1:] {
		switch {
		case v == "":
		case strings.Contains(v, "@"):
			set(&s.Email, v, "email")
		case phoneLike(v):
			set(&s.PhoneNumber, v, "phone number")
		default:
			set(&s.Role, v, "job role")
		}
	}
	return s, problem
}

// splitName takes the last word as the last name: "Maria del Carmen Lopez"
// is Maria del Carmen, Lopez. "Lopez, Maria" in one cell is the other way
// round. One word is a first name. A suffix stays with the last name, so
// "Sam King, Jr." is Sam, King, Jr.
func splitName(v string) (first, last string) {
	if i := strings.LastIndexAny(v, " ,"); i > 0 && nameSuffix(v[i+1:]) {
		if name := strings.TrimRight(v[:i+1], " ,"); name != "" {
			first, last = splitName(name)
			if last == "" {
				return first, v[i+1:]
			}
			if strings.Contains(v[len(name):], ",") {
				last += ","
			}
			return first, last + " " + v[i+1:]
		}
	}
	if l, f, ok := strings.Cut(v, ","); ok && strings.TrimSpace(l) != "" && strings.TrimSpace(f) != "" {
		return strings.TrimSpace(f), strings.TrimSpace(l)
	}
	w := strings.Fields(v)
	if len(w) < 2 {
		return v, ""
	}
	return strings.Join(w[:len(w)-1], " "), w[len(w)-1]
}

// nameSuffix reports whether v is a suffix to a name, not a name or a job.
func nameSuffix(v string) bool {
	switch strings.ToLower(strings.TrimSuffix(strings.TrimSpace(v), ".")) {
	case "jr", "sr", "ii", "iii", "iv":
		return true
	}
	return false
}

// leaveOut clears the details validateStaff refused, other than the name,
// and says which. The values are not repeated: a number in the wrong place
// can be private.
func leaveOut(s *domain.Staff, errs StaffErrors) (notes []string) {
	for _, d := range []struct {
		field string
		value *string
		note  string
	}{
		{"role", &s.Role, "Job role left out: it is too long or has hidden characters."},
		{"phoneNumber", &s.PhoneNumber, "Phone number left out: it needs 10 digits, such as 555-123-4567."},
		{"email", &s.Email, "Email left out: it needs to look like name@example.com."},
	} {
		if _, bad := errs[d.field]; bad {
			*d.value = ""
			delete(errs, d.field)
			notes = append(notes, d.note)
		}
	}
	return notes
}

// PlanStaffList says what adding the list would do. It saves nothing. With
// an error, the plan has only Text and Removed.
func (s *StaffService) PlanStaffList(ctx context.Context, workspaceID int, src []byte) (StaffListPlan, error) {
	if workspaceID <= 0 {
		return StaffListPlan{}, ErrNoWorkspace
	}
	plan, err := parseStaffList(src)
	if err != nil {
		return StaffListPlan{Text: plan.Text, Removed: plan.Removed}, err
	}
	current, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return StaffListPlan{Text: plan.Text, Removed: plan.Removed}, err
	}
	names, emails := map[string]string{}, map[string]string{}
	note := func(st domain.Staff, where string) {
		names[staffNameKey(st)] = where
		if e := strings.ToLower(strings.TrimSpace(st.Email)); e != "" {
			emails[e] = where
		}
	}
	for _, st := range current {
		note(st, "already on your staff list")
	}

	for i := range plan.Lines {
		l := &plan.Lines[i]
		l.Staff.WorkspaceID = workspaceID
		normalizeStaff(&l.Staff)
		if l.Outcome == "" {
			errs := validateStaff(l.Staff)
			l.Notes = append(l.Notes, leaveOut(&l.Staff, errs)...)
			if strings.ContainsFunc(l.Staff.FirstName+l.Staff.MiddleName+l.Staff.LastName, unicode.IsDigit) {
				// A number beside a name is usually pay or a private number,
				// and every member sees names.
				l.Outcome, l.Reason = StaffLineFix, "There is a number in the name. Put a comma after the name, or remove the number."
			} else if len(errs) > 0 {
				l.Outcome, l.Reason = StaffLineFix, errs.Error()
			} else if where, ok := emails[l.Staff.Email]; ok && l.Staff.Email != "" {
				l.Outcome, l.Reason = StaffLineSkip, "This email is "+where+"."
			} else if where, ok := names[staffNameKey(l.Staff)]; ok {
				l.Outcome, l.Reason = StaffLineSkip, "This name is "+where+". If it is someone else, use Add staff."
			} else {
				l.Outcome = StaffLineAdd
				note(l.Staff, fmt.Sprintf("already on line %d", l.Line))
			}
		}
		if l.Outcome != StaffLineAdd {
			l.Notes = nil
		}
		switch l.Outcome {
		case StaffLineAdd:
			plan.Add++
		case StaffLineSkip:
			plan.Skip++
		default:
			plan.Fix++
		}
	}
	return plan, nil
}

func staffNameKey(s domain.Staff) string {
	return strings.ToLower(strings.Join(strings.Fields(s.FirstName+" "+s.MiddleName+" "+s.LastName), " "))
}

// AddStaffList adds the people PlanStaffList would add. key is the form's
// one-time key: sending the same list again, even at the same moment, adds
// nobody twice and finishes a list that was cut off.
func (s *StaffService) AddStaffList(ctx context.Context, workspaceID int, src []byte, key string) (StaffListResult, error) {
	plan, err := s.PlanStaffList(ctx, workspaceID, src)
	res := StaffListResult{Text: plan.Text, Removed: plan.Removed}
	if err != nil {
		return res, err
	}
	for _, l := range plan.Lines {
		if l.Outcome == StaffLineFix {
			res.Failed = append(res.Failed, l)
		}
		if l.Outcome != StaffLineAdd {
			continue
		}
		if key != "" {
			l.Staff.RequestKey = fmt.Sprintf("%s/%d", key, l.Line)
		}
		_, err := s.CreateStaff(ctx, l.Staff)
		var invalid StaffErrors
		switch {
		case err == nil:
			res.Added++
		case errors.As(err, &invalid):
			l.Outcome, l.Reason = StaffLineFix, invalid.Error()
			res.Failed = append(res.Failed, l)
		default:
			return res, fmt.Errorf("add staff list, line %d: %w", l.Line, err)
		}
	}
	return res, nil
}
