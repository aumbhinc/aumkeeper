package handlers

import (
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// What a questionnaire still needs, worked out by fixed rules from its
// answers (#1570). It recommends; the owner decides.

// questionShort names a question in a list of what's missing.
var questionShort = map[string]string{"name": "store name", "address": "address", "phone": "phone number", "open24": "whether the store is open 24 hours", "hours": "kitchen hours",
	"prep": "minutes an order needs", "tax": "sales tax", "delivery": "delivery", "logo": "logo", "brand": "brand permission", "menu": "menu and food photos", "products": "other products"}

// questionnaireMissing lists questions nobody answered, and those the owner
// wasn't sure about.
func questionnaireMissing(q repository.Questionnaire) (open, unsure []string) {
	t, _ := domain.QuestionnaireByKey(q.Template)
	for _, ask := range t.Questions {
		switch a, ok := q.Answers[ask.Key]; {
		case !ok || a.State == domain.AnswerOpen:
			open = append(open, questionShort[ask.Key])
		case a.State == domain.AnswerUnsure:
			unsure = append(unsure, questionShort[ask.Key])
		}
	}
	return open, unsure
}

// questionnaireNext is the one next step for AumKeeper's team.
func questionnaireNext(q repository.Questionnaire, now time.Time) string {
	open, unsure := questionnaireMissing(q)
	switch {
	case q.Submitted == nil && !q.Usable(now):
		return "The link has ended. Make a new one to go on."
	case q.StartedAt == nil:
		return "Send the owner the link."
	case q.Submitted == nil && len(open) == 0:
		return "Everything is answered. Ask the owner to press Send."
	case q.Submitted == nil:
		return fmt.Sprintf("Waiting for the owner: %d left (%s).", len(open), strings.Join(open, ", "))
	case len(open)+len(unsure) > 0:
		return "Ask the owner about: " + strings.Join(append(open, unsure...), ", ") + "."
	}
	for _, a := range q.Answers {
		if a.AppliedAt != nil {
			return "The owner has started using the answers. Check the store."
		}
	}
	return "Ask the owner to sign in and approve the answers."
}

// questionnaireAdvice suggests what would improve the store.
func questionnaireAdvice(q repository.Questionnaire) []string {
	var out []string
	is := func(key string) string { return q.Answers[key].Value() }
	if len(q.FilesOf("menu")) > 0 {
		out = append(out, "Add the products from the menu, then check every name and price before selling.")
	} else if q.Submitted != nil {
		out = append(out, "No menu came in. Type the best sellers first; ten products are enough to open.")
	}
	if len(q.FilesOf("food")) == 0 && q.Submitted != nil {
		out = append(out, "No food photos came in. Three good ones of the best sellers help most.")
	}
	switch is("delivery") {
	case "no":
		out = append(out, "The store doesn't deliver. Make sure its description doesn't say it does.")
	case "yes":
		out = append(out, "The store delivers. AumKeeper takes pickup orders, so say how delivery is arranged.")
	}
	if a, ok := q.Answers["brand"]; ok && a.Value() != "yes" && a.State != domain.AnswerOpen {
		out = append(out, "No permission for a brand's name or pictures. Leave its logo and photos out.")
	} else if ok && a.Value() == "yes" {
		out = append(out, "The owner says the brand allows its name and pictures. Ask for that in writing before using them.")
	}
	if is("open24") == "yes" && is("hours") != "" {
		out = append(out, "Show “open 24 hours” for the store apart from the kitchen's hours.")
	}
	if v := is("tax"); v != "" {
		out = append(out, "The owner gave a sales tax of "+v+"%. Set it under Settings only after checking it against the register or with an accountant.")
	}
	return out
}
