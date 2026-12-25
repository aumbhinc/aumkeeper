package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

func TestParseStaffList(t *testing.T) {
	type person struct{ first, last, role, phone, email string }
	for name, c := range map[string]struct {
		src  string
		want []person
	}{
		"names only": {"Maria Lopez\r\n\r\nJose\n", []person{{"Maria", "Lopez", "", "", ""}, {"Jose", "", "", "", ""}}},
		"any order": {"Maria del Carmen Lopez, 555-123-4567, Cook, maria@example.com\nJose, jose@example.com",
			[]person{{"Maria del Carmen", "Lopez", "Cook", "555-123-4567", "maria@example.com"}, {"Jose", "", "", "", "jose@example.com"}}},
		"headings": {"\ufeffPhone,First Name,Last Name,Hire date,Job_Title\n555-123-4567,Maria,Lopez,2024-01-02,Cook\n",
			[]person{{"Maria", "Lopez", "Cook", "555-123-4567", ""}}},
		"pasted from a spreadsheet": {"Name\tRole\tPhone\nLee, Ann\tCashier\t\n", []person{{"Ann", "Lee", "Cashier", "", ""}}},
		// From review: each of these saved the wrong person or lost one.
		"a role that is also a heading": {"Maria Lopez, Staff\nJose Diaz, Cook", []person{{"Maria", "Lopez", "Staff", "", ""}, {"Jose", "Diaz", "Cook", "", ""}}},
		"employee as a heading":         {"Employee,Role,Phone,Mobile\nMaria Lopez,Cook,555-123-4567,555-123-4568", []person{{"Maria", "Lopez", "Cook", "555-123-4567", ""}}},
		"a nickname":                    {"Maria \"Mia\" Lopez", []person{{"Maria \"Mia\"", "Lopez", "", "", ""}}},
		"an employee":                   {"Maria Lopez, Employee", []person{{"Maria", "Lopez", "Employee", "", ""}}},
		"quoted last name first":        {"\"Lopez, Maria\", Cook", []person{{"Maria", "Lopez", "Cook", "", ""}}},
		"a stray tab":                   {"Maria\tLopez, Cook, 555-123-4567\nJose\nAna", []person{{"Maria", "Lopez", "Cook", "555-123-4567", ""}, {"Jose", "", "", "", ""}, {"Ana", "", "", "", ""}}},
		"old Mac line ends":             {"Maria\rJose\r", []person{{"Maria", "", "", "", ""}, {"Jose", "", "", "", ""}}},
		"Excel on Windows":              {"Jos\xe9 N\xfa\xf1ez, Cook\nPat O\x92Neil", []person{{"José", "Núñez", "Cook", "", ""}, {"Pat", "O'Neil", "", "", ""}}},
		"blank cells before headings":   {",,\nFull Name,Phone #,Pay\nMaria Lopez,555-123-4567,15\n", []person{{"Maria", "Lopez", "", "555-123-4567", ""}}},
		"a suffix":                      {"\"Sam King, Jr.\"\nAl Lee, sr, Cook\nBo Diaz III\n\"Lopez, Ana, II\"\n\"Ray, Cy IV\"", []person{{"Sam", "King, Jr.", "", "", ""}, {"Al", "Lee, sr", "Cook", "", ""}, {"Bo", "Diaz III", "", "", ""}, {"Ana", "Lopez, II", "", "", ""}, {"Cy", "Ray IV", "", "", ""}}},
		"a suffix under a heading":      {"Name,Job\n\"Sam King, Jr.\",Cook", []person{{"Sam", "King, Jr.", "Cook", "", ""}}},
		"semicolons":                    {"Maria Lopez;Cook\n", []person{{"Maria", "Lopez", "Cook", "", ""}}},
	} {
		plan, err := parseStaffList([]byte(c.src))
		got := plan.Lines
		if err != nil || len(got) != len(c.want) {
			t.Errorf("%s: %+v %v", name, got, err)
			continue
		}
		for i, w := range c.want {
			s := got[i].Staff
			if (person{s.FirstName, s.LastName, s.Role, s.PhoneNumber, s.Email}) != w || got[i].Outcome != "" {
				t.Errorf("%s line %d: %+v, want %+v", name, got[i].Line, got[i], w)
			}
		}
	}
	for name, src := range map[string]string{
		"empty": " \n\n", "headings only": "Name,Role\n", "binary": "PK\x03\x04\x00", "open quote at the end": "Jose\n\"Maria Lopez, Cook", "open quote": "\"Maria\nJose\n", "unreadable letters": "Jos\x8e", "too many": strings.Repeat("A B\n", MaxStaffList+1),
		"too large": strings.Repeat("a", MaxStaffListBytes+1),
	} {
		if _, err := parseStaffList([]byte(src)); !errors.Is(err, ErrStaffList) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Two people run together on one line are not saved as one.
	if got, _ := parseStaffList([]byte("Maria, 555-123-4567, Jose, 555-123-4568")); got.Lines[0].Outcome != StaffLineFix {
		t.Errorf("two phones: %+v", got.Lines[0])
	} else if got.Lines[0].Text != "Maria,555-123-4567,Jose,555-123-4568" {
		t.Errorf("the line to correct lost something: %q", got.Lines[0].Text)
	}
	if got, _ := parseStaffList([]byte(",Cook,555-123-4567")); got.Lines[0].Text != ",Cook,555-123-4567" {
		t.Errorf("a missing name lost its place: %q", got.Lines[0].Text)
	}
	if got, _ := parseStaffList([]byte("Name,Pay\nMaria,15")); !got.Headings || strings.Join(got.Ignored, ",") != "Pay" {
		t.Errorf("headings: %+v", got)
	}
}

func TestStaffListPlanAndAdd(t *testing.T) {
	ctx := context.Background()
	repo := &fakeRepo{created: []domain.Staff{{ID: 1, WorkspaceID: 1, FirstName: "Jane", LastName: "Doe", Email: "jane@example.com"}}}
	svc := NewStaffService(repo)
	src := []byte("jane  doe\nJ. Doe, JANE@example.com\nMaria Lopez, Cook\nmaria lopez\nJose, 555-123-4567, 555-123-4568\nAna")

	plan, err := svc.PlanStaffList(ctx, 1, src)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range plan.Lines {
		got = append(got, l.Outcome)
	}
	if want := "skip skip add skip fix add"; strings.Join(got, " ") != want || plan.Add != 2 || plan.Skip != 3 || plan.Fix != 1 {
		t.Fatalf("plan %q %+v", got, plan)
	}
	if len(repo.created) != 1 {
		t.Fatal("a preview must save nothing")
	}

	res, err := svc.AddStaffList(ctx, 1, src, "0123456789abcdef")
	if err != nil || res.Added != 2 || len(res.Failed) != 1 || res.Failed[0].Text != "Jose,555-123-4567,555-123-4568" || len(repo.created) != 3 {
		t.Fatalf("add: %+v %v, %d saved", res, err, len(repo.created))
	}
	if a, b := repo.created[1].RequestKey, repo.created[2].RequestKey; a == "" || a == b {
		t.Errorf("each line needs its own key: %q %q", a, b)
	}
	if res, err := svc.AddStaffList(ctx, 1, src, "0123456789abcdef"); err != nil || res.Added != 0 {
		t.Errorf("again: %+v %v", res, err)
	}
	if _, err := svc.PlanStaffList(ctx, 0, src); !errors.Is(err, ErrNoWorkspace) {
		t.Errorf("no workspace: %v", err)
	}
}

// Social Security numbers and columns that aren't used never come back, on
// the check or with an error (#1397). Every number here is made up.
func TestStaffListKeepsPrivateNumbersOut(t *testing.T) {
	tooMany := strings.Repeat("Ana,000-12-3456,000123456,19.25\n", MaxStaffList+1)
	for name, c := range map[string]struct {
		src, text string // text is what is sent back
		removed   bool
		bad       bool
	}{
		"unused columns": {src: "Name,SSN,Pay,Phone\nAna,000-12-3456,19.25,555-123-4567\n\nBo,000123456,19.25,\n",
			text: "Name,Phone\nAna,555-123-4567\n\nBo\n"},
		"a column with no heading":       {src: "Name,,Job\nAna,000123456,Cook,000-12-3456\n", text: "Name,Job\nAna,Cook\n"},
		"under the wrong heading":        {src: "Name,Phone\nAna 000-12-3456,000123456\n", text: "Name,Phone\nAna\n", removed: true},
		"no headings":                    {src: "Ana,000-12-3456\nBo,000 12 3456,Cook\nCy,000123456\n", text: "Ana\nBo,,Cook\nCy\n", removed: true},
		"the number first":               {src: "000-12-3456,Ana Diaz,Cook\n", text: "Ana Diaz,Cook\n", removed: true},
		"only a number on a line":        {src: "000-12-3456\nAna\n", text: "\nAna\n", removed: true},
		"tabs":                           {src: "Name\tSSN\nAna\t000123456\n", text: "Name\nAna\n"},
		"a semicolon in the name":        {src: "Ana;B\t000123456\nBo\t1\n", text: "Ana;B,\nBo,1\n", removed: true},
		"split over two lines":           {src: "Ana,\"000-12-\n3456\"\nBo", removed: true, bad: true},
		"nothing private":                {src: "Ana,  Cook\r\n\r\nBo", text: "Ana,  Cook\n\nBo"},
		"error: too many":                {src: "Name,SSN,Other,Pay\n" + tooMany, text: "Name\n" + strings.Repeat("Ana\n", MaxStaffList+1), bad: true},
		"error: nobody":                  {src: "Name,SSN\n,000-12-3456\n", text: "Name\n", bad: true},
		"error: open quote":              {src: "\"Ana,000-12-3456\nBo,000123456,Cook", text: "\"Ana,\nBo,,Cook", removed: true, bad: true},
		"error: open quote, headings":    {src: "Name,SSN,Pay\n\"Ana,000123456,19.25\n", bad: true},
		"error: open quote in a heading": {src: "\"Name,SSN,Pay\nAna,000123456,19.25\n", bad: true},
		"error: unreadable letters":      {src: "Name,SSN\nJos\x8e,000-12-3456", bad: true},
		"error: too large":               {src: strings.Repeat("Ana,000-12-3456\n", 5000), bad: true},
	} {
		plan, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(c.src))
		if plan.Text != c.text || plan.Removed != c.removed || (err != nil) != c.bad {
			t.Errorf("%s: text %q removed %v err %v", name, plan.Text, plan.Removed, err)
		}
		if out := fmt.Sprintf("%+v %v", plan, err); strings.Contains(out, "3456") || strings.Contains(out, "19.25") {
			t.Errorf("%s: a private number is in the result: %s", name, out)
		}
		if text, removed := StaffListShown([]byte(c.src)); text != c.text || removed != c.removed {
			t.Errorf("%s: shown %q %v", name, text, removed)
		}
		if err != nil {
			continue
		}
		// What was sent back means the same people on the same lines.
		again, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(plan.Text))
		if err != nil || again.Removed || again.Text != plan.Text || len(again.Lines) != len(plan.Lines) {
			t.Errorf("%s again: %+v %v", name, again, err)
			continue
		}
		for i, l := range again.Lines {
			if was := plan.Lines[i]; l.Line != was.Line || l.Staff != was.Staff || l.Outcome != was.Outcome {
				t.Errorf("%s again, line %d: %+v, was %+v", name, l.Line, l, was)
			}
		}
	}

	// Nothing saved has one either, and a database error doesn't return it.
	repo := &fakeRepo{}
	src := []byte("Ana Diaz 000-12-3456, Cook 000 12 3456, 000123456, ana.000-12-3456@example.com")
	if res, err := NewStaffService(repo).AddStaffList(context.Background(), 1, src, "0123456789abcdef"); err != nil || res.Added != 1 || !res.Removed {
		t.Fatalf("add: %+v %v", res, err)
	}
	if s := repo.created[0]; s.FirstName != "Ana" || s.LastName != "Diaz" || s.Role != "Cook" || s.PhoneNumber != "" || s.Email != "" {
		t.Errorf("saved %+v", s)
	}
	if res, err := NewStaffService(&fakeRepo{err: errors.New("down")}).AddStaffList(context.Background(), 1, src, ""); err == nil || strings.Contains(fmt.Sprint(res, err), "3456") {
		t.Errorf("database error: %+v %v", res, err)
	}
}

// Members see names and job roles, so pay must never be saved as either.
func TestStaffListKeepsPayOut(t *testing.T) {
	for src, want := range map[string]string{ // name|role, or fix
		"Ana\t$15.00\nBo\t$16.00":                    "Ana|",
		"Employee,Rate\nAna,$15.00":                  "Ana|",
		"Staff Member,Hourly\nAna,$15":               "Ana|",
		"Employee,Pay rate,SSN\nAna,$19,000-12-3456": "Ana|",
		"Name,Role\nAna,Cook $15":                    "Ana|",
		"Ana,15/hr":                                  "Ana|",
		"Ana, 18 an hour":                            "Ana|",
		"Ana, 15.50 per hour, Cook":                  "Ana|Cook",
		"Ana, Cook, $15":                             "Ana|Cook",
		"Ana, USD 15":                                "Ana|",
		"Ana, €15":                                   "Ana|",
		"Ana, 30k":                                   "Ana|",
		"Ana, hourly: 15":                            "Ana|",
		"Maria Lopez,Cashier 15.50":                  "Maria Lopez|",
		"Name,Role\nMaria Lopez,17.25":               "Maria Lopez|",
		"Ana, Cook, 1,500.00":                        "Ana|Cook",
		"Ana, Level 3 cook":                          "Ana|Level 3 cook",
		"Ana, 24/7 security":                         "Ana|24/7 security",
		"Ana - $18/hr":                               "fix",
		"Ana 18.50":                                  "fix",
		"Ana 00012-3456 19.50":                       "fix",
		"Ana, Class 2 driver":                        "Ana|Class 2 driver",
		"Ana, Shift 3 lead":                          "Ana|Shift 3 lead",
		"Ana, Hourly cook":                           "Ana|Hourly cook",
		"Maria Lopez, Team Member\nBo, Cook":         "Maria Lopez|Team Member",
	} {
		plan, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(src))
		if err != nil {
			t.Errorf("%q: %v", src, err)
			continue
		}
		l := plan.Lines[0]
		got := strings.TrimSpace(l.Staff.FirstName+" "+l.Staff.LastName) + "|" + l.Staff.Role
		if l.Outcome == StaffLineFix {
			got = "fix"
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", src, got, want)
		}
		if strings.Contains(strings.Join(l.Notes, " ")+l.Reason, "15") || strings.Contains(l.Text+plan.Text, "3456") {
			t.Errorf("%q: a private number came back: %+v", src, l)
		}
	}
}

func TestDropSSN(t *testing.T) {
	for in, want := range map[string]string{
		"000-12-3456": "", "000 12 3456": "", "000.12.3456": "", "000 - 12 - 3456": "", "000\u00a012\u00a03456": "",
		"000\u201312\u20133456": "", "000123456": "", "00012-3456": "", "XXX-XX-3456": "", "***-**-3456": "",
		"00123456": "", "SSN: 000-12-3456": "", "Ana Lee (SSN 000123456)": "Ana Lee", "Ana 000-12-3456 Lee": "Ana Lee",
		"000-12-3456 000-12-3457": "", "ana@example.com 000123456": "ana@example.com", "x000-12-3456@example.com": "",
		"Ana 000 123456": "Ana", "Ana 00012-3456 19.50": "Ana 19.50", "19.50 000 12 3456 Ana": "19.50 Ana", "Ana 000 123456 19": "Ana 19", "Ana 00012-3456": "Ana", "Ana 000--12--3456": "Ana", "000:12:3456": "", "Ana (000) 12-3456": "Ana",
		"000\uff0d12\uff0d3456": "", "000-\u200b12-\u200b3456": "", "000\u00ad12\u00ad3456": "", "000\u204312\ufe633456": "",
		"\uff10\uff10\uff10-\uff11\uff12-\uff13\uff14\uff15\uff16": "", "ana@example.com/000123456": "ana@example.com",
	} {
		if got, found := dropSSN(in); got != want || !found {
			t.Errorf("dropSSN(%q) = %q %v, want %q", in, got, found, want)
		}
	}
	for _, keep := range []string{"", "Ana Lee", "555-123-4567", "(555) 123-4567", "+1 555 123 4567", "5551234567", "15551234567",
		"555 123 4567", "123-4567", "12", "123456789@example.com", "Cook, nights", "Alex Knox", "Class 2 driver",
		"+44 20 7946 0958", "Ana 2nd", "Ana 555-123-4567", "Shift 2, 555-123-4567", "2026-12-24", "St. Rose, LA 70087"} {
		if got, found := dropSSN(keep); got != keep || found {
			t.Errorf("dropSSN(%q) = %q %v", keep, got, found)
		}
	}
}

// A detail that can't be used is left out and said so; the person is added.
func TestStaffListLeavesOutBadDetails(t *testing.T) {
	repo := &fakeRepo{}
	svc := NewStaffService(repo)
	src := []byte("Ana, 12, ana@\nBo, " + strings.Repeat("a", 101) + ", 555-123-4567\nCy, cy@example.com\nD\u202eee")
	plan, err := svc.PlanStaffList(context.Background(), 1, src)
	if err != nil || plan.Add != 3 || plan.Fix != 1 {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	for i, want := range [][]string{{"Phone number left out", "Email left out"}, {"Job role left out"}, {}, {}} {
		notes := plan.Lines[i].Notes
		if len(notes) != len(want) {
			t.Errorf("line %d notes: %q", i+1, notes)
			continue
		}
		for j, w := range want {
			if !strings.HasPrefix(notes[j], w) {
				t.Errorf("line %d note %q, want %q", i+1, notes[j], w)
			}
		}
	}
	res, err := svc.AddStaffList(context.Background(), 1, src, "0123456789abcdef")
	if err != nil || res.Added != 3 || len(res.Failed) != 1 {
		t.Fatalf("add: %+v %v", res, err)
	}
	if a, b := repo.created[0], repo.created[1]; a.FirstName != "Ana" || a.PhoneNumber != "" || a.Email != "" || b.Role != "" || b.PhoneNumber != "555-123-4567" {
		t.Errorf("saved %+v and %+v", a, b)
	}
}

// A quotation mark that isn't closed on its own line refuses the list and
// names the line. Read on from there, people run together or vanish (review
// of #1610).
func TestStaffListRefusesBadlyClosedQuotes(t *testing.T) {
	for name, c := range map[string]struct {
		src  string
		line int
	}{
		"review, a file":            {"Name,Job\nAna,Cook\n\"Bo,Cook\nCy,Cook\n\"Dee,Cashier\nEd,Cook", 3},
		"review, typed":             {"Ana\n\"Bo\nCy\n\"Dee\nEd", 2},
		"a value on two lines":      {"Ana\n\"Bo\nCy\"\nDee", 2},
		"a cell on two lines":       {"Maria Lopez,\"Cook,\nnights\"\nJose", 1},
		"after a comma":             {"Ana\nBo, \"Cook\nCy, Cook\"", 2},
		"after a no-break space":    {"Ana\n\u00a0\"Bo\nCy\n\u00a0\"Dee\nEd", 2},
		"tabs":                      {"Ana\tCook\n\"Bo\tCook\nCy\t\"Cook\n", 2},
		"a nickname first":          {"Jose\n\"Annie\" Lopez, Cook", 2},
		"text after the close":      {"\"Ana\" Lee\nBo", 1},
		"never closed, one of many": {"Ana\nBo\n\"Cy", 3},
	} {
		repo := &fakeRepo{}
		res, err := NewStaffService(repo).AddStaffList(context.Background(), 1, []byte(c.src), "0123456789abcdef")
		if !errors.Is(err, ErrStaffList) || !strings.Contains(fmt.Sprint(err), fmt.Sprintf("Line %d ", c.line)) {
			t.Errorf("%s: %v, want line %d refused", name, err, c.line)
		}
		if res.Added != 0 || len(repo.created) != 0 {
			t.Errorf("%s: %d saved", name, len(repo.created))
		}
		if res.Text == "" {
			t.Errorf("%s: the list was not sent back to correct", name)
		}
	}
	// A mark inside a name is part of it, and a properly closed value is read.
	for src, want := range map[string]string{
		"O\"Brien":                                     "O\"Brien",
		"Pat O\"Brien, Cook\nBo":                       "Pat O\"Brien|Bo",
		"Ana \"Annie\" Lopez":                          "Ana \"Annie\" Lopez",
		"Ana \"Annie\" Lopez\nBo":                      "Ana \"Annie\" Lopez|Bo",
		"\"Lopez, Ana\", Cook\nBo":                     "Ana Lopez|Bo",
		"\"Ana \"\"A\"\" Lee\"\nBo":                    "Ana \"A\" Lee|Bo",
		"Name,Job\n\"Ana Lee\" ,\"Cook, nights\"\nBo,": "Ana Lee|Bo",
	} {
		plan, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(src))
		var got []string
		for _, l := range plan.Lines {
			got = append(got, strings.TrimSpace(l.Staff.FirstName+" "+l.Staff.LastName))
		}
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("%q: %q %v, want %q", src, strings.Join(got, "|"), err, want)
		}
	}
}

// Excel stores $18.50 as the number 18.5. A job role that is only a number
// is left out, since every member sees roles (review of #1610).
func TestStaffListLeavesOutNumberOnlyRoles(t *testing.T) {
	for _, role := range []string{"18.5", "18.50", "$18.50", "18,50", "18", "$ 18", "1,500", "18-20", "18/19", "#18.5", "१८.५"} {
		for _, src := range []string{"Name,Title\nAna,\"" + role + "\"", "Name,Job,Phone\nAna,\"" + role + "\",555-123-4567"} {
			plan, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(src))
			if err != nil || len(plan.Lines) != 1 || plan.Add != 1 {
				t.Errorf("%q: %+v %v", src, plan, err)
				continue
			}
			if l := plan.Lines[0]; l.Staff.Role != "" || len(l.Notes) == 0 || strings.Contains(l.Text, role) {
				t.Errorf("%q: role %q, notes %q, line %q", src, l.Staff.Role, l.Notes, l.Text)
			}
		}
	}
	for _, role := range []string{"Shift 2 lead", "Cook 2", "2nd cook", "Level 3 cook", "24/7 security"} {
		for _, src := range []string{"Name,Title\nAna," + role, "Ana, " + role} {
			plan, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(src))
			if err != nil || len(plan.Lines) != 1 || plan.Lines[0].Staff.Role != role {
				t.Errorf("%q: %+v %v", src, plan, err)
			}
		}
	}
	// Without headings a plain number is still a phone number, and 18/19 is not a role.
	for src, phone := range map[string]string{"Ana, 555-123-4567": "555-123-4567", "Ana, 18/19": ""} {
		plan, err := NewStaffService(&fakeRepo{}).PlanStaffList(context.Background(), 1, []byte(src))
		if err != nil || plan.Lines[0].Staff.PhoneNumber != phone || plan.Lines[0].Staff.Role != "" {
			t.Errorf("%q: %+v %v", src, plan, err)
		}
	}
}
