package segment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// decodeStrict decodes one JSON object into v, rejecting unknown fields and
// trailing data. Errors are mapped onto the shared validation codes.
//
// Known gap: encoding/json matches field names case-insensitively, so
// "Segment_Name" is accepted as "segment_name".
func decodeStrict(raw []byte, v any) validation.Errors {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "the rule must be a JSON object"}}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return validation.Errors{decodeError(err)}
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "unexpected data after the JSON object"}}
	}
	return nil
}

func decodeError(err error) validation.FieldError {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		return validation.FieldError{Code: validation.CodeInvalidJSON, Message: fmt.Sprintf("not valid JSON at byte %d: %v", syn.Offset, syn)}
	case errors.As(err, &typ):
		return validation.FieldError{Path: typ.Field, Code: validation.CodeWrongType,
			Message: fmt.Sprintf("%s must be of type %s, not %s", fieldName(typ.Field), typ.Type, typ.Value)}
	case errors.Is(err, io.ErrUnexpectedEOF):
		return validation.FieldError{Code: validation.CodeInvalidJSON, Message: "the JSON ends early"}
	}
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		name = strings.Trim(name, `"`)
		return validation.FieldError{Path: name, Code: validation.CodeUnknownField,
			Message: fmt.Sprintf("%q is not a field of the rule", name)}
	}
	return validation.FieldError{Code: validation.CodeInvalidJSON, Message: err.Error()}
}

func fieldName(path string) string {
	if path == "" {
		return "the value"
	}
	return path
}
