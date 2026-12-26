package render

// CashOpeningView is the owner's review page for the opening cash
// adjustment (#831, #1657).
type CashOpeningView struct {
	// State is one of "proposed", "none" (nothing to adjust), "done",
	// "changed" (adjusted before, and cash from before the first drawer day
	// was recorded or removed since) or "no-anchor" (no synced drawer day yet).
	State      string
	AnchorDate string
	AnchorDay  string
	// Amount is the size of the cash history left to adjust, unsigned. More
	// is true when the books hold more cash than the till, false when they
	// hold less.
	Amount string
	More   bool
	// Cents is the reviewed amount in cents (signed) and Seen the number of
	// adjustments posted when it was reviewed. The form sends both back so a
	// changed amount is refused instead of posted.
	Cents      int64
	Seen       int
	CanConfirm bool
	Error      string
	// History lists the posted adjustments, oldest first.
	History []CashOpeningEntry
}

// CashOpeningEntry is one posted opening adjustment.
type CashOpeningEntry struct {
	Day    string
	Amount string
	// Removed is true when the entry took cash out of Cash on hand.
	Removed bool
}
