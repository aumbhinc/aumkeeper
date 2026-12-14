package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// ReadTool exposes only read operations. Implementations must scope every
// query to actor.WorkspaceID and validate their own input schema.
type ReadTool struct {
	Authorize func(context.Context, Actor) error
	Run       func(context.Context, Actor, json.RawMessage) (json.RawMessage, error)
}

// ReadRegistry is immutable after construction and safe for concurrent reads.
// It deliberately cannot register write tools or bypass approval workflows.
type ReadRegistry struct {
	tools map[string]ReadTool
}

func NewReadRegistry(tools map[string]ReadTool) (*ReadRegistry, error) {
	r := &ReadRegistry{tools: make(map[string]ReadTool, len(tools))}
	for name, tool := range tools {
		if name == "" || strings.TrimSpace(name) != name || tool.Authorize == nil || tool.Run == nil {
			return nil, errors.New("assistant: invalid read tool registration")
		}
		r.tools[name] = tool
	}
	return r, nil
}

// Execute accepts an Actor supplied by authenticated server code, never by
// model output. Authorization runs on every invocation.
func (r *ReadRegistry) Execute(ctx context.Context, actor Actor, name string, input json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r == nil || actor.WorkspaceID <= 0 || actor.UserID <= 0 || actor.Role == "" {
		return nil, errors.New("assistant: invalid execution identity")
	}
	tool, ok := r.tools[name]
	if !ok {
		return nil, errors.New("assistant: unknown read tool")
	}
	if err := tool.Authorize(ctx, actor); err != nil {
		return nil, errors.New("assistant: read tool denied")
	}
	if len(input) > 65536 || !json.Valid(input) {
		return nil, errors.New("assistant: invalid tool input")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return tool.Run(ctx, actor, input)
}
