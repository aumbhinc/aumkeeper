package assistant

import (
	"context"
	"errors"
	"testing"
)

type fakeDrafter struct{ asked bool }

func (f *fakeDrafter) Guide(context.Context, string, bool) (string, error) {
	f.asked = true
	return "Draft value", nil
}

func TestFactGuide(t *testing.T) {
	d := &fakeDrafter{}
	g := FactGuide{Drafter: d, Visitor: visitor(&fakeVisitorModel{answer: `{"answer":"Yes, Zelle is supported.","links":["/features/orders"]}`})}
	got, err := g.Guide(context.Background(), "zelle?", false)
	if err != nil || got != "Yes, Zelle is supported.\nOrders: /features/orders" || d.asked {
		t.Fatalf("answer = %q %v (drafter asked %v)", got, err, d.asked)
	}
	if got, _ := g.Guide(context.Background(), "write a description", true); got != "Draft value" || !d.asked {
		t.Fatalf("draft = %q", got)
	}
	g.Visitor = visitor(&fakeVisitorModel{err: errors.New("down")})
	if _, err := g.Guide(context.Background(), "hi", false); err == nil {
		t.Fatal("provider failure was not an error")
	}
}
