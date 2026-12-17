package render

// CashOpeningView is the owner's review page for the one-time opening cash
// adjustment (#831).
type CashOpeningView struct {
	// State is one of "proposed", "none" (nothing to adjust), "done" or
	// "no-anchor" (no synced drawer day yet).
	State      string
	AnchorDate string
	AnchorDay  string
	// Amount is the size of the cash history, unsigned. More is true when the
	// books hold more cash than the till, false when they hold less.
	Amount string
	More   bool
	// Cents is the reviewed amount in cents (signed). The form sends it back
	// so a changed amount is refused instead of posted.
	Cents      int64
	CanConfirm bool
	Error      string
}
