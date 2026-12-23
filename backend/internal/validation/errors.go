// Package validation holds the error type shared by every validator: the
// segment rule, the copy, and request bodies. Model output and human edits
// produce the same errors (architecture §7.2, §7.3).
//
// Contract file (Wave 0): frozen after Gate 0.
package validation

import "strings"

// FieldError is one specific problem.
//
// Path points at the offending value, in the form
// "groups[0].conditions[1].values[2]" or "sms"; it is empty for the whole
// document. Code is stable and machine-readable; the lists live next to each
// validator (segment.Code*, content.Code*). Message is specific enough to be
// shown to the marketer and fed back to the model in a repair attempt, for
// example "sms is 171 characters after worst-case rendering; the limit is 160".
type FieldError struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e FieldError) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

// Errors is a list of FieldError that is itself an error. A nil or empty
// Errors means valid; return nil, not an empty non-nil slice, as an error.
type Errors []FieldError

func (es Errors) Error() string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = e.Error()
	}
	return strings.Join(parts, "; ")
}

// Err returns es as an error, or nil when es is empty, so callers can write
// `return v.Validate(x).Err()` without the typed-nil interface trap.
func (es Errors) Err() error {
	if len(es) == 0 {
		return nil
	}
	return es
}

// Codes shared by every strict decoder. Each validator adds its own codes.
const (
	CodeInvalidJSON  = "invalid_json"  // not JSON, or not an object
	CodeUnknownField = "unknown_field" // a field the schema does not define
	CodeWrongType    = "wrong_type"    // e.g. a string where a number belongs
	CodeRequired     = "required"      // missing or empty
	CodeTooLong      = "too_long"      // over a length limit (code points)
)
