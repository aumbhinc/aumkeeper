package main

import (
	"encoding/json"
	"errors"
	"testing"

	aumtools "aumkeeper/internal/aum"
)

// Every tool the app registers checks its declared input type (#909): an
// unknown field, a wrong type and a field the caller may not set are
// refused before the tool runs. A new tool is covered as soon as it is
// added to newAumRegistry.
func TestAppToolsValidateInput(t *testing.T) {
	r, err := newAumRegistry(nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Names()) == 0 {
		t.Fatal("no tools registered")
	}
	for _, name := range r.Names() {
		for _, in := range []string{`{"unexpected":1}`, `{"workspace_id":2}`, `{"user_id":2}`, `[]`, `null`} {
			if err := r.Validate(name, json.RawMessage(in)); !errors.Is(err, aumtools.ErrBadInput) {
				t.Errorf("%s accepted %s: %v", name, in, err)
			}
		}
	}
}
