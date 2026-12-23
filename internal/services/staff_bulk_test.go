package services

import (
	"context"
	"errors"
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
		"pasted from a spreadsheet": {"Name\tRole\tPhone\nLee, Ann\tCashier\t\n", []person{{"Lee,", "Ann", "Cashier", "", ""}}},
		"semicolons":                {"Maria Lopez;Cook\n", []person{{"Maria", "Lopez", "Cook", "", ""}}},
	} {
		got, err := parseStaffList([]byte(c.src))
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
		"empty": " \n\n", "headings only": "Name,Role\n", "binary": "PK\x03\x04\x00", "too many": strings.Repeat("A B\n", MaxStaffList+1),
		"too large": strings.Repeat("a", MaxStaffListBytes+1),
	} {
		if _, err := parseStaffList([]byte(src)); !errors.Is(err, ErrStaffList) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Two people run together on one line are not saved as one.
	if got, _ := parseStaffList([]byte("Maria, 555-123-4567, Jose, 555-123-4568")); got[0].Outcome != StaffLineFix {
		t.Errorf("two phones: %+v", got[0])
	}
}

func TestStaffListPlanAndAdd(t *testing.T) {
	ctx := context.Background()
	repo := &fakeRepo{created: []domain.Staff{{ID: 1, WorkspaceID: 1, FirstName: "Jane", LastName: "Doe", Email: "jane@example.com"}}}
	svc := NewStaffService(repo)
	src := []byte("jane  doe\nJ. Doe, JANE@example.com\nMaria Lopez, Cook\nmaria lopez\nJose, 12\nAna")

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
	if err != nil || res.Added != 2 || len(res.Failed) != 0 || len(repo.created) != 3 {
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
