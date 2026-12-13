package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type fakeVisitorModel struct {
	answer string
	err    error
	facts  string
	pages  []string
}

func (f *fakeVisitorModel) AnswerVisitor(_ context.Context, facts, _ string, pages []string) (json.RawMessage, error) {
	f.facts, f.pages = facts, pages
	return json.RawMessage(f.answer), f.err
}

func visitor(m *fakeVisitorModel) *Visitor {
	return &Visitor{Model: m, Facts: "FACTS", Pages: map[string]string{"/help": "Help", "/#pricing": "Pricing", "/features/orders": "Orders"}}
}

func TestVisitorAnswers(t *testing.T) {
	m := &fakeVisitorModel{answer: `{"answer":"It is free\u0007 during early access.","links":["/#pricing","https://evil.example","/admin","/#pricing","/help","/features/orders"]}`}
	got := visitor(m).Ask(context.Background(), "what does it cost?")
	if got.Kind != KindAnswer || got.Message != "It is free during early access." {
		t.Fatalf("got %+v", got)
	}
	want := []Link{{"Pricing", "/#pricing"}, {"Help", "/help"}, {"Orders", "/features/orders"}}
	if !reflect.DeepEqual(got.Links, want) {
		t.Fatalf("links = %+v, want only allowed pages, once each, at most three", got.Links)
	}
	if m.facts != "FACTS" || len(m.pages) != 3 {
		t.Fatalf("model got facts %q pages %v", m.facts, m.pages)
	}
}

func TestVisitorFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		m        *fakeVisitorModel
		q        string
		kind     Kind
		retry    bool
		modelHit bool
	}{
		"empty":         {&fakeVisitorModel{}, "  ", KindClarify, false, false},
		"too long":      {&fakeVisitorModel{}, strings.Repeat("a", MaxQuestionRunes+1), KindError, false, false},
		"not json":      {&fakeVisitorModel{answer: "Sure!"}, "hi", KindError, true, true},
		"extra field":   {&fakeVisitorModel{answer: `{"answer":"x","links":[],"secret":1}`}, "hi", KindError, true, true},
		"blank answer":  {&fakeVisitorModel{answer: `{"answer":"  ","links":[]}`}, "hi", KindAnswer, false, true},
		"refused":       {&fakeVisitorModel{err: ErrRefused}, "hi", KindAnswer, false, true},
		"provider down": {&fakeVisitorModel{err: errors.New("503")}, "hi", KindError, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			got := visitor(tc.m).Ask(context.Background(), tc.q)
			if got.Kind != tc.kind || got.Retry != tc.retry {
				t.Fatalf("got %+v", got)
			}
			if hit := tc.m.facts != ""; hit != tc.modelHit {
				t.Fatalf("model called = %v", hit)
			}
		})
	}
}

func TestVisitorSchemaLimitsLinks(t *testing.T) {
	s := visitorSchema([]string{"/help"})
	items := s["properties"].(map[string]any)["links"].(map[string]any)["items"].(map[string]any)
	if !reflect.DeepEqual(items["enum"], []string{"/help"}) || s["additionalProperties"] != false {
		t.Fatalf("schema = %+v", s)
	}
}
