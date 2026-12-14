package assistant

import (
	"context"
	"encoding/json"
	"errors"
)

// InterpreterGateway selects a configured provider at construction time.
// Model output cannot select a provider or trigger an unapproved fallback.
type InterpreterGateway struct {
	provider Interpreter
}

func NewInterpreterGateway(providers map[string]Interpreter, selected string) (*InterpreterGateway, error) {
	p, ok := providers[selected]
	if selected == "" || !ok || p == nil {
		return nil, errors.New("assistant: interpreter provider unavailable")
	}
	return &InterpreterGateway{provider: p}, nil
}

func (g *InterpreterGateway) Interpret(ctx context.Context, in Input) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g == nil || g.provider == nil {
		return nil, errors.New("assistant: interpreter provider unavailable")
	}
	return g.provider.Interpret(ctx, in)
}

var _ Interpreter = (*InterpreterGateway)(nil)
