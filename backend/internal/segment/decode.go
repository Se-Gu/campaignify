package segment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Strict decoding runs in two passes.
//
//  1. A token walk checks the document's shape against the rule's fixed
//     structure: every key must match a field name exactly (encoding/json
//     alone matches names case-insensitively, so "Segment_Name" would be
//     accepted as "segment_name"), no key may repeat, and every value must
//     have its field's JSON type. Errors carry indexed paths such as
//     "groups[0].conditions[1].count".
//  2. Only a document that passed the walk is unmarshalled into Rule.
//
// null is accepted wherever a field is allowed and means "absent", as it
// does for encoding/json; the semantic checks then report a missing value.

// kind is the JSON shape a field must have.
type kind int

const (
	kindString kind = iota
	kindInt
	kindStringArray
	kindGroupArray
	kindConditionArray
)

// The fields of each object, by exact JSON name.
var (
	ruleFields = map[string]kind{
		"segment_name":    kindString,
		"groups_operator": kindString,
		"groups":          kindGroupArray,
		"assumptions":     kindStringArray,
		"unsupported":     kindStringArray,
	}
	groupFields = map[string]kind{
		"operator":   kindString,
		"conditions": kindConditionArray,
	}
	conditionFields = map[string]kind{
		"type":             kindString,
		"attribute":        kindString,
		"operator":         kindString,
		"values":           kindStringArray,
		"value":            kindInt,
		"event":            kindString,
		"count_operator":   kindString,
		"count":            kindInt,
		"in_the_last_days": kindInt,
	}
)

// decodeRule decodes raw strictly into a Rule.
func decodeRule(raw []byte) (Rule, validation.Errors) {
	if errs := checkShape(raw); len(errs) > 0 {
		return Rule{}, errs
	}
	var r Rule
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // defence in depth: the walk already checked
	if err := dec.Decode(&r); err != nil {
		return Rule{}, validation.Errors{decodeError(err)}
	}
	return r, nil
}

// errSyntax aborts the walk: after a syntax error the token stream is
// unusable.
var errSyntax = errors.New("syntax")

type walker struct {
	dec  *json.Decoder
	errs validation.Errors
}

func (w *walker) add(path, code, format string, a ...any) {
	w.errs = append(w.errs, validation.FieldError{Path: path, Code: code, Message: fmt.Sprintf(format, a...)})
}

// checkShape runs the token walk over raw.
func checkShape(raw []byte) validation.Errors {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "the rule must be a JSON object"}}
	}
	w := &walker{dec: json.NewDecoder(bytes.NewReader(trimmed))}
	w.dec.UseNumber()
	tok, err := w.token()
	if err != nil {
		return w.errs
	}
	if err := w.object("", tok, ruleFields, "the rule"); err != nil {
		return w.errs
	}
	if _, err := w.dec.Token(); !errors.Is(err, io.EOF) {
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "unexpected data after the JSON object"}}
	}
	if len(w.errs) == 0 {
		return nil
	}
	return w.errs
}

// token reads the next token, recording a syntax error as invalid_json.
func (w *walker) token() (json.Token, error) {
	tok, err := w.dec.Token()
	if err == nil {
		return tok, nil
	}
	var syn *json.SyntaxError
	switch {
	case errors.As(err, &syn):
		w.add("", validation.CodeInvalidJSON, "not valid JSON at byte %d: %v", syn.Offset, syn)
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		w.add("", validation.CodeInvalidJSON, "the JSON ends early")
	default:
		w.add("", validation.CodeInvalidJSON, "not valid JSON: %v", err)
	}
	return nil, errSyntax
}

// object walks an object whose first token, tok, has been read. what names
// the object in messages ("the rule", "a group", "a condition").
func (w *walker) object(path string, tok json.Token, fields map[string]kind, what string) error {
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		w.add(path, validation.CodeWrongType, "%s must be a JSON object, not %s", nameOf(path, what), describeToken(tok))
		return w.skip(tok)
	}
	seen := map[string]bool{}
	for w.dec.More() {
		keyTok, err := w.token()
		if err != nil {
			return err
		}
		key, _ := keyTok.(string) // object keys are always strings
		fp := join(path, key)
		valTok, err := w.token()
		if err != nil {
			return err
		}
		k, known := fields[key]
		switch {
		case !known:
			w.add(fp, validation.CodeUnknownField, "%s", unknownFieldMessage(key, fields, what))
			if err := w.skip(valTok); err != nil {
				return err
			}
			continue
		case seen[key]:
			w.add(fp, validation.CodeInvalidJSON, "%q appears more than once in %s", key, what)
		}
		seen[key] = true
		if err := w.value(fp, k, valTok); err != nil {
			return err
		}
	}
	_, err := w.token() // the closing '}'
	return err
}

// value checks one field value whose first token, tok, has been read.
func (w *walker) value(path string, k kind, tok json.Token) error {
	if tok == nil { // null: absent
		return nil
	}
	switch k {
	case kindString:
		if _, ok := tok.(string); !ok {
			w.add(path, validation.CodeWrongType, "%s must be a string, not %s", path, describeToken(tok))
			return w.skip(tok)
		}
		return nil
	case kindInt:
		n, ok := tok.(json.Number)
		if !ok {
			w.add(path, validation.CodeWrongType, "%s must be a whole number, not %s", path, describeToken(tok))
			return w.skip(tok)
		}
		if _, err := strconv.Atoi(n.String()); err != nil {
			w.add(path, validation.CodeWrongType, "%s must be a whole number, not %s", path, n)
		}
		return nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		w.add(path, validation.CodeWrongType, "%s must be an array, not %s", path, describeToken(tok))
		return w.skip(tok)
	}
	for i := 0; w.dec.More(); i++ {
		ep := fmt.Sprintf("%s[%d]", path, i)
		el, err := w.token()
		if err != nil {
			return err
		}
		switch k {
		case kindStringArray:
			if _, ok := el.(string); !ok {
				w.add(ep, validation.CodeWrongType, "%s must be a string, not %s", ep, describeToken(el))
				err = w.skip(el)
			}
		case kindGroupArray:
			err = w.object(ep, el, groupFields, "a group")
		case kindConditionArray:
			err = w.object(ep, el, conditionFields, "a condition")
		}
		if err != nil {
			return err
		}
	}
	_, err := w.token() // the closing ']'
	return err
}

// skip consumes the rest of a value whose first token has been read.
func (w *walker) skip(tok json.Token) error {
	d, ok := tok.(json.Delim)
	if !ok || d == '}' || d == ']' {
		return nil
	}
	for depth := 1; depth > 0; {
		t, err := w.token()
		if err != nil {
			return err
		}
		if d, ok := t.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
		}
	}
	return nil
}

// unknownFieldMessage names the unknown field and, when it differs from a
// real field only in case, suggests that field: the repair loop and the
// marketer both get an actionable message.
func unknownFieldMessage(key string, fields map[string]kind, what string) string {
	for name := range fields {
		if strings.EqualFold(name, key) {
			return fmt.Sprintf("%q is not a field of %s; field names are case-sensitive: did you mean %q?", key, what, name)
		}
	}
	return fmt.Sprintf("%q is not a field of %s", key, what)
}

func describeToken(tok json.Token) string {
	switch t := tok.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case json.Number:
		return "a number"
	case string:
		return "a string"
	case json.Delim:
		if t == '{' {
			return "an object"
		}
		return "an array"
	}
	return fmt.Sprintf("%v", tok)
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func nameOf(path, what string) string {
	if path == "" {
		return what
	}
	return path
}

// decodeError maps an encoding/json error. After a successful walk only an
// unforeseen error can reach it.
func decodeError(err error) validation.FieldError {
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		return validation.FieldError{Path: typ.Field, Code: validation.CodeWrongType,
			Message: fmt.Sprintf("%s must be of type %s, not %s", nameOf(typ.Field, "the value"), typ.Type, typ.Value)}
	}
	return validation.FieldError{Code: validation.CodeInvalidJSON, Message: err.Error()}
}
