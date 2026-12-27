package domain

import (
	"strings"
	"testing"
	"time"
)

func TestBulkChangeCheck(t *testing.T) {
	text := BulkField{Key: "role", Max: 10}
	pick := BulkField{Key: "status", Options: []BulkOption{{"active", "Active"}, {"inactive", "Inactive"}}}
	num := BulkField{Key: "days", Number: true, Max: 365}
	for name, c := range map[string]struct {
		f    BulkField
		in   BulkChange
		want string // the value saved, or "!" when refused
	}{
		"text is tidied":        {text, BulkChange{Action: BulkSet, Value: "  Shift \t lead "}, "Shift lead"},
		"blank is not a clear":  {text, BulkChange{Action: BulkSet, Value: "  "}, "!"},
		"clear drops the value": {text, BulkChange{Action: BulkClear, Value: "typed"}, ""},
		"too long":              {text, BulkChange{Action: BulkSet, Value: "eleven char"}, "!"},
		"counted in letters":    {text, BulkChange{Action: BulkSet, Value: strings.Repeat("é", 10)}, strings.Repeat("é", 10)},
		"control characters":    {text, BulkChange{Action: BulkSet, Value: "a\x00b"}, "!"},
		"not text":              {text, BulkChange{Action: BulkSet, Value: "a\xff"}, "!"},
		"listed":                {pick, BulkChange{Action: BulkSet, Value: "inactive"}, "inactive"},
		"not listed":            {pick, BulkChange{Action: BulkSet, Value: "owner"}, "!"},
		"a choice can't clear":  {pick, BulkChange{Action: BulkClear}, "!"},
		"a choice has no find":  {pick, BulkChange{Action: BulkReplace, Find: "active", Value: "x"}, "!"},
		"number":                {num, BulkChange{Action: BulkSet, Value: "007"}, "7"},
		"zero":                  {num, BulkChange{Action: BulkSet, Value: "0"}, "0"},
		"negative":              {num, BulkChange{Action: BulkSet, Value: "-1"}, "!"},
		"over the limit":        {num, BulkChange{Action: BulkSet, Value: "366"}, "!"},
		"a fraction":            {num, BulkChange{Action: BulkSet, Value: "1.5"}, "!"},
		"nothing to find":       {text, BulkChange{Action: BulkReplace, Find: " ", Value: "x"}, "!"},
		"unknown action":        {text, BulkChange{Action: "delete"}, "!"},
	} {
		got, err := c.in.Check(c.f)
		if (err != nil) != (c.want == "!") || err == nil && got.Value != c.want {
			t.Errorf("%s: got %q, %v; want %q", name, got.Value, err, c.want)
		}
	}
}

func TestBulkChangeAfter(t *testing.T) {
	f := BulkField{Key: "role", Max: 12}
	rep := BulkChange{Action: BulkReplace, Find: "Cook", Value: "Line cook"}
	for _, c := range []struct {
		before, after string
		ok            bool
	}{
		{"Cook", "Line cook", true},
		{"cook", "cook", true},         // capitals count
		{"Clerk  2", "Clerk  2", true}, // not found: not even tidied
		{"Head Cook", "", false},       // "Head Line cook" doesn't fit
		{"", "", true},
	} {
		got, ok := rep.After(f, c.before)
		if ok != c.ok || ok && got != c.after {
			t.Errorf("After(%q) = %q, %v", c.before, got, ok)
		}
	}
	if got, ok := (BulkChange{Action: BulkClear}).After(f, "Cook"); got != "" || !ok {
		t.Errorf("clear = %q, %v", got, ok)
	}
}

func TestBulkEditCounts(t *testing.T) {
	now := time.Now()
	e := BulkEdit{Status: BulkPrepared, Selected: 10, Planned: 6, TooLong: 1, CreatedAt: now.Add(-BulkEditFor - time.Second)}
	if e.Same() != 3 || !e.Expired(now) {
		t.Errorf("same %d, expired %v", e.Same(), e.Expired(now))
	}
	if e.Status = BulkApplied; e.Expired(now) {
		t.Error("an applied change can't expire")
	}
}

func TestBulkDateMoveStaysInRange(t *testing.T) {
	f := BulkField{Key: "due", Date: true}
	for _, c := range []struct {
		days, before, want string
		ok                 bool
	}{
		{"+1", "2100-12-30", "2100-12-31", true}, {"+1", "2100-12-31", "2101-01-01", false},
		{"-1", "2000-01-02", "2000-01-01", true}, {"-1", "2000-01-01", "1999-12-31", false},
	} {
		got, ok := BulkChange{Action: BulkSet, Value: c.days}.After(f, c.before)
		if got != c.want || ok != c.ok {
			t.Errorf("%s moved %s = %s, %v", c.before, c.days, got, ok)
		}
	}
}

func TestBulkNames(t *testing.T) {
	got := BulkNames([]BulkPerson{
		{ID: "1", Name: "Ana Diaz", Role: "Cook"}, {ID: "2", Name: "ana diaz", Role: "Clerk"}, // by position
		{ID: "3", Name: "Bo Li", Role: "Clerk", Email: "a@x.test"}, {ID: "4", Name: "Bo Li", Role: "clerk", Email: "b@x.test"}, // by email
		{ID: "5", Name: "Cy", Role: "Clerk"}, {ID: "6", Name: "Cy", Role: "Clerk"}, // by number
		{ID: "7", Name: "Dee", Role: "Clerk"},
	})
	for id, want := range map[string]string{"1": "Ana Diaz (Cook)", "2": "ana diaz (Clerk)", "3": "Bo Li (a@x.test)", "4": "Bo Li (b@x.test)",
		"5": "Cy (staff no. 5)", "6": "Cy (staff no. 6)", "7": "Dee"} {
		if got[id] != want {
			t.Errorf("%s = %q, want %q", id, got[id], want)
		}
	}
}
