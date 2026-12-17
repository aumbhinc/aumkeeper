package aum

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Typed input (#909). Every registered tool declares its input as a Go
// struct (Tool.Input), and the registry checks each request against that
// declaration before the tool is authorized to run: a field of the wrong
// type, a required field that is missing or null, a field the tool does
// not declare (names match exactly, not ignoring case), a key given twice,
// and anything over its size limit are refused, and nothing is stored or
// run. The tool's own checks (a quantity of at least 1, a known payment
// method) still run afterwards; this is the shape, not the business rules.
//
// Field rules come from struct tags:
//
//	json:"name"              the field's name in the request (required tag)
//	aum:"required"           the field must be present and not null
//	aum:"max=50"             at most 50 items in a list, or 50 characters in a string
//
// Supported field types: string, bool, the integer types, float64 (for a
// ratio such as a percentage), structs of these, and slices of any of
// them. Maps, pointers and interfaces are refused at registration, and so
// is float32: a tool must say exactly what it takes. Money and quantities
// stay integers.

// Default limits for fields without aum:"max=…".
const (
	DefaultMaxString = 500
	DefaultMaxItems  = 100
)

// InputError says why an input was refused. It matches ErrBadInput.
type InputError struct {
	Tool   string
	Field  string // dotted path, e.g. lines.0.quantity; "" for the whole input
	Reason string
}

func (e *InputError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("aum: invalid input for %s: %s", e.Tool, e.Reason)
	}
	return fmt.Sprintf("aum: invalid input for %s: %s %s", e.Tool, e.Field, e.Reason)
}

// Is makes errors.Is(err, ErrBadInput) true.
func (e *InputError) Is(target error) bool { return target == ErrBadInput }

type inputKind int

const (
	kindObject inputKind = iota
	kindArray
	kindString
	kindInt
	kindBool
	kindFloat
)

// inputType is a compiled declaration.
type inputType struct {
	kind   inputKind
	goType reflect.Type // for scalars: decoding into it checks range
	fields []inputField // kindObject
	byName map[string]int
	elem   *inputType // kindArray
}

type inputField struct {
	name     string
	required bool
	max      int // items or characters; 0 for kinds without a limit
	typ      *inputType
}

// noInput is the declaration of a tool that takes no fields: only {}.
type noInput struct{}

// compileInput turns a tool's declared input into a checker. nil means
// the tool takes no fields.
func compileInput(decl any) (*inputType, error) {
	if decl == nil {
		decl = noInput{}
	}
	t := reflect.TypeOf(decl)
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("input must be declared as a struct, not %s", t)
	}
	return compileType(t, 0)
}

func compileType(t reflect.Type, depth int) (*inputType, error) {
	if depth > 8 {
		return nil, errors.New("input nests too deep")
	}
	switch t.Kind() {
	case reflect.String:
		return &inputType{kind: kindString, goType: t}, nil
	case reflect.Bool:
		return &inputType{kind: kindBool, goType: t}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &inputType{kind: kindInt, goType: t}, nil
	case reflect.Float64:
		return &inputType{kind: kindFloat, goType: t}, nil
	case reflect.Slice:
		elem, err := compileType(t.Elem(), depth+1)
		if err != nil {
			return nil, err
		}
		return &inputType{kind: kindArray, elem: elem}, nil
	case reflect.Struct:
		obj := &inputType{kind: kindObject, byName: map[string]int{}}
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			tag := sf.Tag.Get("json")
			name, _, _ := strings.Cut(tag, ",")
			if name == "-" && tag == "-" {
				continue
			}
			if name == "" {
				return nil, fmt.Errorf("field %s needs a json name", sf.Name)
			}
			if strings.Contains(tag, ",string") {
				return nil, fmt.Errorf("field %s: the json string option is not supported", sf.Name)
			}
			if _, dup := obj.byName[name]; dup {
				return nil, fmt.Errorf("field %q declared twice", name)
			}
			ft, err := compileType(sf.Type, depth+1)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", name, err)
			}
			f := inputField{name: name, typ: ft}
			switch ft.kind {
			case kindString:
				f.max = DefaultMaxString
			case kindArray:
				f.max = DefaultMaxItems
			}
			for _, opt := range strings.Split(sf.Tag.Get("aum"), ",") {
				switch {
				case opt == "":
				case opt == "required":
					f.required = true
				case strings.HasPrefix(opt, "max="):
					n, err := strconv.Atoi(strings.TrimPrefix(opt, "max="))
					if err != nil || n <= 0 || (ft.kind != kindString && ft.kind != kindArray) {
						return nil, fmt.Errorf("field %s: bad %q", name, opt)
					}
					f.max = n
				default:
					return nil, fmt.Errorf("field %s: unknown aum option %q", name, opt)
				}
			}
			obj.byName[name] = len(obj.fields)
			obj.fields = append(obj.fields, f)
		}
		return obj, nil
	default:
		return nil, fmt.Errorf("type %s is not allowed in a tool input", t)
	}
}

// check validates raw against t. path is the dotted location so far.
func (t *inputType) check(raw json.RawMessage, path string) (field, reason string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return path, "is empty"
	}
	switch t.kind {
	case kindObject:
		if raw[0] != '{' {
			return path, "must be an object"
		}
		seen := make([]bool, len(t.fields))
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if _, err := dec.Token(); err != nil { // {
			return path, "must be an object"
		}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return path, "is not valid JSON"
			}
			key, _ := tok.(string)
			var val json.RawMessage
			if err := dec.Decode(&val); err != nil {
				return join(path, key), "is not valid JSON"
			}
			i, ok := t.byName[key]
			if !ok {
				return join(path, key), "is not a known field"
			}
			if seen[i] {
				return join(path, key), "is given more than once"
			}
			seen[i] = true
			if bytes.Equal(bytes.TrimSpace(val), []byte("null")) {
				if t.fields[i].required {
					return join(path, key), "is required"
				}
				continue
			}
			if f, r := t.fields[i].checkValue(val, join(path, key)); r != "" {
				return f, r
			}
		}
		for i, f := range t.fields {
			if f.required && !seen[i] {
				return join(path, f.name), "is required"
			}
		}
		return "", ""
	case kindArray:
		if raw[0] != '[' {
			return path, "must be a list"
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return path, "must be a list"
		}
		for i, it := range items {
			if bytes.Equal(bytes.TrimSpace(it), []byte("null")) {
				return join(path, strconv.Itoa(i)), "must not be null"
			}
			if f, r := t.elem.check(it, join(path, strconv.Itoa(i))); r != "" {
				return f, r
			}
		}
		return "", ""
	case kindString:
		if raw[0] != '"' {
			return path, "must be text"
		}
	case kindInt:
		if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
			return path, "must be a whole number"
		}
	case kindBool:
		if raw[0] != 't' && raw[0] != 'f' {
			return path, "must be true or false"
		}
	case kindFloat:
		if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
			return path, "must be a number"
		}
	}
	// A scalar: decoding into the declared Go type checks its range (no
	// fractions or overflow in an integer field).
	if err := json.Unmarshal(raw, reflect.New(t.goType).Interface()); err != nil {
		switch t.kind {
		case kindInt:
			return path, "must be a whole number in range"
		case kindBool:
			return path, "must be true or false"
		case kindFloat:
			return path, "must be a number in range"
		default:
			return path, "must be text"
		}
	}
	return "", ""
}

// checkValue checks a present, non-null field value and its size limit.
func (f inputField) checkValue(raw json.RawMessage, path string) (string, string) {
	if p, r := f.typ.check(raw, path); r != "" {
		return p, r
	}
	switch f.typ.kind {
	case kindString:
		var s string
		_ = json.Unmarshal(raw, &s)
		if !utf8.ValidString(s) {
			return path, "is not valid text"
		}
		if utf8.RuneCountInString(s) > f.max {
			return path, fmt.Sprintf("is longer than %d characters", f.max)
		}
	case kindArray:
		var items []json.RawMessage
		_ = json.Unmarshal(raw, &items)
		if len(items) > f.max {
			return path, fmt.Sprintf("has more than %d items", f.max)
		}
	}
	return "", ""
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// Validate checks input against the declaration of the tool called name:
// one JSON object within MaxInput, of exactly the declared shape. It
// returns ErrUnknownTool, or an *InputError (matching ErrBadInput).
func (r *Registry) Validate(name string, input json.RawMessage) error {
	if _, ok := r.Lookup(name); !ok {
		return ErrUnknownTool
	}
	if len(input) > MaxInput {
		return &InputError{Tool: name, Reason: fmt.Sprintf("is larger than %d bytes", MaxInput)}
	}
	if _, err := canonical(input); err != nil {
		return &InputError{Tool: name, Reason: "must be one JSON object"}
	}
	if field, reason := r.inputs[name].check(input, ""); reason != "" {
		return &InputError{Tool: name, Field: field, Reason: reason}
	}
	return nil
}
