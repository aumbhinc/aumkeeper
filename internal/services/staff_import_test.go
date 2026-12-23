package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func planFile(t *testing.T, svc *StaffService, key, csv string) (StaffFile, StaffPlan) {
	t.Helper()
	f, err := ReadStaffFile([]byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	p, err := svc.PlanImport(context.Background(), 1, key, f.Rows, false)
	if err != nil {
		t.Fatal(err)
	}
	return f, p
}

// Pay, SSNs and unknown columns never leave the file.
func TestReadStaffFileLeavesPrivateColumnsBehind(t *testing.T) {
	f, p := planFile(t, NewStaffService(&fakeRepo{}), "k", "Staff list\n\nEmployee Name,SSN,Pay Rate,Position,Mobile #,Access\n\"Lopez, Maria\",123-45-6789,99.50,Cook,(555) 123-4567,Owner\n")
	if got := EncodeStaffRows(f.Rows); strings.Contains(got, "6789") || strings.Contains(got, "99.50") || strings.Contains(got, "Owner") {
		t.Fatalf("private columns were read: %s", got)
	}
	if strings.Join(f.Ignored, "|") != "SSN|Pay Rate|Mobile #|Access" && strings.Join(f.Ignored, "|") != "SSN|Pay Rate|Access" {
		t.Fatalf("ignored: %q", f.Ignored)
	}
	s := p.Rows[0].Staff
	if s.FirstName != "Maria" || s.LastName != "Lopez" || s.Role != "Cook" || s.Wage != 0 || p.Add != 1 {
		t.Fatalf("row: %+v", p.Rows[0])
	}
}

func TestReadStaffFileShapes(t *testing.T) {
	for name, c := range map[string]struct {
		csv, want string // names to add, or the start of the problem
		bad       bool
	}{
		"plain list":       {"Ana\nBo Li\n", "Ana|Bo Li", false},
		"first and last":   {"First Name;Last Name\nAna;Diaz\nBo;\n", "Ana Diaz|Bo", false},
		"last only":        {"First,Last\n,Diaz\n", "Diaz", false},
		"suffix":           {"Name\n\"Sam King, Jr.\"\n", "Sam King, Jr.", false},
		"no name heading":  {"Job,Phone\nCook,5551234567\n", "no column is headed", true},
		"headings only":    {"Name,Job\n", "it has headings but no people", true},
		"empty":            {" \n", "the file is empty", true},
		"too many":         {"Name\n" + strings.Repeat("Ana\n", MaxImportStaff+1), "it has more than 500 people", true},
		"over reader rows": {"Name\n" + strings.Repeat("Ana\n", 10_100), "it has more than 10,000 people", true},
		"old Excel":        {"\xD0\xCF\x11\xE0 old", "this is an older Excel file", true},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := ReadStaffFile([]byte(c.csv))
			if c.bad {
				if !strings.HasPrefix(StaffFileProblem(err), c.want) {
					t.Fatalf("problem %q (%v), want %q", StaffFileProblem(err), err, c.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, r := range f.Rows {
				names = append(names, planStaffRow(1, r).Name)
			}
			if got := strings.Join(names, "|"); got != c.want {
				t.Fatalf("names %q, want %q", got, c.want)
			}
		})
	}
}

// A bad detail is left out and said so; the person is still added.
func TestPlanStaffImport(t *testing.T) {
	repo := &fakeRepo{created: []domain.Staff{
		{FirstName: "Cy", Status: StaffActive, EmployeeCode: "A"},
		{FirstName: "Old", Status: StaffInactive, EmployeeCode: "B", Email: "old@example.com"},
	}}
	_, p := planFile(t, NewStaffService(repo), "k", strings.Join([]string{
		"Name,Email,Phone,State,ZIP,Status",
		"Ana,not-an-email,12,TX,1234,Active",
		"Bo,BO@example.com,555-123-4567,texas,78701,",
		"Bo Two,bo@example.com,,,,",
		"cy,,,,,",
		"Old,old@example.com,,,,",
		"Gone,,,,,Terminated",
		",x@example.com,,,,",
		"Dee,,,Bagmati,,",
	}, "\n"))
	want := []struct{ skip, notes string }{
		{"", "Email “not-an-email” left out|Phone “12” left out|ZIP “1234” left out"},
		{"", ""},
		{"Someone on your list has this email", ""},
		{"Already on your staff list", ""},
		{"Someone on your list has this email", ""},
		{"Marked as terminated", ""},
		{"No name on this row", ""},
		{"", "State “Bagmati” left out"},
	}
	for i, w := range want {
		if r := p.Rows[i]; r.Skip != w.skip || strings.Join(r.Notes, "|") != w.notes {
			t.Errorf("row %d (%s): skip %q notes %q", i, r.Name, r.Skip, r.Notes)
		}
	}
	if p.Add != 3 || p.Skip != 5 || p.Same != 1 || p.Rows[0].Staff.State != "Texas" || p.Rows[1].Staff.State != "Texas" {
		t.Fatalf("plan: add %d skip %d same %d, states %q %q", p.Add, p.Skip, p.Same, p.Rows[0].Staff.State, p.Rows[1].Staff.State)
	}
}

func TestImportStaff(t *testing.T) {
	ctx := context.Background()
	repo := &fakeRepo{}
	svc := NewStaffService(repo)
	rows := []StaffFileRow{{Name: "Ana"}, {Name: "Bo"}, {Name: "Ana"}}
	added, _, err := svc.ImportStaff(ctx, 1, "k", rows, false)
	if err != nil || added != 2 {
		t.Fatalf("import: %d, %v", added, err)
	}
	added, p, err := svc.ImportStaff(ctx, 1, "k", rows, false)
	if err != nil || added != 0 || !p.Repeated {
		t.Fatalf("sent twice: %d, %+v, %v", added, p, err)
	}
	if added, _, err = svc.ImportStaff(ctx, 1, "k2", rows, true); err != nil || added != 3 {
		t.Fatalf("same names confirmed: %d, %v", added, err)
	}
	if _, _, err = svc.ImportStaff(ctx, 0, "k", rows, false); !errors.Is(err, ErrNoWorkspace) {
		t.Fatalf("no workspace: %v", err)
	}
	if _, _, err = svc.ImportStaff(ctx, 1, "k", nil, false); !errors.Is(err, ErrStaffFile) {
		t.Fatalf("no rows: %v", err)
	}
	if _, _, err = NewStaffService(&fakeRepo{err: repository.ErrDuplicate}).ImportStaff(ctx, 1, "k", rows, false); !errors.Is(err, repository.ErrDuplicate) {
		t.Fatalf("a lasting conflict must stop, got %v", err)
	}
}
