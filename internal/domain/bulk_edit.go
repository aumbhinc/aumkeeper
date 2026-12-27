package domain

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Bulk edits (#1708): one change to many existing records. This file has the
// rules of a change; which records can be changed is in
// repository.BulkKinds.

const (
	// BulkEditMax is how many records one bulk edit can change.
	BulkEditMax = 10000
	// BulkEditFor is how long a prepared change can still be applied.
	BulkEditFor = 24 * time.Hour
	// bulkTextMax fits bulk_edits.find_text and new_value.
	bulkTextMax = 200
)

// What a bulk edit does to a field.
const (
	BulkSet     = "set"     // the same value for every record
	BulkClear   = "clear"   // empty the field
	BulkReplace = "replace" // replace some text inside the field
)

// How far a bulk edit has come.
const (
	BulkPrepared = "prepared" // checked by nobody yet; nothing has changed
	BulkApplied  = "applied"
	BulkUndone   = "undone"
)

// What happened to one record of a bulk edit.
const (
	BulkChangePrepared = "prepared"
	BulkChangeApplied  = "applied"
	BulkChangeLeft     = "left" // had changed, or was gone, when applying
	BulkChangeUndone   = "undone"
	BulkChangeUndoLeft = "undo_left" // had changed, or was gone, when undoing
)

// BulkInputError is a problem with what was typed or ticked, in words for
// the page.
type BulkInputError string

func (e BulkInputError) Error() string { return string(e) }

var (
	ErrBulkExpired  = errors.New("this change was prepared too long ago")
	ErrBulkNotReady = errors.New("this change can't be undone")
)

// BulkOption is one value of a field with fixed values.
type BulkOption struct{ Value, Label string }

// BulkField is one field that can be changed in bulk. With Options it takes
// one of those, with Number a whole number up to Max, otherwise text of up
// to Max characters.
type BulkField struct {
	Key, Label string
	Options    []BulkOption
	Number     bool
	Max        int
	// People takes one of the business's active staff. The options are read
	// from its staff list, and Names has everyone's, for values on file.
	People bool
	Names  map[string]string
	// Date takes a day (2026-12-31), or a move by days (+7 or -1).
	Date bool
	// Optional means the field can be empty.
	Optional bool
}

// BulkNobody is chosen to empty a People field.
const BulkNobody = "nobody"

// bulkMove reads "+7" or "-1", the days a date moves by.
func bulkMove(v string) (days int, ok bool) {
	if len(v) < 2 || v[0] != '+' && v[0] != '-' {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	return n, err == nil && n != 0 && n >= -365 && n <= 365
}

// Moves reports whether the change moves dates by days.
func (c BulkChange) Moves(f BulkField) (days int, ok bool) {
	if !f.Date || c.Action != BulkSet {
		return 0, false
	}
	return bulkMove(c.Value)
}

// Text reports whether the field is free text, which can also be cleared
// and searched.
func (f BulkField) Text() bool { return len(f.Options) == 0 && !f.Number && !f.People && !f.Date }

// Shown is a stored value in words for the page.
func (f BulkField) Shown(v string) string {
	if n := f.Names[v]; n != "" {
		return n
	}
	if f.Date {
		if d, err := time.Parse(time.DateOnly, v); err == nil {
			return d.Format("Mon, Jan 2, 2006")
		}
	}
	for _, o := range f.Options {
		if o.Value == v {
			return o.Label
		}
	}
	return v
}

// BulkChange is what to do to the field of every chosen record.
type BulkChange struct{ Action, Find, Value string }

func tidyBulk(s string) string { return strings.Join(strings.Fields(s), " ") }

// Check tidies the change and refuses one that can't be used on f.
func (c BulkChange) Check(f BulkField) (BulkChange, error) {
	for _, s := range []string{c.Find, c.Value} {
		if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && !unicode.IsSpace(r) }) {
			return c, BulkInputError("That text has characters that can't be saved. Type it again.")
		}
	}
	if f.People && c.Value == BulkNobody {
		c.Action = BulkClear
	}
	switch c.Action {
	case BulkSet:
		c.Find, c.Value = "", tidyBulk(c.Value)
		if c.Value == "" {
			if f.Text() {
				return c, BulkInputError("Enter the new value. To empty the field, choose Clear.")
			}
			return c, BulkInputError("Choose the new value.")
		}
		if (len(f.Options) > 0 || f.People) && !slices.ContainsFunc(f.Options, func(o BulkOption) bool { return o.Value == c.Value }) {
			return c, BulkInputError("Choose one of the listed values.")
		}
		if f.Date && c.Value != "" {
			if _, move := bulkMove(c.Value); !move {
				if strings.ContainsAny(c.Value[:1], "+-") {
					return c, BulkInputError("Enter from 1 to 365 days.")
				}
				if d, err := time.Parse(time.DateOnly, c.Value); err != nil || !bulkYear(d) {
					return c, BulkInputError("Choose a date.")
				}
			}
		}
		if f.Number {
			n, err := strconv.Atoi(c.Value)
			if err != nil || n < 0 || n > f.Max {
				return c, BulkInputError("Enter a whole number from 0 to " + strconv.Itoa(f.Max) + ".")
			}
			c.Value = strconv.Itoa(n)
		}
	case BulkClear:
		if !f.Text() && !f.Optional {
			return c, BulkInputError("This field always needs a value.")
		}
		c.Find, c.Value = "", ""
	case BulkReplace:
		if !f.Text() {
			return c, BulkInputError("Find and replace works on text only.")
		}
		// Spaces at either end can be meant, so neither text is trimmed.
		if strings.TrimSpace(c.Find) == "" {
			return c, BulkInputError("Enter the text to find.")
		}
	default:
		return c, BulkInputError("Choose what to do.")
	}
	limit := bulkTextMax
	if f.Text() {
		limit = min(limit, f.Max)
	}
	if utf8.RuneCountInString(c.Value) > limit || utf8.RuneCountInString(c.Find) > bulkTextMax {
		return c, BulkInputError("Keep this under " + strconv.Itoa(limit) + " characters.")
	}
	return c, nil
}

// After returns what a checked change makes of a value. ok is false when the
// result is too long for the field, and the record must be left as it is.
func (c BulkChange) After(f BulkField, before string) (after string, ok bool) {
	if days, move := c.Moves(f); move {
		d, err := time.Parse(time.DateOnly, before)
		if err != nil {
			return before, true // nothing to move
		}
		d = d.AddDate(0, 0, days)
		return d.Format(time.DateOnly), bulkYear(d)
	}
	switch c.Action {
	case BulkSet, BulkClear:
		return c.Value, true
	}
	if !strings.Contains(before, c.Find) {
		return before, true // untouched, stray spaces included
	}
	after = tidyBulk(strings.ReplaceAll(before, c.Find, c.Value))
	return after, utf8.RuneCountInString(after) <= f.Max
}

// BulkEdit is one bulk edit on file, with its counts.
type BulkEdit struct {
	ID                  int64
	Kind, Field         string
	Change              BulkChange
	Status              string
	Selected            int // records chosen
	Planned             int // records whose value would change
	TooLong             int // left out: the new text doesn't fit
	Applied, Left       int
	Undone, UndoLeft    int
	By, UndoneBy        string
	CreatedAt           time.Time
	AppliedAt, UndoneAt *time.Time
}

// Same is how many chosen records already had the value.
func (e BulkEdit) Same() int { return max(0, e.Selected-e.Planned-e.TooLong) }

// Expired reports whether it is too late to apply a prepared change.
func (e BulkEdit) Expired(now time.Time) bool {
	return e.Status == BulkPrepared && now.Sub(e.CreatedAt) > BulkEditFor
}

// BulkEditLine is one record of a bulk edit. Name is "" once it is deleted.
type BulkEditLine struct {
	RecordID                   int64
	Name, Before, After, State string
}

// BulkRecord is one record that can be chosen, with the field's value now.
type BulkRecord struct {
	ID          int64
	Name, Value string
}

// bulkYear says whether a day is in the years a date can have, as where one
// record is edited.
func bulkYear(d time.Time) bool { return d.Year() >= 2000 && d.Year() <= 2100 }

// BulkPerson is someone on the staff list, for the names of a People field.
type BulkPerson struct{ ID, Name, Role, Email, Phone string }

// BulkNames gives each person's name by id. People with the same name also
// get what tells them apart: their position, email or phone, or else their
// number.
func BulkNames(people []BulkPerson) map[string]string {
	same := map[string][]BulkPerson{}
	for _, p := range people {
		k := strings.ToLower(tidyBulk(p.Name))
		same[k] = append(same[k], p)
	}
	names := make(map[string]string, len(people))
	for _, group := range same {
		tell := func(p BulkPerson) string { return "staff no. " + p.ID }
		for _, by := range []func(BulkPerson) string{
			func(p BulkPerson) string { return p.Role },
			func(p BulkPerson) string { return p.Email },
			func(p BulkPerson) string { return p.Phone },
		} {
			seen := map[string]bool{}
			for _, p := range group {
				if v := strings.ToLower(tidyBulk(by(p))); v != "" {
					seen[v] = true
				}
			}
			if len(seen) == len(group) {
				tell = by
				break
			}
		}
		for _, p := range group {
			if names[p.ID] = p.Name; len(group) > 1 {
				names[p.ID] = strings.TrimSpace(p.Name + " (" + tidyBulk(tell(p)) + ")")
			}
		}
	}
	return names
}
