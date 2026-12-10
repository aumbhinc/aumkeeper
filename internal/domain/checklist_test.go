package domain

import "testing"

func TestChecklistProgress(t *testing.T) {
	c := Checklist{Items: []ChecklistItem{{Done: true}, {}, {Done: true}}}
	if c.DoneCount() != 2 || c.Complete() {
		t.Fatalf("2 of 3: done %d complete %v", c.DoneCount(), c.Complete())
	}
	c.Items[1].Done = true
	if !c.Complete() {
		t.Fatal("all ticked should be complete")
	}
	if (Checklist{}).Complete() {
		t.Fatal("an empty list is never complete")
	}
}

func TestStarterChecklistsFitLimits(t *testing.T) {
	for _, c := range StarterChecklists {
		if c.Name == "" || len(c.Name) > ChecklistNameMax || len(c.Items) == 0 || len(c.Items) > ChecklistItemsMax {
			t.Fatalf("starter %q out of limits", c.Name)
		}
		for _, it := range c.Items {
			if it.Title == "" || len(it.Title) > ChecklistItemMax {
				t.Fatalf("starter item %q out of limits", it.Title)
			}
		}
	}
}
