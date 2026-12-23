package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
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
}

// StaffListPlan is what adding the list would do. Nothing is saved yet.
type StaffListPlan struct {
	Lines          []StaffLine
	Add, Skip, Fix int
}

// StaffListResult is what adding the list did.
type StaffListResult struct {
	Added int
	// Failed holds the lines that could not be saved, with the reason.
	Failed []StaffLine
}

// staffHeadings are the column names a spreadsheet's first row may use.
var staffHeadings = map[string]string{
	"name": "name", "full name": "name", "employee": "name", "employee name": "name", "staff": "name", "staff name": "name",
	"first name": "first", "first": "first", "last name": "last", "last": "last", "surname": "last",
	"role": "role", "job": "role", "job role": "role", "job title": "role", "title": "role", "position": "role",
	"phone": "phone", "phone number": "phone", "mobile": "phone", "cell": "phone", "cell phone": "phone",
	"email": "email", "e-mail": "email", "email address": "email",
}

// parseStaffList reads one person per line. Without a heading row the name
// comes first, and an email, a phone number and a job role may follow in
// any order. With one, its columns are used and the others are ignored.
func parseStaffList(src []byte) ([]StaffLine, error) {
	src = bytes.TrimPrefix(src, []byte{0xEF, 0xBB, 0xBF})
	if len(src) > MaxStaffListBytes {
		return nil, staffListError("The list is too large. Add up to 200 people at a time.")
	}
	if !utf8.Valid(src) || bytes.IndexByte(src, 0) >= 0 {
		return nil, staffListError("That file is not a text list. Save the spreadsheet as CSV, or paste the names.")
	}
	r := csv.NewReader(bytes.NewReader(src))
	r.FieldsPerRecord, r.LazyQuotes, r.TrimLeadingSpace = -1, true, true
	first, _, _ := bytes.Cut(src, []byte("\n"))
	switch {
	case bytes.IndexByte(src, '\t') >= 0: // pasted from a spreadsheet
		r.Comma, r.TrimLeadingSpace = '\t', false
	case bytes.IndexByte(first, ';') >= 0 && bytes.IndexByte(first, ',') < 0:
		r.Comma = ';'
	}

	var out []StaffLine
	var cols []string // the heading of each column, when there is a heading row
	for start := true; ; start = false {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, staffListError("The list could not be read. Put one person on each line.")
		}
		line, _ := r.FieldPos(0)
		blank := true
		for i := range rec {
			rec[i] = strings.TrimSpace(rec[i])
			blank = blank && rec[i] == ""
		}
		if start {
			if cols = staffColumns(rec); cols != nil {
				continue
			}
		}
		if blank {
			continue
		}
		if len(out) == MaxStaffList {
			return nil, staffListError("Add up to 200 people at a time.")
		}
		l := StaffLine{Line: line}
		if cols != nil {
			l.Staff = staffFromColumns(cols, rec)
		} else if l.Staff, err = staffFromFields(rec); err != nil {
			l.Outcome, l.Reason = StaffLineFix, err.Error()
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, staffListError("Enter at least one name.")
	}
	return out, nil
}

// staffColumns reads a heading row, or returns nil when rec isn't one. It
// must name the name column and hold nothing that looks like a person.
func staffColumns(rec []string) []string {
	cols, named := make([]string, len(rec)), false
	for i, h := range rec {
		cols[i] = staffHeadings[strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(h, "_", " ")), " "))]
		named = named || cols[i] == "name" || cols[i] == "first"
	}
	if !named {
		return nil
	}
	return cols
}

func staffFromColumns(cols, rec []string) domain.Staff {
	var s domain.Staff
	for i, v := range rec {
		if i >= len(cols) || v == "" {
			continue
		}
		switch cols[i] {
		case "name":
			s.FirstName, s.LastName = splitName(v)
		case "first":
			s.FirstName = v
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
// is Maria del Carmen, Lopez. One word is a first name.
func splitName(v string) (first, last string) {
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
	lines, err := parseStaffList(src)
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

	plan := StaffListPlan{Lines: lines}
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
