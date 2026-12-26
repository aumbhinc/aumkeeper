package domain

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Owner questionnaires (#1570): the questions, and what a valid answer is.

// Question kinds.
const (
	AskText    = "text"
	AskLong    = "long"
	AskPhone   = "phone"
	AskHours   = "hours"
	AskMinutes = "minutes"
	AskPercent = "percent"
	AskYesNo   = "yesno"
	AskFiles   = "files"
)

// Answer states. Confirmed and corrected are kept apart from each other and
// from what was never confirmed.
const (
	AnswerOpen      = "open"
	AnswerConfirmed = "confirmed"
	AnswerCorrected = "corrected"
	AnswerGiven     = "answered"
	AnswerUnsure    = "unsure"
)

// Question is one question of a template. Applies is true when the owner can
// put the answer on their store; the others are only read by people.
type Question struct {
	Key, Ask, Help, Kind string
	Files                []string // upload kinds, for AskFiles
	Applies              bool
	Suggest              string // offered when AumKeeper has nothing
}

// QuestionnaireFileKinds names each upload kind for the owner.
var QuestionnaireFileKinds = map[string]string{"logo": "your logo", "food": "food photos", "menu": "menu photos or a PDF"}

// QuestionnaireTemplate is a list of questions for a kind of business.
type QuestionnaireTemplate struct {
	Key, Name string
	Questions []Question
}

// QuestionnaireTemplates are the templates staff can choose.
var QuestionnaireTemplates = []QuestionnaireTemplate{{Key: "gas-kitchen", Name: "Gas station and kitchen", Questions: []Question{
	{Key: "name", Ask: "Is this your store's name?", Kind: AskText, Applies: true},
	{Key: "address", Ask: "Is this your address?", Help: "Customers get directions to it.", Kind: AskLong, Applies: true},
	{Key: "phone", Ask: "Which number should customers call?", Kind: AskPhone, Applies: true},
	{Key: "open24", Ask: "Is the store open 24 hours, every day?", Help: "The store itself, not the kitchen.", Kind: AskYesNo},
	{Key: "hours", Ask: "When does the kitchen take orders?", Help: "Customers can place pickup orders during these hours.", Kind: AskHours, Applies: true},
	{Key: "prep", Ask: "How many minutes does an order need?", Kind: AskMinutes, Applies: true, Suggest: "20"},
	{Key: "tax", Ask: "What sales tax do you charge on hot food?", Help: "Your register or accountant can tell you. We never set this for you.", Kind: AskPercent},
	{Key: "delivery", Ask: "Do you deliver?", Kind: AskYesNo},
	{Key: "logo", Ask: "Do you have a logo?", Kind: AskFiles, Files: []string{"logo"}, Applies: true},
	{Key: "brand", Ask: "If you sell a brand's food, did the brand say you can use its name, logo or photos online?", Help: "Until you say yes, we leave them out.", Kind: AskYesNo},
	{Key: "menu", Ask: "Can you send your menu and photos of your food?", Help: "Phone photos are fine. One page or dish at a time.", Kind: AskFiles, Files: []string{"menu", "food"}},
	{Key: "products", Ask: "What else should customers see online?", Help: "For example cold drinks, snacks or groceries. Tobacco, alcohol and lottery stay in the store.", Kind: AskLong},
}}}

// QuestionnaireByKey returns a template, or false.
func QuestionnaireByKey(key string) (QuestionnaireTemplate, bool) {
	for _, t := range QuestionnaireTemplates {
		if t.Key == key {
			return t, true
		}
	}
	return QuestionnaireTemplate{}, false
}

// Question returns the template's question named key, or false.
func (t QuestionnaireTemplate) Question(key string) (Question, bool) {
	i := slices.IndexFunc(t.Questions, func(q Question) bool { return q.Key == key })
	if i < 0 {
		return Question{}, false
	}
	return t.Questions[i], true
}

// ErrAnswer is an answer that can't be saved; its text is for the owner.
var ErrAnswer = errors.New("answer not valid")

func answerError(msg string) error { return fmt.Errorf("%w: %s", ErrAnswer, msg) }

// AnswerProblem is the sentence in an ErrAnswer.
func AnswerProblem(err error) string {
	return strings.TrimPrefix(err.Error(), ErrAnswer.Error()+": ")
}

// NormalizeAnswer checks what was typed for q and returns how it is stored.
// Hours come in EncodeHours form.
func NormalizeAnswer(q Question, in string) (string, error) {
	in = strings.TrimSpace(strings.ReplaceAll(in, "\r\n", "\n"))
	if in == "" {
		return "", answerError("Type an answer, or choose “I'm not sure”.")
	}
	if !utf8.ValidString(in) || strings.ContainsFunc(in, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }) {
		return "", answerError("Remove the unusual characters.")
	}
	n := utf8.RuneCountInString(in)
	switch q.Kind {
	case AskText:
		if n > 120 {
			return "", answerError("Use 120 characters or fewer.")
		}
		return strings.Join(strings.Fields(in), " "), nil
	case AskLong:
		limit := 1000
		if q.Key == "address" {
			limit = 320
		}
		if n > limit {
			return "", answerError(fmt.Sprintf("Use %d characters or fewer.", limit))
		}
		return in, nil
	case AskPhone:
		digits := 0
		for _, r := range in {
			if r >= '0' && r <= '9' {
				digits++
			} else if !strings.ContainsRune("+ .()-", r) {
				return "", answerError("Use only the phone number.")
			}
		}
		if digits < 7 || digits > 15 || len(in) > 40 {
			return "", answerError("Enter a phone number with its area code.")
		}
		return in, nil
	case AskMinutes:
		m, err := strconv.Atoi(in)
		if err != nil || m < 1 || m > 720 {
			return "", answerError("Enter a number of minutes from 1 to 720.")
		}
		return strconv.Itoa(m), nil
	case AskPercent:
		s := strings.TrimSpace(strings.TrimSuffix(in, "%"))
		f, err := strconv.ParseFloat(s, 64)
		_, frac, _ := strings.Cut(s, ".")
		if err != nil || strings.Trim(s, "0123456789.") != "" || f < 0 || f > 30 || len(frac) > 3 {
			return "", answerError("Enter a percentage from 0 to 30, like 9.45.")
		}
		return s, nil
	case AskYesNo:
		if in != "yes" && in != "no" {
			return "", answerError("Choose Yes or No.")
		}
		return in, nil
	case AskHours:
		h, err := DecodeHours(in)
		if err != nil || len(h) == 0 {
			return "", answerError("Enter an opening and a closing time.")
		}
		slices.SortFunc(h, func(a, b PickupInterval) int {
			return cmp.Or(cmp.Compare(a.Weekday, b.Weekday), cmp.Compare(a.Opens, b.Opens))
		})
		for i := 1; i < len(h); i++ {
			end := h[i-1].Closes
			if end <= h[i-1].Opens { // past midnight
				end += 1440
			}
			if h[i].Weekday == h[i-1].Weekday && h[i].Opens < end {
				return "", answerError("Two of the times on " + h[i].Weekday.String() + " overlap.")
			}
		}
		return EncodeHours(h), nil
	}
	return "", answerError("This question takes photos.")
}

// EncodeHours stores weekly hours as "0=300-1200;1=300-1200", weekday
// (0 is Sunday), opening and closing minute.
func EncodeHours(hours []PickupInterval) string {
	parts := make([]string, len(hours))
	for i, h := range hours {
		parts[i] = fmt.Sprintf("%d=%d-%d", h.Weekday, h.Opens, h.Closes)
	}
	return strings.Join(parts, ";")
}

// DecodeHours reads EncodeHours.
func DecodeHours(s string) ([]PickupInterval, error) {
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ";")
	if len(parts) > 28 {
		return nil, ErrAnswer
	}
	out := make([]PickupInterval, len(parts))
	for i, p := range parts {
		day, times, _ := strings.Cut(p, "=")
		from, to, _ := strings.Cut(times, "-")
		d, e1 := strconv.Atoi(day)
		o, e2 := strconv.Atoi(from)
		c, e3 := strconv.Atoi(to)
		h := PickupInterval{Weekday: time.Weekday(d), Opens: o, Closes: c}
		if e1 != nil || e2 != nil || e3 != nil || !h.Valid() {
			return nil, ErrAnswer
		}
		out[i] = h
	}
	return out, nil
}

func clockText(m int) string {
	return time.Date(2000, 1, 1, 0, m, 0, 0, time.UTC).Format("3:04 PM")
}

// HoursText is weekly hours for people: one line when every day is the same,
// otherwise a line for each day.
func HoursText(hours []PickupInterval) string {
	byDay := make([][]string, 7)
	for _, h := range hours {
		t := clockText(h.Opens) + " to " + clockText(h.Closes)
		if h.Opens == 0 && h.Closes == 1440 {
			t = "all day"
		}
		byDay[h.Weekday] = append(byDay[h.Weekday], t)
	}
	lines, same := make([]string, 7), true
	for d := range 7 {
		wd := (d + 1) % 7 // from Monday
		t := strings.Join(byDay[wd], " and ")
		if t == "" {
			t = "closed"
		}
		same = same && t == strings.Join(byDay[0], " and ")
		lines[d] = time.Weekday(wd).String() + ": " + t
	}
	if same {
		return "Every day, " + strings.Join(byDay[0], " and ")
	}
	return strings.Join(lines, "\n")
}

// AnswerText shows a stored value to a person.
func AnswerText(q Question, value string) string {
	if value == "" {
		return ""
	}
	switch q.Kind {
	case AskHours:
		if h, err := DecodeHours(value); err == nil {
			return HoursText(h)
		}
	case AskMinutes:
		return value + " minutes"
	case AskPercent:
		return value + "%"
	case AskYesNo:
		if value == "yes" {
			return "Yes"
		}
		return "No"
	case AskFiles:
		if value == "none" {
			return "None to send"
		}
		return "Sent"
	}
	return value
}
