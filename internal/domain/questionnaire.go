package domain

import "strconv"

// Kinds of question on the owner questionnaire (#1569).
const (
	QuestionText   = "text"
	QuestionPhone  = "phone"
	QuestionLong   = "long"
	QuestionNumber = "number" // whole minutes
	QuestionHours  = "hours"  // a week of opening times
	QuestionFiles  = "files"
)

// Question is one thing asked of an owner. A question with Setting fills in
// what the business has now and, once the owner approves, changes it. The
// others are kept with the business for whoever finishes the store.
type Question struct {
	Key, Kind   string
	Title, Help string
	Setting     bool
	Max         int    // characters
	Tick        string // a box to tick beside it, saved as Key + "-ok"
}

// OwnerQuestions are asked in this order. Only this list has to change to ask
// something else: keys of settings are name, address, phone, hours, prep and
// arrival; any other key is free. Keep a key once it is live, since answers
// are stored under it.
//
// DRAFT WORDING. The founder has his own twelve questions, which replace these.
var OwnerQuestions = []Question{
	{Key: "name", Kind: QuestionText, Setting: true, Max: 120, Title: "What should customers see as your store's name?"},
	{Key: "address", Kind: QuestionText, Setting: true, Max: 320, Title: "Where do customers come to pick up?"},
	{Key: "phone", Kind: QuestionPhone, Setting: true, Max: 40, Title: "Which phone number may customers call?"},
	{Key: "store-hours", Kind: QuestionText, Max: 300, Title: "When is the store open?", Help: "For example: 24 hours, every day."},
	{Key: "hours", Kind: QuestionHours, Setting: true, Title: "When can customers pick up hot food?", Help: "The kitchen's hours, if they are shorter than the store's. Leave a day empty if it is closed. For all day, choose 12:00 AM twice."},
	{Key: "menu", Kind: QuestionFiles, Title: "Add photos of your menu", Help: "Every board and page, straight on and close enough to read. A PDF works too."},
	{Key: "choices", Kind: QuestionLong, Max: 2000, Title: "What can customers choose or add?", Help: "Sides, sizes, meals, sauces and extras, with any extra price."},
	{Key: "prep", Kind: QuestionNumber, Setting: true, Title: "How many minutes does an order usually take?"},
	{Key: "arrival", Kind: QuestionLong, Setting: true, Max: 1000, Title: "What should a customer do when they arrive?", Help: "For example: come to the food counter and give your name."},
	{Key: "payment", Kind: QuestionText, Max: 300, Title: "How can customers pay when they pick up?", Help: "For example: cash and cards."},
	{Key: "photos", Kind: QuestionFiles, Title: "Add photos of your store and your own food", Help: "Only pictures you took or may use. Leave out a brand's own pictures unless the brand has agreed.", Tick: "I took these pictures or I'm allowed to use them on my website"},
	{Key: "anything", Kind: QuestionLong, Max: 2000, Title: "Anything else we should know or fix first?"},
}

// QuestionnaireFields are the answers that can be saved, with their longest
// length in characters.
func QuestionnaireFields() map[string]int {
	out := map[string]int{}
	for _, q := range OwnerQuestions {
		switch q.Kind {
		case QuestionFiles:
		case QuestionHours:
			for d := range 7 {
				out["opens-"+strconv.Itoa(d)], out["closes-"+strconv.Itoa(d)] = 5, 5
			}
		case QuestionNumber:
			out[q.Key] = 3
		default:
			out[q.Key] = q.Max
		}
		if q.Tick != "" {
			out[q.Key+"-ok"] = 1
		}
	}
	return out
}
