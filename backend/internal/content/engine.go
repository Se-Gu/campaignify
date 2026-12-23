package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Wave 1 (walking skeleton) implementation. It enforces "nothing empty" and
// the worst-case length limits in code points (D9), and recognises the
// placeholder syntax well enough to measure and render it. Not yet done
// (Wave 3): the URL allowlist, newline and control-character rules, the
// golden vectors, and SMSInfo (encoding, units, parts).

type engine struct {
	urlAllowlist []string
}

var _ Engine = (*engine)(nil)

// NewEngine returns the content engine. urlAllowlist is
// platform.Config.Content.URLAllowlist (not enforced yet in Wave 1).
func NewEngine(urlAllowlist []string) Engine {
	return &engine{urlAllowlist: slices.Clone(urlAllowlist)}
}

func (e *engine) Decode(raw []byte, lengths PlaceholderLengths) (Content, validation.Errors) {
	var c Content
	if errs := decodeStrict(raw, &c); len(errs) > 0 {
		return Content{}, errs
	}
	if errs := e.Validate(c, lengths); len(errs) > 0 {
		return c, errs
	}
	return c, nil
}

func (e *engine) Validate(c Content, lengths PlaceholderLengths) validation.Errors {
	var errs validation.Errors
	for _, f := range Fields() {
		text := c.Get(f)
		if strings.TrimSpace(text) == "" {
			errs = append(errs, validation.FieldError{Path: string(f), Code: validation.CodeRequired,
				Message: fmt.Sprintf("%s is empty", f)})
			continue
		}
		parts, perrs := parseTemplate(f, text)
		errs = append(errs, perrs...)
		if len(perrs) > 0 {
			continue // the worst case is undefined for a malformed template
		}
		if n := worstCase(parts, lengths); n > Limit(f) {
			errs = append(errs, validation.FieldError{Path: string(f), Code: validation.CodeTooLong,
				Message: fmt.Sprintf("%s is %d characters after worst-case rendering; the limit is %d", f, n, Limit(f))})
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

func (e *engine) Measure(c Content, lengths PlaceholderLengths) Measurement {
	measure := func(f Field) FieldMeasure {
		text := c.Get(f)
		m := FieldMeasure{Field: f, Length: utf8.RuneCountInString(text), Limit: Limit(f)}
		if parts, errs := parseTemplate(f, text); len(errs) == 0 {
			m.WorstCase = worstCase(parts, lengths)
		} else {
			m.WorstCase = m.Length
		}
		return m
	}
	return Measurement{
		SMS:          measure(FieldSMS),
		EmailSubject: measure(FieldEmailSubject),
		EmailBody:    measure(FieldEmailBody),
		// SMSInfo: Wave 3.
	}
}

func (e *engine) Render(template string, v Vars) string {
	parts, errs := parseTemplate("", template)
	if len(errs) > 0 {
		return template
	}
	var b strings.Builder
	for _, p := range parts {
		if !p.placeholder {
			b.WriteString(p.text)
			continue
		}
		if val := v[p.name]; val != "" {
			b.WriteString(val)
		} else {
			b.WriteString(p.fallback)
		}
	}
	return b.String()
}

func (e *engine) RenderEmailHTML(subject, body string, v Vars) string {
	esc := func(s string) string { return html.EscapeString(e.Render(s, v)) }
	var paras []string
	for _, p := range strings.Split(e.Render(body, v), "\n\n") {
		lines := strings.Split(p, "\n")
		for i, l := range lines {
			lines[i] = html.EscapeString(l)
		}
		paras = append(paras, "<p>"+strings.Join(lines, "<br>")+"</p>")
	}
	return "<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><title>" + esc(subject) +
		"</title></head>\n<body style=\"font-family:sans-serif;line-height:1.5\">\n" +
		strings.Join(paras, "\n") + "\n</body></html>\n"
}

func (e *engine) OutputSchema() map[string]any {
	str := map[string]any{"type": "string"}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			string(FieldSMS): str, string(FieldEmailSubject): str, string(FieldEmailBody): str,
		},
		// The order the model writes them in, which the stream relies on.
		"required":             []string{string(FieldSMS), string(FieldEmailSubject), string(FieldEmailBody)},
		"additionalProperties": false,
	}
}

// part is a run of literal text or one placeholder.
type part struct {
	placeholder bool
	text        string // literal text
	name        string
	fallback    string
}

// parseTemplate splits text into literal runs and placeholders
// ({{name}} or {{name|fallback}}). field is used only for error paths.
func parseTemplate(f Field, text string) ([]part, validation.Errors) {
	var parts []part
	var errs validation.Errors
	bad := func(code, format string, a ...any) {
		errs = append(errs, validation.FieldError{Path: string(f), Code: code, Message: fmt.Sprintf(format, a...)})
	}
	rest := text
	for {
		i := strings.Index(rest, "{{")
		if i < 0 {
			if rest != "" {
				parts = append(parts, part{text: rest})
			}
			break
		}
		if i > 0 {
			parts = append(parts, part{text: rest[:i]})
		}
		j := strings.Index(rest[i+2:], "}}")
		if j < 0 {
			bad(CodeMalformedPlaceholder, "%s has a \"{{\" without a closing \"}}\"", f)
			break
		}
		inner := rest[i+2 : i+2+j]
		rest = rest[i+2+j+2:]
		name, fallback, _ := strings.Cut(inner, "|")
		switch {
		case name == "" || strings.ContainsAny(name, "{} \t\n"):
			bad(CodeMalformedPlaceholder, "%s has a placeholder without a valid name: {{%s}}", f, inner)
		case strings.ContainsAny(fallback, "{}|"):
			bad(CodeMalformedPlaceholder, "the fallback of {{%s}} in %s may not contain {, } or |", name, f)
		case !slices.Contains(Placeholders, name):
			bad(CodeUnknownPlaceholder, "{{%s}} is not a known placeholder; use one of %s", name, strings.Join(Placeholders, ", "))
		default:
			parts = append(parts, part{placeholder: true, name: name, fallback: fallback})
		}
	}
	return parts, errs
}

// worstCase is the length in code points with every placeholder replaced
// by max(its longest real value, its fallback).
func worstCase(parts []part, lengths PlaceholderLengths) int {
	n := 0
	for _, p := range parts {
		if !p.placeholder {
			n += utf8.RuneCountInString(p.text)
			continue
		}
		n += max(lengths[p.name], utf8.RuneCountInString(p.fallback))
	}
	return n
}

// decodeStrict decodes one JSON object into v, rejecting unknown fields and
// trailing data. (encoding/json still matches names case-insensitively.)
func decodeStrict(raw []byte, v any) validation.Errors {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "the copy must be a JSON object"}}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var syn *json.SyntaxError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syn):
			return validation.Errors{{Code: validation.CodeInvalidJSON, Message: fmt.Sprintf("not valid JSON at byte %d: %v", syn.Offset, syn)}}
		case errors.As(err, &typ):
			return validation.Errors{{Path: typ.Field, Code: validation.CodeWrongType, Message: fmt.Sprintf("%s must be of type %s, not %s", typ.Field, typ.Type, typ.Value)}}
		case errors.Is(err, io.ErrUnexpectedEOF):
			return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "the JSON ends early"}}
		}
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			name = strings.Trim(name, `"`)
			return validation.Errors{{Path: name, Code: validation.CodeUnknownField, Message: fmt.Sprintf("%q is not a field of the copy", name)}}
		}
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: err.Error()}}
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return validation.Errors{{Code: validation.CodeInvalidJSON, Message: "unexpected data after the JSON object"}}
	}
	return nil
}
