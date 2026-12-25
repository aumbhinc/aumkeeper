package domain

// AssignmentTermsVersion names the confidentiality text a person accepts
// with an assignment (#1212). It is stored with the acceptance, so any
// change to the text needs a new version (TestAssignmentTermsVersionPinsText).
const AssignmentTermsVersion = "2026-12-24"

// AssignmentTermsNotice is shown with the terms.
const AssignmentTermsNotice = "These are plain terms, not legal advice. If you and the business have a signed agreement, it still applies."

// AssignmentTerms is what an Aum Influencer undertakes before any access
// starts. It needs legal review (docs/aum-influencer-platform.md, Founder
// decisions).
var AssignmentTerms = []string{
	"I keep what I learn about this business private: its customers, staff, prices, sales, suppliers and plans.",
	"I use it only to do this assignment, and share it with nobody unless the owner agrees in writing or the law requires it.",
	"I do not copy customer or staff personal details out of AumKeeper.",
	"If I think something was shared by mistake or lost, I tell the owner at once.",
	"When the assignment ends I stop using the business's information and delete my copies, unless the law requires me to keep them.",
	"Keeping it private continues after the assignment ends.",
}
