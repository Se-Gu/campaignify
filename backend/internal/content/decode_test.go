package content

import (
	"slices"
	"strings"
	"testing"
)

const okJSON = `{"sms":"Sepetin seni bekliyor.","email_subject":"Sepette indirim","email_body":"Merhaba, sepetindeki ürünler seni bekliyor."}`

func TestDecodeAcceptsValidCopy(t *testing.T) {
	for _, raw := range []string{
		okJSON,
		"  \n" + okJSON + "\n  ",
		`{"email_body":"Merhaba, sepetindeki ürünler seni bekliyor.","sms":"Sepetin seni bekliyor.","email_subject":"Sepette indirim"}`,
		`{"sm\u0073":"Sepetin seni bekliyor.","email_subject":"Sepette indirim","email_body":"Merhaba, sepetindeki ürünler seni bekliyor."}`,
	} {
		got, errs := NewEngine(nil).Decode([]byte(raw), typicalLengths)
		if errs != nil || got != valid() {
			t.Errorf("Decode(%s) = %+v, %v", raw, got, errs)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	body := `"email_subject":"Sepette indirim","email_body":"Merhaba, sepetindeki ürünler seni bekliyor."`
	cases := []struct {
		name string
		raw  string
		want []string
		hint string
	}{
		// exact field names
		{name: "uppercase name", raw: `{"SMS":"a",` + body + `}`, want: []string{"SMS:unknown_field"}, hint: `did you mean "sms"`},
		{name: "capitalised name", raw: `{"sms":"a","Email_Subject":"b","email_body":"c"}`, want: []string{"Email_Subject:unknown_field"}, hint: `did you mean "email_subject"`},
		{name: "camel case name", raw: `{"sms":"a","emailSubject":"b",` + `"email_body":"c"}`, want: []string{"emailSubject:unknown_field"}},
		{name: "case variant next to the real field", raw: `{"sms":"a","SMS":"b",` + body + `}`, want: []string{"SMS:unknown_field"}},

		// unknown fields
		{name: "unknown field", raw: `{"sms":"a",` + body + `,"whatsapp":"x"}`, want: []string{"whatsapp:unknown_field"}, hint: "the fields are sms, email_subject, email_body"},
		{name: "unknown field with an object value", raw: `{"sms":"a",` + body + `,"extra":{"a":[1,{"b":null}]}}`, want: []string{"extra:unknown_field"}},

		// duplicate keys
		{name: "duplicate key", raw: `{"sms":"a","sms":"b",` + body + `}`, want: []string{"sms:invalid_json"}, hint: "more than once"},
		{name: "duplicate through an escape", raw: `{"sms":"a","sm\u0073":"b",` + body + `}`, want: []string{"sms:invalid_json"}},

		// types
		{name: "number", raw: `{"sms":5,` + body + `}`, want: []string{"sms:wrong_type"}},
		{name: "boolean", raw: `{"sms":true,` + body + `}`, want: []string{"sms:wrong_type"}},
		{name: "array", raw: `{"sms":["a"],` + body + `}`, want: []string{"sms:wrong_type"}},
		{name: "object", raw: `{"sms":{"a":1},` + body + `}`, want: []string{"sms:wrong_type"}},

		// absent
		{name: "missing field", raw: `{"sms":"a","email_subject":"b"}`, want: []string{"email_body:required"}},
		{name: "null field", raw: `{"sms":null,` + body + `}`, want: []string{"sms:required"}},
		{name: "empty object", raw: `{}`, want: []string{"sms:required", "email_subject:required", "email_body:required"}},

		// not an object, not JSON
		{name: "empty input", raw: ``, want: []string{":invalid_json"}},
		{name: "array", raw: `[]`, want: []string{":invalid_json"}},
		{name: "string", raw: `"sms"`, want: []string{":invalid_json"}},
		{name: "null", raw: `null`, want: []string{":invalid_json"}},
		{name: "truncated", raw: `{"sms":"a",`, want: []string{":invalid_json"}},
		{name: "missing colon", raw: `{"sms" "a"}`, want: []string{":invalid_json"}},
		{name: "trailing data", raw: okJSON + ` {}`, want: []string{":invalid_json"}},
		{name: "two objects", raw: okJSON + okJSON, want: []string{":invalid_json"}},
		{name: "trailing garbage", raw: okJSON + ` x`, want: []string{":invalid_json"}},

		// content rules still apply to what decodes
		{name: "too long", raw: `{"sms":"` + strings.Repeat("a", 161) + `",` + body + `}`, want: []string{"sms:too_long"}},
		{name: "unknown placeholder", raw: `{"sms":"{{email}}",` + body + `}`, want: []string{"sms:unknown_placeholder"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, errs := NewEngine(nil).Decode([]byte(tc.raw), typicalLengths)
			if want := wantSet(tc.want); !slices.Equal(errSet(errs), want) {
				t.Fatalf("errors = %v, want %v (%v)", errSet(errs), want, errs)
			}
			if tc.hint != "" && !strings.Contains(errs.Error(), tc.hint) {
				t.Errorf("errors %q lack %q", errs.Error(), tc.hint)
			}
			// A document that is not shaped like the copy yields no copy at
			// all, never a copy built from the fields that happened to match.
			for _, e := range errs {
				if (e.Code == "unknown_field" || e.Code == "wrong_type" || e.Code == "invalid_json") && got != (Content{}) {
					t.Errorf("Decode returned %+v with a %s error", got, e.Code)
				}
			}
		})
	}
}

// encoding/json alone would have accepted "SMS" as "sms". Pin that this
// decoder does not, and that nothing is stored under the wrong name.
func TestDecodeNeverMatchesFieldNamesCaselessly(t *testing.T) {
	got, errs := NewEngine(nil).Decode([]byte(`{"SMS":"a","EMAIL_SUBJECT":"b","Email_Body":"c"}`), nil)
	if got != (Content{}) {
		t.Errorf("decoded %+v from wrongly cased names", got)
	}
	if want := []string{"EMAIL_SUBJECT:unknown_field", "Email_Body:unknown_field", "SMS:unknown_field"}; !slices.Equal(errSet(errs), want) {
		t.Errorf("errors = %v, want %v", errSet(errs), want)
	}
}

func TestDecodeSchemaMatchesContentFields(t *testing.T) {
	schema := NewEngine(nil).OutputSchema()
	props, _ := schema["properties"].(map[string]any)
	for _, f := range Fields() {
		if _, ok := props[string(f)]; !ok {
			t.Errorf("schema lacks %s", f)
		}
		if !contentFields[string(f)] {
			t.Errorf("decoder lacks %s", f)
		}
	}
	if len(props) != len(Fields()) || schema["additionalProperties"] != false {
		t.Errorf("schema %v", schema)
	}
}
