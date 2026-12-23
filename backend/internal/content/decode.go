package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Strict decoding runs in two passes, as in package segment.
//
//  1. A token walk checks the object's shape: every key must match a field
//     name exactly (encoding/json alone matches names case-insensitively,
//     so "SMS" would be accepted as "sms"), no key may repeat, and every
//     value must be a string. Errors carry the field as their path.
//  2. Only a document that passed the walk is unmarshalled into Content.
//
// null is accepted for a field and means absent; validation then reports it
// as required, like a missing field.

var contentFields = func() map[string]bool {
	m := map[string]bool{}
	for _, f := range Fields() {
		m[string(f)] = true
	}
	return m
}()

// decodeContent decodes raw strictly into a Content.
func decodeContent(raw []byte) (Content, validation.Errors) {
	if errs := checkShape(raw); len(errs) > 0 {
		return Content{}, errs
	}
	var c Content
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // defence in depth: the walk already checked
	if err := dec.Decode(&c); err != nil {
		return Content{}, validation.Errors{{Code: validation.CodeInvalidJSON, Message: err.Error()}}
	}
	return c, nil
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
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "the copy must be a JSON object"}}
	}
	w := &walker{dec: json.NewDecoder(bytes.NewReader(trimmed))}
	w.dec.UseNumber()
	if _, err := w.token(); err != nil { // the opening '{'
		return w.errs
	}
	seen := map[string]bool{}
	for w.dec.More() {
		keyTok, err := w.token()
		if err != nil {
			return w.errs
		}
		key, _ := keyTok.(string) // object keys are always strings
		valTok, err := w.token()
		if err != nil {
			return w.errs
		}
		switch {
		case !contentFields[key]:
			w.add(key, validation.CodeUnknownField, "%s", unknownFieldMessage(key))
		case seen[key]:
			w.add(key, validation.CodeInvalidJSON, "%q appears more than once", key)
			fallthrough
		default:
			seen[key] = true
			if _, isString := valTok.(string); valTok != nil && !isString {
				w.add(key, validation.CodeWrongType, "%s must be a string, not %s", key, describeToken(valTok))
			}
		}
		if err := w.skip(valTok); err != nil {
			return w.errs
		}
	}
	if _, err := w.token(); err != nil { // the closing '}'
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

// skip consumes the rest of a value whose first token has been read. A
// scalar is already consumed.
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
func unknownFieldMessage(key string) string {
	for _, f := range Fields() {
		if strings.EqualFold(string(f), key) {
			return fmt.Sprintf("%q is not a field of the copy; field names are case-sensitive: did you mean %q?", key, f)
		}
	}
	names := make([]string, 0, len(contentFields))
	for _, f := range Fields() {
		names = append(names, string(f))
	}
	return fmt.Sprintf("%q is not a field of the copy; the fields are %s", key, strings.Join(names, ", "))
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
