package domain

import "time"

// Checklist is a short list of things done every business day, such as
// opening or closing the shop. Ticks reset each day.
type Checklist struct {
	ID      int
	Name    string
	Items   []ChecklistItem
	AddedAt time.Time // zero when not loaded
}

// ChecklistItem is one line of a checklist and, when listed for a day,
// whether it was done that day and by whom.
type ChecklistItem struct {
	ID     int
	Title  string
	Done   bool
	DoneBy string // the name of who ticked it
	DoneAt time.Time
}

// DoneCount is how many items are ticked.
func (c Checklist) DoneCount() int {
	n := 0
	for _, it := range c.Items {
		if it.Done {
			n++
		}
	}
	return n
}

// Complete reports whether every item is ticked (and there is at least one).
func (c Checklist) Complete() bool { return len(c.Items) > 0 && c.DoneCount() == len(c.Items) }

// Checklist limits.
const (
	ChecklistNameMax  = 60
	ChecklistItemMax  = 200
	ChecklistItemsMax = 40
	ChecklistsMax     = 12
)

// StarterChecklists are offered to a business with no checklists yet; the
// owner can edit every line before or after adding one.
var StarterChecklists = []Checklist{
	{Name: "Opening", Items: []ChecklistItem{
		{Title: "Unlock, lights and music on"},
		{Title: "Count the cash drawer"},
		{Title: "Check stock on the shelves and restock gaps"},
		{Title: "Wipe the counter and card reader"},
		{Title: "Flip the sign to Open"},
	}},
	{Name: "Closing", Items: []ChecklistItem{
		{Title: "Count the cash drawer and record it"},
		{Title: "Note anything that ran low"},
		{Title: "Clean the counter and floor"},
		{Title: "Lights off, doors locked"},
	}},
}

// HandoffNoteMax is the longest note a handoff can carry.
const HandoffNoteMax = 280

// Handoff is an unfinished checklist step passed to the next shift until
// someone resolves it.
type Handoff struct {
	ID            int
	ChecklistName string
	ItemTitle     string
	Note          string
	ByName        string // who handed it off
	CreatedAt     time.Time
}
