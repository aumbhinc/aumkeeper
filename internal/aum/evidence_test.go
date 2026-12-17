package aum

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

// Evidence is cut to its limits, never refused, and malformed parts are
// dropped instead of being shown as checked.
func TestCleanEvidence(t *testing.T) {
	if got := CleanEvidence(nil); got != nil {
		t.Errorf("no evidence = %v, want nil", got)
	}
	if got := CleanEvidence([]Evidence{{Check: "  ", Observed: "x"}}); got != nil {
		t.Errorf("evidence without a check = %v, want nil", got)
	}
	long := strings.Repeat("é", 900)
	many := make([]Evidence, MaxEvidence+5)
	for i := range many {
		many[i] = Evidence{Check: "c", Observed: long}
	}
	got := CleanEvidence(many)
	if len(got) != MaxEvidence {
		t.Fatalf("%d items, want %d", len(got), MaxEvidence)
	}
	if n := utf8.RuneCountInString(got[0].Observed); n != maxEvidenceSeen || !utf8.ValidString(got[0].Observed) {
		t.Errorf("observed cut to %d runes (valid %v), want %d", n, utf8.ValidString(got[0].Observed), maxEvidenceSeen)
	}
	src := []string{"product:12", "DROP TABLE", "sale_draft:7", "user:", "x:1:2", "product:-1"}
	for range 30 {
		src = append(src, "product:1")
	}
	got = CleanEvidence([]Evidence{{Check: " read ", Observed: " ok ", Sources: src}})
	if len(got) != 1 || got[0].Check != "read" || got[0].Observed != "ok" {
		t.Fatalf("got %+v", got)
	}
	if s := got[0].Sources; len(s) != maxEvidenceSource || s[0] != "product:12" || s[1] != "sale_draft:7" {
		t.Errorf("sources = %v", s)
	}
	if Source("sale_draft", 42) != "sale_draft:42" {
		t.Errorf("Source = %q", Source("sale_draft", 42))
	}
}

// Outside a run there is nowhere to note evidence, and nothing breaks.
func TestNoteEvidenceOutsideARun(t *testing.T) {
	NoteEvidence(context.Background(), Evidence{Check: "x"})
	l := &evidenceLog{}
	ctx := withEvidence(context.Background(), l)
	NoteEvidence(ctx, Evidence{Check: "a"}, Evidence{Check: ""})
	NoteEvidence(ctx, Evidence{Check: "b", Sources: []string{"product:3"}})
	if got := l.list(); len(got) != 2 || got[0].Check != "a" || got[1].Sources[0] != "product:3" {
		t.Errorf("noted = %+v", got)
	}
}

// A step is shown as verified only when it succeeded with evidence. One
// that ran and reported nothing it checked is shown as such, even though
// the engine accepted its result.
func TestTaskShowsVerifiedOnlyWithEvidence(t *testing.T) {
	ev := []Evidence{{Check: "Sale draft status read", Observed: "draft 3 is pending", Sources: []string{"sale_draft:3"}}}
	for _, c := range []struct {
		name string
		task Task
		want string
	}{
		{"with evidence", Task{Ref: "a", Status: TaskSucceeded, Verified: true, Evidence: ev}, VerificationChecked},
		{"no evidence", Task{Ref: "b", Status: TaskSucceeded, Verified: true}, VerificationNone},
		{"evidence but not accepted", Task{Ref: "c", Status: TaskSucceeded, Evidence: ev}, VerificationNone},
		{"failed", Task{Ref: "d", Status: TaskFailed, Evidence: ev}, VerificationNotDone},
		{"pending", Task{Ref: "e", Status: TaskPending}, VerificationNotDone},
	} {
		if got := c.task.Verification(); got != c.want {
			t.Errorf("%s: Verification = %s, want %s", c.name, got, c.want)
		}
		b, err := json.Marshal(c.task)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatal(err)
		}
		if out["verified"] != (c.want == VerificationChecked) || out["verification"] != c.want || out["ref"] != c.task.Ref {
			t.Errorf("%s: JSON = %s", c.name, b)
		}
		if _, ok := out["evidence"].([]any); !ok {
			t.Errorf("%s: evidence is not a list: %s", c.name, b)
		}
	}
	// A list of tasks marshals the same way, as the handlers send them.
	b, _ := json.Marshal([]Task{{Ref: "z", Status: TaskSucceeded, Verified: true}})
	if !strings.Contains(string(b), `"verified":false`) || !strings.Contains(string(b), `"verification":"nothing_verified"`) {
		t.Errorf("list JSON = %s", b)
	}
}

// reorder_list's evidence names what it compared and the products it found.
func TestReorderEvidence(t *testing.T) {
	out := ReorderListOutput{Total: 2, NoReorderLevel: 1, Products: []ReorderLine{{ProductID: 4}, {ProductID: 9}}}
	ev := CleanEvidence(reorderEvidence(out, 5))
	if len(ev) != 2 || !strings.Contains(ev[0].Check, "5 active products") || !strings.HasPrefix(ev[0].Observed, "2 ") ||
		strings.Join(ev[0].Sources, ",") != "product:4,product:9" || !strings.HasPrefix(ev[1].Observed, "1,") {
		t.Errorf("evidence = %+v", ev)
	}
	var lines []ReorderLine
	for i := range 30 {
		lines = append(lines, ReorderLine{ProductID: i + 1})
	}
	ev = reorderEvidence(ReorderListOutput{Total: 30, Products: lines}, 30)
	if len(ev) != 1 || len(ev[0].Sources) != maxEvidenceSource || !strings.Contains(ev[0].Observed, "first 20") {
		t.Errorf("long list evidence = %+v", ev)
	}
}
