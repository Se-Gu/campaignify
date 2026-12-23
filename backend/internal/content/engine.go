package content

import (
	"unicode/utf8"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// engine implements Engine. It holds only the URL allowlist, so it is safe
// for concurrent use. The rules live in placeholder.go (syntax, worst-case
// length), validate.go (characters, URLs, limits), sms.go (encoding),
// render.go and decode.go.
type engine struct {
	urlAllowlist []string
}

var _ Engine = (*engine)(nil)

// NewEngine returns the content engine. urlAllowlist is
// platform.Config.Content.URLAllowlist: domains whose URLs (and their
// subdomains') may appear in the copy. Empty means no URL is allowed.
func NewEngine(urlAllowlist []string) Engine {
	return &engine{urlAllowlist: normaliseAllowlist(urlAllowlist)}
}

func (e *engine) Decode(raw []byte, lengths PlaceholderLengths) (Content, validation.Errors) {
	c, errs := decodeContent(raw)
	if len(errs) > 0 {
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
		errs = append(errs, e.validateField(f, c.Get(f), lengths)...)
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

func (e *engine) Measure(c Content, lengths PlaceholderLengths) Measurement {
	measure := func(f Field) FieldMeasure {
		text := c.Get(f)
		parts, _ := parseTemplate(f, text)
		return FieldMeasure{Field: f, Length: utf8.RuneCountInString(text), WorstCase: worstCase(parts, lengths), Limit: Limit(f)}
	}
	smsParts, _ := parseTemplate(FieldSMS, c.SMS)
	return Measurement{
		SMS:          measure(FieldSMS),
		EmailSubject: measure(FieldEmailSubject),
		EmailBody:    measure(FieldEmailBody),
		SMSInfo:      smsInfo(smsParts, lengths),
	}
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
