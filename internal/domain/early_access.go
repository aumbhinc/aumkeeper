package domain

// EarlyAccess was the owner's 2026-12-09 launch decision (#145): everything
// free, nothing locks, and no new plan sold. It is off: a business is on a
// paid plan, in its complimentary first month, or on Free, and owners can
// order a plan. Set it to true to bring early access back. What the switch
// changes, and what must be true before it is flipped, is in
// docs/commercial-activation.md.
var EarlyAccess = false
