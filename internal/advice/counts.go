package advice

import "time"

// CountMove is one change to a product's stock by a shelf count, or by a
// correction somebody typed.
type CountMove struct {
	Change  int64
	Counted bool
	At      time.Time
}

// CountedShort adds up what counts between start and end found missing, from
// moves in the order they were made. A count that takes back exactly what
// the count before it added is a miscount put right, not a loss. Units found
// again by a later count or correction are no longer missing. Anything else
// found over the records is returned beside the loss, never set off against
// it: an unrecorded delivery doesn't explain what went missing after it.
func CountedShort(moves []CountMove, start, end time.Time) (short, more int64, counts int) {
	var last int64 // what the count before added, if it is still unexplained
	for _, m := range moves {
		in := !m.At.Before(start) && m.At.Before(end)
		switch {
		case m.Change < 0 && m.Counted:
			if in {
				counts++
			}
			if -m.Change == last {
				more = max(more-last, 0)
			} else if in {
				short -= m.Change
			}
			last = 0
		case m.Change > 0:
			back := min(short, m.Change)
			short -= back
			if m.Counted {
				last = m.Change - back
				if in {
					counts++
					more += last
				}
			}
		}
	}
	return short, more, counts
}
