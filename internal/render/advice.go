package render

import "aumkeeper/internal/advice"

// AdviceView is the owner's recommendations page (/advice).
type AdviceView struct {
	Unavailable bool
	Groups      []AdviceGroup
	Count       int
	// NotCounted products have no stock advice until somebody counts them.
	NotCounted int
	// Period is the four weeks the figures cover.
	Period string
	// CanDecide shows the answer buttons. A read-only business has none.
	// Gaps are records that are missing; Forecast how old forecasts did.
	Gaps          []advice.Gap
	Forecast      string
	CanDecide     bool
	Notice, Error string
	Decided       []AdviceDecided
}

// AdviceDecided is one answer the owner gave, and what the records show since.
type AdviceDecided struct {
	Title, Answer, Outcome string
}

// AdviceGroup is one heading and what belongs under it.
type AdviceGroup struct {
	Key, Title string
	Items      []AdviceRow
	// More are the items after the first few, folded away.
	More []AdviceRow
}

// AdviceRow is one recommendation with its urgency in words.
type AdviceRow struct {
	advice.Item
	When      string
	CanDecide bool
}

// BriefView is the owner's brief (/brief).
type BriefView struct {
	Unavailable    bool
	Spans          []BriefSpan
	Period, Versus string
	// Was introduces an earlier figure; Spread is the extra test a day has.
	Was, Spread string
	// NoComparison says why there are no earlier figures, when there are none.
	NoComparison  string
	Better, Worse []advice.Change
	Changes       []advice.Change
	Steps         []advice.Step
	TomorrowDate  string
	Advice        int
}

// BriefSpan is one choice of day, week or four weeks.
type BriefSpan struct {
	Label, URL string
	Current    bool
}
