package aum

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// allTools is every tool the app registers (cmd/myapp/aum_registry.go).
// Validation runs before Run, so the services can be nil here.
func allTools(t *testing.T) *Registry {
	t.Helper()
	r, err := NewRegistry(append(SaleTools(nil), StockTools(nil)...)...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// sample builds the smallest valid value for a declaration: every
// required field filled, one item in each list.
func sample(typ *inputType) any {
	switch typ.kind {
	case kindObject:
		m := map[string]any{}
		for _, f := range typ.fields {
			if f.required {
				m[f.name] = sample(f.typ)
			}
		}
		return m
	case kindArray:
		return []any{sample(typ.elem)}
	case kindString:
		return "x"
	case kindInt:
		return 1
	default:
		return true
	}
}

// wrongType is a JSON value of another type than typ.
func wrongType(typ *inputType) any {
	switch typ.kind {
	case kindObject:
		return []any{}
	case kindArray:
		return map[string]any{}
	case kindString:
		return 7
	case kindInt:
		return "7"
	default:
		return "true"
	}
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The acceptance test for #909: for every registered tool, a bad type,
// a missing required field, an unknown field and oversize input are
// refused, and the smallest valid input passes.
func TestEveryToolValidatesInput(t *testing.T) {
	r := allTools(t)
	if len(r.Names()) < 3 {
		t.Fatalf("tools = %v", r.Names())
	}
	refused := func(tool, what string, in json.RawMessage) {
		t.Helper()
		err := r.Validate(tool, in)
		var ie *InputError
		if !errors.Is(err, ErrBadInput) || !errors.As(err, &ie) || ie.Tool != tool {
			t.Errorf("%s: %s accepted (%s): %v", tool, what, in, err)
		}
	}
	for _, name := range r.Names() {
		decl := r.inputs[name]
		if decl == nil || decl.kind != kindObject {
			t.Fatalf("%s has no declared input", name)
		}
		valid := sample(decl).(map[string]any)
		if err := r.Validate(name, rawJSON(t, valid)); err != nil {
			t.Errorf("%s: valid input %v refused: %v", name, valid, err)
		}

		// Unknown fields, including a known name in another case and a
		// workspace or user the caller tries to name.
		for _, extra := range []string{"unexpected", "workspace_id", "user_id", "role"} {
			in := map[string]any{}
			for k, v := range valid {
				in[k] = v
			}
			in[extra] = 1
			refused(name, "unknown field "+extra, rawJSON(t, in))
		}
		for _, f := range decl.fields {
			in := map[string]any{}
			for k, v := range valid {
				in[k] = v
			}
			delete(in, f.name)
			in[strings.ToUpper(f.name)] = sample(f.typ)
			refused(name, "field in another case "+f.name, rawJSON(t, in))
		}

		// Every declared field with the wrong type, and null where required.
		for _, f := range decl.fields {
			in := map[string]any{}
			for k, v := range valid {
				in[k] = v
			}
			in[f.name] = wrongType(f.typ)
			refused(name, "bad type for "+f.name, rawJSON(t, in))
			if f.required {
				in[f.name] = nil
				refused(name, "null "+f.name, rawJSON(t, in))
				delete(in, f.name)
				refused(name, "missing "+f.name, rawJSON(t, in))
			}
		}

		// Oversize: the whole input, and each string and list over its limit.
		refused(name, "input over MaxInput", json.RawMessage(`{"x":"`+strings.Repeat("a", MaxInput)+`"}`))
		for _, f := range decl.fields {
			in := map[string]any{}
			for k, v := range valid {
				in[k] = v
			}
			switch f.typ.kind {
			case kindString:
				in[f.name] = strings.Repeat("a", f.max+1)
			case kindArray:
				items := make([]any, f.max+1)
				for i := range items {
					items[i] = sample(f.typ.elem)
				}
				in[f.name] = items
			default:
				continue
			}
			refused(name, "oversize "+f.name, rawJSON(t, in))
		}

		// Not one object.
		for _, bad := range []string{``, `[]`, `null`, `"x"`, `{} {}`, `{`} {
			refused(name, "not one object", json.RawMessage(bad))
		}
	}
	if err := r.Validate("no_such_tool", json.RawMessage(`{}`)); !errors.Is(err, ErrUnknownTool) {
		t.Errorf("unknown tool: %v", err)
	}
}

// Nested and edge cases on the real declarations.
func TestInputShapes(t *testing.T) {
	r := allTools(t)
	ok := map[string][]string{
		ToolRecordSale: {
			`{"lines":[{"product_id":3,"quantity":2}]}`,
			`{"lines":[{"product_id":3,"quantity":2}],"payment":"cash","customer":""}`,
			`{"lines":[{"product_id":3,"quantity":2}],"customer":null}`,
			`{"lines":[]}`, // shape is fine; the tool itself refuses an empty sale
		},
		ToolSaleDraftStatus: {`{"draft_id":12}`},
		ToolReorderList:     {`{}`, `{"limit":5}`},
	}
	bad := map[string][]string{
		ToolRecordSale: {
			`{"lines":[{"product_id":3}]}`,                                    // missing nested field
			`{"lines":[{"product_id":3,"quantity":2,"price":0}]}`,             // unknown nested field
			`{"lines":[{"product_id":3.5,"quantity":2}]}`,                     // not whole
			`{"lines":[{"product_id":1e2,"quantity":2}]}`,                     // exponent
			`{"lines":[{"product_id":99999999999999999999999,"quantity":2}]}`, // overflow
			`{"lines":[null]}`, // null item
			`{"lines":[{"product_id":3,"quantity":2}],"lines":[]}`,      // key twice
			`{"lines":[{"product_id":3,"quantity":2,"quantity":2000}]}`, // nested key twice
			`{"lines":[{"product_id":true,"quantity":2}]}`,              // bool for int
			`{"lines":"3 teas"}`, // text for list
		},
		ToolSaleDraftStatus: {`{}`, `{"draft_id":null}`, `{"draft_id":"12"}`, `{"Draft_ID":12}`},
		ToolReorderList:     {`{"limit":"all"}`, `{"limit":2.5}`, `{"workspace_id":8}`},
	}
	for tool, ins := range ok {
		for _, in := range ins {
			if err := r.Validate(tool, json.RawMessage(in)); err != nil {
				t.Errorf("%s %s: %v", tool, in, err)
			}
		}
	}
	for tool, ins := range bad {
		for _, in := range ins {
			if err := r.Validate(tool, json.RawMessage(in)); !errors.Is(err, ErrBadInput) {
				t.Errorf("%s %s accepted: %v", tool, in, err)
			}
		}
	}
}

// A tool that declares no input takes only {}.
func TestNoInputMeansEmptyObject(t *testing.T) {
	r, err := NewRegistry(okTool("ping", TierRead))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Validate("ping", json.RawMessage(`{}`)); err != nil {
		t.Errorf("{}: %v", err)
	}
	if err := r.Validate("ping", json.RawMessage(`{"a":1}`)); !errors.Is(err, ErrBadInput) {
		t.Errorf("field accepted: %v", err)
	}
}

// Declarations the registry refuses: float32, maps, pointers, untagged
// fields, bad options, non-structs.
func TestBadInputDeclarations(t *testing.T) {
	type floaty struct {
		Amount float32 `json:"amount"`
	}
	type mappy struct {
		M map[string]string `json:"m"`
	}
	type ptr struct {
		P *int `json:"p"`
	}
	type untagged struct {
		Name string
	}
	type badOpt struct {
		N int `json:"n" aum:"max=3"`
	}
	type unknownOpt struct {
		S string `json:"s" aum:"optional"`
	}
	type stringOpt struct {
		N int `json:"n,string"`
	}
	for name, decl := range map[string]any{
		"float": floaty{}, "map": mappy{}, "pointer": ptr{}, "untagged": untagged{},
		"max on int": badOpt{}, "unknown option": unknownOpt{},
		"string option": stringOpt{}, "not a struct": 5, "pointer to struct": &SaleDraftStatusInput{},
	} {
		tool := okTool("decl_tool", TierRead)
		tool.Input = decl
		if _, err := NewRegistry(tool); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
}

// A float64 field, such as a margin percentage, takes any JSON number and
// nothing else.
func TestFloatInput(t *testing.T) {
	type pct struct {
		Percent float64 `json:"percent"`
	}
	tool := okTool("float_tool", TierRead)
	tool.Input = pct{}
	r, err := NewRegistry(tool)
	if err != nil {
		t.Fatal(err)
	}
	for in, ok := range map[string]bool{
		`{"percent":40}`: true, `{"percent":-2.5}`: true, `{}`: true,
		`{"percent":"40"}`: false, `{"percent":true}`: false, `{"percent":[1]}`: false,
		`{"percent":1e999}`: false,
	} {
		err := r.Validate("float_tool", json.RawMessage(in))
		if ok && err != nil {
			t.Errorf("%s refused: %v", in, err)
		}
		if !ok && !errors.Is(err, ErrBadInput) {
			t.Errorf("%s: err = %v, want ErrBadInput", in, err)
		}
	}
}

// storeSpy is a Store whose only working methods say the actor is an
// owner; Begin must never be reached for refused input.
type storeSpy struct {
	Store
	began int
}

func (s *storeSpy) MemberRole(context.Context, int, int) (string, error) { return "owner", nil }

func (s *storeSpy) Begin(context.Context, Start) (Execution, bool, error) {
	s.began++
	return Execution{}, false, errors.New("begin should not be called")
}

// The executor checks the declared type before storing or running
// anything, for every tool.
func TestExecutorRefusesBadInputBeforeRunning(t *testing.T) {
	r := allTools(t)
	spy := &storeSpy{}
	ex := &Executor{Tools: r, Store: spy, Plans: allPlans{}, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
	actor := Actor{WorkspaceID: 1, UserID: 1, Role: "owner"}
	for _, name := range r.Names() {
		for _, in := range []string{`{"unexpected":1}`, `{"workspace_id":2}`, `[]`} {
			if _, err := ex.Execute(context.Background(), actor, name, "valid-key-001", json.RawMessage(in)); !errors.Is(err, ErrBadInput) {
				t.Errorf("%s %s: %v", name, in, err)
			}
		}
	}
	if spy.began != 0 {
		t.Errorf("Begin called %d times for refused input", spy.began)
	}
}
