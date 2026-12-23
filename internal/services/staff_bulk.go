package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"aumkeeper/internal/domain"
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
	// Text is the line again, to correct and send back.
	Text string
}

// StaffListPlan is what adding the list would do. Nothing is saved yet.
type StaffListPlan struct {
	Lines          []StaffLine
	Add, Skip, Fix int
	// Headings is set when the first line named the columns; Ignored are
	// the ones not used.
	Headings bool
	Ignored  []string
}

// StaffListResult is what adding the list did.
type StaffListResult struct {
	Added int
	// Failed holds the lines that were not saved, with the reason. People
	// already on the staff list are not among them.
	Failed []StaffLine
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
func parseStaffList(src []byte) (StaffListPlan, error) {
	var plan StaffListPlan
	text, err := StaffListText(src)
	if err != nil {
		return plan, err
	}
	for i, l := range strings.Split(text, "\n") {
		if strings.Count(text, `"`)%2 == 1 && strings.Count(l, `"`)%2 == 1 {
			return plan, staffListError(fmt.Sprintf("A quotation mark on line %d is never closed. Remove it and check again.", i+1))
		}
	}
	comma, text := staffListComma(text)
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes, r.TrimLeadingSpace = comma, -1, true, comma != '\t'

	var cols []string // what each column holds, when there is a heading row
	for start := true; ; {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return plan, staffListError("The list could not be read. Put one person on each line.")
		}
		line, _ := r.FieldPos(0)
		blank := true
		for i := range rec {
			// A spreadsheet cell can hold a line break.
			rec[i] = strings.TrimSpace(strings.ReplaceAll(rec[i], "\n", " "))
			blank = blank && rec[i] == ""
		}
		if blank {
			continue
		}
		if start {
			start = false
			if cols, plan.Ignored = staffColumns(rec); cols != nil {
				plan.Headings = true
				continue
			}
		}
		if len(plan.Lines) == MaxStaffList {
			return plan, staffListError("Add up to 200 people at a time.")
		}
		l := StaffLine{Line: line}
		if cols != nil {
			l.Staff = staffFromColumns(cols, rec)
			name := strings.Join(strings.Fields(l.Staff.FirstName+" "+l.Staff.MiddleName+" "+l.Staff.LastName), " ")
			rec = []string{name, l.Staff.Role, l.Staff.PhoneNumber, l.Staff.Email}
		} else if l.Staff, err = staffFromFields(rec); err != nil {
			l.Outcome, l.Reason = StaffLineFix, err.Error()
		}
		l.Text = staffLineText(rec)
		plan.Lines = append(plan.Lines, l)
	}
	if len(plan.Lines) == 0 {
		return plan, staffListError("Enter at least one name.")
	}
	return plan, nil
}

func staffLineText(rec []string) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	// The name comes first, so a missing one keeps its place.
	_ = w.Write(append([]string{rec[0]}, slices.DeleteFunc(slices.Clone(rec[1:]), func(v string) bool { return v == "" })...))
	w.Flush()
	return strings.TrimSpace(b.String())
}

// staffColumns reads a heading row and the headings not used, or returns
// nil when rec isn't one. Staff and Employee are also job roles, so they
// name the first column only beside another heading: "Employee, Role" is a
// heading row and "Maria Lopez, Staff" is a person.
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
	if first := strings.ToLower(rec[0]); !named && (first == "staff" || first == "employee") && slices.ContainsFunc(cols, func(c string) bool { return c != "" }) {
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
		case strings.ContainsAny(v, "0123456789") && !strings.ContainsFunc(v, func(r rune) bool {
			return !strings.ContainsRune("0123456789 ()-.+", r)
		}):
			set(&s.PhoneNumber, v, "phone number")
		default:
			set(&s.Role, v, "job role")
		}
	}
	return s, problem
}

// splitName takes the last word as the last name: "Maria del Carmen Lopez"
// is Maria del Carmen, Lopez. "Lopez, Maria" in one cell is the other way
// round. One word is a first name.
func splitName(v string) (first, last string) {
	if l, f, ok := strings.Cut(v, ","); ok && strings.TrimSpace(l) != "" && strings.TrimSpace(f) != "" {
		return strings.TrimSpace(f), strings.TrimSpace(l)
	}
	w := strings.Fields(v)
	if len(w) < 2 {
		return v, ""
	}
	return strings.Join(w[:len(w)-1], " "), w[len(w)-1]
}

// PlanStaffList says what adding the list would do. It saves nothing.
func (s *StaffService) PlanStaffList(ctx context.Context, workspaceID int, src []byte) (StaffListPlan, error) {
	if workspaceID <= 0 {
		return StaffListPlan{}, ErrNoWorkspace
	}
	plan, err := parseStaffList(src)
	if err != nil {
		return StaffListPlan{}, err
	}
	current, err := s.repo.List(ctx, workspaceID)
	if err != nil {
		return StaffListPlan{}, err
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
			if errs := validateStaff(l.Staff); errs != nil {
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
	if err != nil {
		return StaffListResult{}, err
	}
	var res StaffListResult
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
