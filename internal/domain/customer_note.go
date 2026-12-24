package domain

import "strings"

// CustomerNote is what an online customer asked for, such as "No onions",
// from an order's notes, or "" when there is none. Checkout stores it as one
// line of the notes.
func CustomerNote(notes string) string {
	for line := range strings.Lines(notes) {
		if note, ok := strings.CutPrefix(line, "Customer note: "); ok {
			if note = strings.TrimSpace(note); note != "" {
				return note
			}
		}
	}
	return ""
}
