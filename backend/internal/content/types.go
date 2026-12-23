// Package content validates, measures and renders campaign copy. Model
// output and human edits go through the same validator (architecture §7.3).
//
// Contract file (Wave 0): frozen after Gate 0. Implementations of Engine
// live in other files of this package.
package content

import "github.com/Se-Gu/campaignify/backend/internal/validation"

// Field names one part of the copy. They are also the JSON keys of Content
// and the "field" of content.delta events.
type Field string

const (
	FieldSMS          Field = "sms"
	FieldEmailSubject Field = "email_subject"
	FieldEmailBody    Field = "email_body"
)

// Fields lists the fields in the order the model writes them.
func Fields() []Field { return []Field{FieldSMS, FieldEmailSubject, FieldEmailBody} }

// Content is the campaign copy: the model's structured output and the body
// of PUT /api/campaigns/{id}/content. Templates may contain placeholders.
type Content struct {
	SMS          string `json:"sms"`
	EmailSubject string `json:"email_subject"`
	EmailBody    string `json:"email_body"` // plain text; rendered into fixed HTML
}

// Get returns one field's text.
func (c Content) Get(f Field) string {
	switch f {
	case FieldSMS:
		return c.SMS
	case FieldEmailSubject:
		return c.EmailSubject
	default:
		return c.EmailBody
	}
}

// Limits, in Unicode code points after worst-case rendering (D9).
const (
	MaxSMS     = 160
	MaxSubject = 80
	MaxBody    = 2000
)

// Limit returns a field's limit.
func Limit(f Field) int {
	switch f {
	case FieldSMS:
		return MaxSMS
	case FieldEmailSubject:
		return MaxSubject
	default:
		return MaxBody
	}
}

// Placeholders is the whitelist, in display order. Syntax (Insider's):
// {{name}} or {{name|fallback}}. The fallback is used when the value is
// empty; it may not contain "{", "}" or "|". Anything else between {{ and }}
// is an error.
var Placeholders = []string{"first_name", "last_name", "city"}

// PlaceholderLengths maps a placeholder to the longest real value among the
// audience, in code points (segment.Engine.PlaceholderMaxLengths). A
// placeholder counts as max(that length, its fallback's length).
type PlaceholderLengths map[string]int

// Vars are one recipient's placeholder values.
type Vars map[string]string

// Validation error codes, in addition to the validation.Code* decoder codes
// (validation.CodeRequired for an empty field, validation.CodeTooLong for a
// worst-case length over the limit).
const (
	CodeUnknownPlaceholder   = "unknown_placeholder"   // {{name}} not in Placeholders
	CodeMalformedPlaceholder = "malformed_placeholder" // unbalanced braces, empty name, bad fallback
	CodeURLNotAllowed        = "url_not_allowed"       // a URL whose domain is not on the allowlist
	CodeNewlineInSubject     = "newline_in_subject"
	CodeControlCharacter     = "control_character" // control characters other than \n (and \t in the body)
)

// Encoding is the SMS character set.
type Encoding string

const (
	GSM7 Encoding = "gsm7"
	UCS2 Encoding = "ucs2"
)

// FieldMeasure is one field's length.
type FieldMeasure struct {
	Field Field `json:"field"`
	// Length is the template's length in code points, placeholders as typed.
	Length int `json:"length"`
	// WorstCase is the length after worst-case rendering: each placeholder
	// replaced by max(longest real value, fallback) code points.
	WorstCase int `json:"worst_case"`
	Limit     int `json:"limit"`
}

// SMSInfo describes the SMS encoding, shown but not enforced (D9).
//
//   - Encoding is UCS-2 when the template's literal text or any fallback
//     holds a character outside the GSM-7 basic and extension tables;
//     otherwise GSM-7. Real values are unknown here: a name such as "Şule"
//     can still switch one recipient's SMS to UCS-2, which the preview
//     shows per recipient.
//   - Units: GSM-7 septets (extension characters such as € { } [ ] ~ \ | ^
//     count 2) or UCS-2 UTF-16 code units (an emoji counts 2). Each
//     placeholder counts as max(its longest real value, its fallback's
//     units), real values assumed 1 unit per character.
//   - Parts: 0 for an empty SMS; GSM-7 1 part up to 160 units, else
//     ceil(units/153); UCS-2 1 part up to 70 units, else ceil(units/67).
type SMSInfo struct {
	Encoding Encoding `json:"encoding"`
	Units    int      `json:"units"`
	Parts    int      `json:"parts"`
	// NonGSM lists the distinct characters that force UCS-2, in order of
	// first appearance (e.g. "ş", "ğ", "ı", "İ").
	NonGSM []string `json:"non_gsm"`
}

// Measurement is the live counter data for all three fields.
type Measurement struct {
	SMS          FieldMeasure `json:"sms"`
	EmailSubject FieldMeasure `json:"email_subject"`
	EmailBody    FieldMeasure `json:"email_body"`
	SMSInfo      SMSInfo      `json:"sms_info"`
}

// Engine is everything other packages need from content. Package content
// provides the implementation (constructor wired in cmd/*, taking the URL
// allowlist); tests of other packages may use a fake.
type Engine interface {
	// Decode parses raw JSON strictly (unknown fields rejected), then
	// validates it like Validate.
	Decode(raw []byte, lengths PlaceholderLengths) (Content, validation.Errors)
	// Validate checks every rule of §7.3 against the worst-case lengths.
	Validate(c Content, lengths PlaceholderLengths) validation.Errors
	// Measure returns lengths and SMS encoding for the live counters.
	Measure(c Content, lengths PlaceholderLengths) Measurement
	// Render replaces placeholders with v's values, or the fallback when a
	// value is empty, or "" when there is neither. It assumes a valid
	// template.
	Render(template string, v Vars) string
	// RenderEmailHTML renders subject and body into the fixed HTML email
	// template. Every piece of copy is HTML-escaped: model text never
	// becomes markup.
	RenderEmailHTML(subject, body string, v Vars) string
	// OutputSchema is the JSON Schema of Content for structured outputs.
	OutputSchema() map[string]any
}
