package content

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

const goldenPath = "../../../contracts/fixtures/content/golden.json"

// errSet turns errors into the sorted, de-duplicated "path:code" strings the
// golden vectors use.
func errSet(errs validation.Errors) []string {
	out := []string{}
	for _, e := range errs {
		out = append(out, e.Path+":"+e.Code)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func wantSet(want []string) []string {
	out := slices.Clone(want)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Every golden vector: the validator reports exactly the listed errors, the
// counters match field by field (length, worst case, limit, SMS encoding,
// units, parts, non-GSM characters), and Decode of the same copy agrees
// with Validate. The web counters run the same file.
func TestGoldenVectors(t *testing.T) {
	for _, v := range LoadGolden(t, goldenPath) {
		t.Run(v.Name, func(t *testing.T) {
			e := NewEngine(v.URLAllowlist)

			got, want := errSet(e.Validate(v.Content, v.Lengths)), wantSet(v.Expect.Errors)
			if !slices.Equal(got, want) {
				t.Errorf("errors = %v, want %v (%s)", got, want, v.Why)
			}

			m, wm := e.Measure(v.Content, v.Lengths), v.Expect.Measurement
			for _, c := range []struct {
				name      string
				got, want FieldMeasure
			}{{"sms", m.SMS, wm.SMS}, {"email_subject", m.EmailSubject, wm.EmailSubject}, {"email_body", m.EmailBody, wm.EmailBody}} {
				if c.got != c.want {
					t.Errorf("%s measure = %+v, want %+v", c.name, c.got, c.want)
				}
			}
			gi, wi := m.SMSInfo, wm.SMSInfo
			if gi.Encoding != wi.Encoding || gi.Units != wi.Units || gi.Parts != wi.Parts || !slices.Equal(gi.NonGSM, wi.NonGSM) {
				t.Errorf("sms_info = %+v, want %+v", gi, wi)
			}
			if gi.NonGSM == nil {
				t.Errorf("sms_info.non_gsm is nil; it must marshal as []")
			}

			raw, err := json.Marshal(v.Content)
			if err != nil {
				t.Fatal(err)
			}
			dec, derrs := e.Decode(raw, v.Lengths)
			if !slices.Equal(errSet(derrs), want) {
				t.Errorf("Decode errors = %v, want %v", errSet(derrs), want)
			}
			if len(want) == 0 && dec != v.Content {
				t.Errorf("Decode = %+v, want %+v", dec, v.Content)
			}
		})
	}
}

// --- negative cases: one per rule ------------------------------------------------

var typicalLengths = PlaceholderLengths{"first_name": 11, "last_name": 12, "city": 10}

func valid() Content {
	return Content{SMS: "Sepetin seni bekliyor.", EmailSubject: "Sepette indirim", EmailBody: "Merhaba, sepetindeki ürünler seni bekliyor."}
}

func with(f Field, text string) Content {
	c := valid()
	switch f {
	case FieldSMS:
		c.SMS = text
	case FieldEmailSubject:
		c.EmailSubject = text
	default:
		c.EmailBody = text
	}
	return c
}

func TestValidCopyHasNoErrors(t *testing.T) {
	e := NewEngine(nil)
	if errs := e.Validate(valid(), typicalLengths); errs != nil {
		t.Fatalf("valid copy: %v", errs)
	}
	// Every kind of correct placeholder, with and without a fallback and
	// with a fallback holding spaces, accents and punctuation.
	c := Content{
		SMS:          "{{first_name}} {{last_name|Bey/Hanım}} {{city|Türkiye, İstanbul}}!",
		EmailSubject: "{{first_name|}} için indirim",
		EmailBody:    "Merhaba {{first_name|değerli müşterimiz}},\n\n\tSepetin  seni bekliyor.\nSevgiler",
	}
	if errs := e.Validate(c, typicalLengths); errs != nil {
		t.Fatalf("placeholders: %v", errs)
	}
}

func TestEveryRuleHasANegativeCase(t *testing.T) {
	ornek := []string{"ornek.com"}
	cases := []struct {
		name    string
		allow   []string
		c       Content
		lengths PlaceholderLengths
		want    []string // "path:code", exactly
	}{
		// required
		{name: "empty sms", c: with(FieldSMS, ""), want: []string{"sms:required"}},
		{name: "blank subject", c: with(FieldEmailSubject, "   "), want: []string{"email_subject:required"}},
		{name: "blank body", c: with(FieldEmailBody, "\n\t "), want: []string{"email_body:required"}},
		{name: "all empty", c: Content{}, want: []string{"sms:required", "email_subject:required", "email_body:required"}},

		// unknown placeholders
		{name: "unknown in sms", c: with(FieldSMS, "Merhaba {{email}}"), want: []string{"sms:unknown_placeholder"}},
		{name: "unknown with fallback in subject", c: with(FieldEmailSubject, "{{phone|x}} indirim"), want: []string{"email_subject:unknown_placeholder"}},
		{name: "unknown in body", c: with(FieldEmailBody, "Merhaba {{full_name}}"), want: []string{"email_body:unknown_placeholder"}},

		// malformed placeholders
		{name: "unclosed", c: with(FieldSMS, "Merhaba {{first_name"), want: []string{"sms:malformed_placeholder"}},
		{name: "spaces around the name", c: with(FieldSMS, "Merhaba {{ first_name }}"), want: []string{"sms:malformed_placeholder"}},
		{name: "uppercase name", c: with(FieldEmailSubject, "{{First_Name}}"), want: []string{"email_subject:malformed_placeholder"}},
		{name: "hyphen in name", c: with(FieldSMS, "{{first-name}}"), want: []string{"sms:malformed_placeholder"}},
		{name: "name starts with a digit", c: with(FieldSMS, "{{1st}}"), want: []string{"sms:malformed_placeholder"}},
		{name: "empty name", c: with(FieldSMS, "a {{}} b"), want: []string{"sms:malformed_placeholder"}},
		{name: "empty name with fallback", c: with(FieldSMS, "{{|x}}"), want: []string{"sms:malformed_placeholder"}},
		{name: "two fallbacks", c: with(FieldEmailBody, "{{first_name|a|b}}"), want: []string{"email_body:malformed_placeholder"}},
		{name: "closing brace in fallback", c: with(FieldSMS, "{{first_name|a}b}}"), want: []string{"sms:malformed_placeholder"}},
		{name: "opening brace in fallback", c: with(FieldSMS, "{{first_name|a{b}}"), want: []string{"sms:malformed_placeholder"}},
		{name: "stray closing braces", c: with(FieldSMS, "Merhaba }} dünya"), want: []string{"sms:malformed_placeholder"}},
		{name: "single braces", c: with(FieldSMS, "Merhaba {first_name}"), want: []string{"sms:malformed_placeholder"}},
		{name: "triple braces", c: with(FieldSMS, "{{{first_name}}}"), want: []string{"sms:malformed_placeholder"}},
		{name: "nested", c: with(FieldSMS, "{{first_name|{{city}}}}"), want: []string{"sms:malformed_placeholder"}},

		// URLs
		{name: "url in sms", c: with(FieldSMS, "Detaylar: https://ornek.com/kampanya"), want: []string{"sms:url_not_allowed"}},
		{name: "url in subject", c: with(FieldEmailSubject, "Bak http://ornek.com"), want: []string{"email_subject:url_not_allowed"}},
		{name: "www in body", c: with(FieldEmailBody, "Bilgi için www.ornek.com adresine bak."), want: []string{"email_body:url_not_allowed"}},
		{name: "domain with a path", c: with(FieldSMS, "Bak ornek.com/kampanya"), want: []string{"sms:url_not_allowed"}},
		{name: "uppercase scheme", c: with(FieldSMS, "HTTPS://ORNEK.COM"), want: []string{"sms:url_not_allowed"}},
		{name: "other scheme", c: with(FieldSMS, "ftp://ornek.com/x"), want: []string{"sms:url_not_allowed"}},
		{name: "domain not on the allowlist", allow: ornek, c: with(FieldSMS, "https://evil.com/x"), want: []string{"sms:url_not_allowed"}},
		{name: "allowlisted name as a prefix of the host", allow: ornek, c: with(FieldSMS, "https://evilornek.com/x"), want: []string{"sms:url_not_allowed"}},
		{name: "allowlisted name as a subdomain of another host", allow: ornek, c: with(FieldSMS, "https://ornek.com.evil.com/x"), want: []string{"sms:url_not_allowed"}},
		{name: "allowlisted name in the user info", allow: ornek, c: with(FieldSMS, "https://ornek.com@evil.com/x"), want: []string{"sms:url_not_allowed"}},
		{name: "backslash ends the host", allow: ornek, c: with(FieldSMS, `https://evil.com\@ornek.com/x`), want: []string{"sms:url_not_allowed"}},
		{name: "placeholder in the host", allow: ornek, c: with(FieldSMS, "https://{{city}}.ornek.com/x"), want: []string{"sms:url_not_allowed"}},
		{name: "fallback assembles a scheme", c: with(FieldSMS, "htt{{first_name|ps}}://evil.com"), want: []string{"sms:url_not_allowed"}},
		{name: "fallback assembles a domain with a path", c: with(FieldSMS, "evil.com{{first_name|/x}}"), want: []string{"sms:url_not_allowed"}},

		// newline in the subject
		{name: "line feed in subject", c: with(FieldEmailSubject, "Sepette\nindirim"), want: []string{"email_subject:newline_in_subject"}},
		{name: "carriage return in subject", c: with(FieldEmailSubject, "Sepette\rindirim"), want: []string{"email_subject:newline_in_subject"}},
		{name: "line break in a fallback in the subject", c: with(FieldEmailSubject, "{{first_name|a\nb}}"), want: []string{"email_subject:newline_in_subject"}},

		// control characters
		{name: "tab in sms", c: with(FieldSMS, "Sepet\tindirim"), want: []string{"sms:control_character"}},
		{name: "tab in subject", c: with(FieldEmailSubject, "Sepet\tindirim"), want: []string{"email_subject:control_character"}},
		{name: "carriage return in sms", c: with(FieldSMS, "a\r\nb"), want: []string{"sms:control_character"}},
		{name: "bell in sms", c: with(FieldSMS, "Sepet \x07 indirim"), want: []string{"sms:control_character"}},
		{name: "NUL in body", c: with(FieldEmailBody, "a\x00b"), want: []string{"email_body:control_character"}},
		{name: "DEL in body", c: with(FieldEmailBody, "a\x7fb"), want: []string{"email_body:control_character"}},
		{name: "C1 control in subject", c: with(FieldEmailSubject, "a\u0085b"), want: []string{"email_subject:control_character"}},
		{name: "bidi override in sms", c: with(FieldSMS, "a\u202eb"), want: []string{"sms:control_character"}},
		{name: "line separator in body", c: with(FieldEmailBody, "a\u2028b"), want: []string{"email_body:control_character"}},
		{name: "invalid UTF-8 in body", c: with(FieldEmailBody, "a\xffb"), want: []string{"email_body:control_character"}},

		// length limits, in code points after the worst-case rendering
		{name: "sms 161", c: with(FieldSMS, strings.Repeat("a", 161)), want: []string{"sms:too_long"}},
		{name: "sms 161 two-byte letters", c: with(FieldSMS, strings.Repeat("ş", 161)), want: []string{"sms:too_long"}},
		{name: "subject 81", c: with(FieldEmailSubject, strings.Repeat("a", 81)), want: []string{"email_subject:too_long"}},
		{name: "body 2001", c: with(FieldEmailBody, strings.Repeat("Ü", 2001)), want: []string{"email_body:too_long"}},
		{name: "worst case of one placeholder", c: with(FieldSMS, strings.Repeat("a", 150)+"{{first_name}}"), lengths: PlaceholderLengths{"first_name": 11}, want: []string{"sms:too_long"}},
		{name: "worst case of two placeholders", c: with(FieldEmailSubject, strings.Repeat("a", 60)+"{{first_name}} {{city}}"), lengths: PlaceholderLengths{"first_name": 11, "city": 9}, want: []string{"email_subject:too_long"}},
		{name: "fallback longer than any value", c: with(FieldSMS, strings.Repeat("a", 150)+"{{first_name|"+strings.Repeat("b", 11)+"}}"), lengths: PlaceholderLengths{"first_name": 3}, want: []string{"sms:too_long"}},
		{name: "same placeholder counted every time", c: with(FieldSMS, strings.Repeat("{{first_name}}", 8)), lengths: PlaceholderLengths{"first_name": 21}, want: []string{"sms:too_long"}},

		// problems of one field are reported together
		{name: "three problems in one field", c: with(FieldSMS, "{{email}} https://x.com/a \t"), want: []string{"sms:unknown_placeholder", "sms:url_not_allowed", "sms:control_character"}},
		{name: "problems in all fields", c: Content{SMS: "{{x}}", EmailSubject: "a\nb", EmailBody: ""}, want: []string{"sms:unknown_placeholder", "email_subject:newline_in_subject", "email_body:required"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lengths := tc.lengths
			if lengths == nil {
				lengths = typicalLengths
			}
			got := errSet(NewEngine(tc.allow).Validate(tc.c, lengths))
			if want := wantSet(tc.want); !slices.Equal(got, want) {
				t.Errorf("errors = %v, want %v", got, want)
			}
		})
	}
}

// The limits are inclusive, and counted in code points, never bytes.
func TestLimitsAreInclusiveCodePoints(t *testing.T) {
	e := NewEngine(nil)
	for _, tc := range []struct {
		name string
		c    Content
	}{
		{"sms 160", with(FieldSMS, strings.Repeat("a", 160))},
		{"sms 160 two-byte letters", with(FieldSMS, strings.Repeat("ş", 160))},
		{"sms 160 emoji", with(FieldSMS, strings.Repeat("🎉", 160))},
		{"subject 80", with(FieldEmailSubject, strings.Repeat("İ", 80))},
		{"body 2000", with(FieldEmailBody, strings.Repeat("ü", 2000))},
		{"worst case exactly 160", with(FieldSMS, strings.Repeat("a", 149)+"{{first_name}}")},
	} {
		if errs := e.Validate(tc.c, PlaceholderLengths{"first_name": 11}); errs != nil {
			t.Errorf("%s: %v", tc.name, errs)
		}
	}
}

func TestURLAllowlistIsNormalised(t *testing.T) {
	e := NewEngine([]string{"  Ornek.COM ", "", "*.sub.test", ".dot.test"})
	for _, u := range []string{"https://ornek.com/x", "https://a.ORNEK.com:8080/x?y=1#z", "www.ornek.com", "https://x.sub.test/", "https://dot.test/"} {
		if errs := e.Validate(with(FieldSMS, "Bak "+u+" ."), nil); errs != nil {
			t.Errorf("%s: %v", u, errs)
		}
	}
	for _, u := range []string{"https://sub.test.evil.com/", "https://test/", "https://x.test/"} {
		if errs := e.Validate(with(FieldSMS, "Bak "+u), nil); len(errs) == 0 {
			t.Errorf("%s was accepted", u)
		}
	}
	// A bare domain with no path is prose, not a link.
	if errs := NewEngine(nil).Validate(with(FieldSMS, "Bizi ornek.com üzerinden bul"), nil); errs != nil {
		t.Errorf("bare domain: %v", errs)
	}
}

// Error messages are specific enough to feed back to the model.
func TestErrorMessagesAreSpecific(t *testing.T) {
	e := NewEngine(nil)
	errs := e.Validate(Content{
		SMS:          strings.Repeat("a", 150) + "{{first_name}} {{email}}",
		EmailSubject: "x",
		EmailBody:    "a {{first_name",
	}, PlaceholderLengths{"first_name": 20})
	text := errs.Error()
	for _, want := range []string{"{{email}}", "{{first_name}}, {{last_name}}, {{city}}", "after worst-case rendering", "the limit is 160", "without a closing"} {
		if !strings.Contains(text, want) {
			t.Errorf("errors %q lack %q", text, want)
		}
	}
}

// --- measurement ---------------------------------------------------------------

func TestMeasureCountsCodePointsAndTreatsBrokenTemplatesAsText(t *testing.T) {
	e := NewEngine(nil)
	m := e.Measure(Content{SMS: "Şule 🎉 {{city|Ankara}} {{x", EmailSubject: "{{first_name}}", EmailBody: ""}, PlaceholderLengths{"first_name": 9, "city": 4})
	// 7 code points of "Şule 🎉 ", the 15 of the placeholder as typed, 4 of " {{x".
	// Worst case: 7, the fallback's 6 (longer than the longest city, 4), and
	// the unclosed "{{x" as the text it is.
	if m.SMS.Length != 26 || m.SMS.WorstCase != 17 || m.SMS.Limit != 160 {
		t.Errorf("sms measure %+v", m.SMS)
	}
	if m.EmailSubject.Length != 14 || m.EmailSubject.WorstCase != 9 || m.EmailSubject.Limit != 80 {
		t.Errorf("subject measure %+v", m.EmailSubject)
	}
	if m.EmailBody.Length != 0 || m.EmailBody.WorstCase != 0 || m.EmailBody.Limit != 2000 {
		t.Errorf("body measure %+v", m.EmailBody)
	}
}

func TestSMSPartsBoundaries(t *testing.T) {
	for _, tc := range []struct {
		units int
		enc   Encoding
		want  int
	}{
		{0, GSM7, 0}, {1, GSM7, 1}, {160, GSM7, 1}, {161, GSM7, 2}, {306, GSM7, 2}, {307, GSM7, 3},
		{0, UCS2, 0}, {70, UCS2, 1}, {71, UCS2, 2}, {134, UCS2, 2}, {135, UCS2, 3},
	} {
		if got := smsParts(tc.units, tc.enc); got != tc.want {
			t.Errorf("smsParts(%d, %s) = %d, want %d", tc.units, tc.enc, got, tc.want)
		}
	}
}

func TestSMSEncodingOfCharacters(t *testing.T) {
	for _, tc := range []struct {
		text  string
		enc   Encoding
		units int
	}{
		{"Merhaba dünya! ÖÜÇ äöü", GSM7, 22},
		{"fiyat 5€", GSM7, 9},
		{`[a]{b}\~^|`, GSM7, 18},
		{"line\nbreak", GSM7, 10},
		{"{{first_name}}", GSM7, 18},
		{"şğıİŞĞ", UCS2, 6},
		{"ç", UCS2, 1},
		{"🎉", UCS2, 2},
		{"a\tb", UCS2, 3},
		{"“quoted”", UCS2, 8},
	} {
		info := RenderedSMSInfo(tc.text)
		if info.Encoding != tc.enc || info.Units != tc.units {
			t.Errorf("%q: %s %d units, want %s %d", tc.text, info.Encoding, info.Units, tc.enc, tc.units)
		}
	}
	if info := RenderedSMSInfo(""); info.Parts != 0 || info.Units != 0 || info.Encoding != GSM7 || info.NonGSM == nil {
		t.Errorf("empty SMS: %+v", info)
	}
}
