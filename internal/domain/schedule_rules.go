package domain

// OpenHours is when a business is open on one weekday, in minutes from that
// day's midnight. Close may pass 1440 when it closes after midnight.
type OpenHours struct {
	Closed bool `json:"closed,omitempty"`
	Open   int  `json:"open"`
	Close  int  `json:"close"`
	// People is how many must be on at once while open, at least 1.
	People int `json:"people"`
}

// Valid reports whether the hours can be saved.
func (h OpenHours) Valid() bool {
	return h.Closed || h.Open >= 0 && h.Open < 1440 && h.Close > h.Open && h.Close-h.Open <= 1440 && h.People >= 1 && h.People <= 200
}

// ScheduleRules are what a business wants its schedule checked against.
// They are its own numbers, not a statement of the law where it operates.
type ScheduleRules struct {
	// Saved is false until the business saves its hours. Nothing is
	// checked before that.
	Saved bool
	Days  [7]OpenHours // Monday first
	// RestHours is the least time off between two shifts, DailyHours the
	// longest day before overtime, NoticeDays how long before a week starts
	// it is published. 0 leaves each one out.
	RestHours, DailyHours, NoticeDays int
}
