package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type gatewayTestProvider func(context.Context, Input) (json.RawMessage, error)

func (p gatewayTestProvider) Interpret(ctx context.Context, in Input) (json.RawMessage, error) {
	return p(ctx, in)
}

func TestInterpreterGatewaySelection(t *testing.T) {
	calls := 0
	want := errors.New("provider unavailable")
	p := gatewayTestProvider(func(_ context.Context, in Input) (json.RawMessage, error) {
		calls++
		if in.Command != "profit" {
			t.Fatal("input changed")
		}
		return nil, want
	})
	providers := map[string]Interpreter{"primary": p, "secondary": gatewayTestProvider(func(context.Context, Input) (json.RawMessage, error) {
		t.Fatal("unexpected fallback")
		return nil, nil
	})}
	if _, err := NewInterpreterGateway(providers, "missing"); err == nil {
		t.Fatal("expected unknown provider rejection")
	}
	g, err := NewInterpreterGateway(providers, "primary")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.Interpret(ctx, Input{}); !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancellation")
	}
	if calls != 0 {
		t.Fatal("canceled request reached provider")
	}
	if _, err := g.Interpret(context.Background(), Input{Command: "profit"}); !errors.Is(err, want) {
		t.Fatal("expected provider error")
	}
	if calls != 1 {
		t.Fatal("expected one call")
	}
}
