package assistant

import (
	"context"
	"errors"
	"strings"
)

// FactGuide is the Ask Aum launcher's model (POST /assistant/guide). Plain
// questions are answered from the public fact sheet by Visitor, so Ask Aum
// says only what AumKeeper's own pages say and points to them; field
// drafts go to Drafter unchanged.
type FactGuide struct {
	Visitor *Visitor
	Drafter interface {
		Guide(ctx context.Context, question string, draft bool) (string, error)
	}
}

// Guide implements handlers.GuideModel.
func (g FactGuide) Guide(ctx context.Context, question string, draft bool) (string, error) {
	if draft {
		return g.Drafter.Guide(ctx, question, true)
	}
	r := g.Visitor.Ask(ctx, question)
	if r.Kind == KindError {
		return "", errors.New(r.Message)
	}
	var b strings.Builder
	b.WriteString(r.Message)
	for _, l := range r.Links {
		b.WriteString("\n" + l.Label + ": " + l.Href)
	}
	return b.String(), nil
}
