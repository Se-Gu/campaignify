package adversarial

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/httpapi"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Length is counted in Unicode code points, after worst-case placeholder
// rendering (architecture §7.3, docs/api.md "Counting rules"): SMS <= 160,
// subject <= 80, body <= 2000. Not bytes, not UTF-16 units, not grapheme
// clusters.

// unit is a string with a known number of code points.
type unit struct {
	name string
	s    string
	cps  int // code points in one repetition, counted by hand
}

var units = []unit{
	{"ascii", "a", 1},
	{"emoji_bmp_plus_astral", "😀", 1},
	{"supplementary_han", "𠜎", 1},
	{"turkish_capital_dotted_I", "İ", 1},
	{"turkish_dotless_i", "ı", 1},
	{"turkish_s_cedilla", "ş", 1},
	{"decomposed_dotted_capital_I", "I\u0307", 2},
	{"combining_acute", "e\u0301", 2},
	{"three_combining_marks", "a\u0301\u0302\u0303", 4},
	{"zwj_family", "👨\u200d👩\u200d👧", 5},
	{"skin_tone_emoji", "👍🏽", 2},
	{"regional_indicator_flag", "🇹🇷", 2},
	{"keycap", "1\ufe0f\u20e3", 3},
	{"arabic_letters", "مرحبا", 5},
}

// fill returns text of exactly n code points built from repetitions of u,
// padded with ASCII "a" when n is not a multiple of u.cps.
func fill(u unit, n int) string {
	reps := n / u.cps
	return strings.Repeat(u.s, reps) + strings.Repeat("a", n-reps*u.cps)
}

func codes(errs validation.Errors) []string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Path+":"+e.Code)
	}
	return out
}

func hasCode(errs validation.Errors, path, code string) bool {
	for _, e := range errs {
		if e.Path == path && e.Code == code {
			return true
		}
	}
	return false
}

func hasPath(errs validation.Errors, path string) bool {
	for _, e := range errs {
		if e.Path == path {
			return true
		}
	}
	return false
}

func okCopy() content.Content {
	return content.Content{SMS: "Merhaba", EmailSubject: "Indirim", EmailBody: "Merhaba, indirim seni bekliyor."}
}

// Exactly at the limit is valid, one over is too_long, for every kind of
// character, in the SMS, the subject and the body.
func TestLimitsAreCodePointsAtAndOverTheBoundary(t *testing.T) {
	t.Parallel()
	eng := content.NewEngine(nil)
	for _, f := range []content.Field{content.FieldSMS, content.FieldEmailSubject, content.FieldEmailBody} {
		limit := content.Limit(f)
		for _, u := range units {
			t.Run(string(f)+"/"+u.name, func(t *testing.T) {
				set := func(text string) content.Content {
					c := okCopy()
					switch f {
					case content.FieldSMS:
						c.SMS = text
					case content.FieldEmailSubject:
						c.EmailSubject = text
					default:
						c.EmailBody = text
					}
					return c
				}
				at := fill(u, limit)
				if errs := eng.Validate(set(at), nil); len(errs) != 0 {
					t.Errorf("exactly %d code points of %s: errors %v, want none", limit, u.name, codes(errs))
				}
				if m := eng.Measure(set(at), nil); measured(m, f).Length != limit || measured(m, f).WorstCase != limit {
					t.Errorf("measure = %+v, want length and worst case %d", measured(m, f), limit)
				}
				over := fill(u, limit+1)
				if errs := eng.Validate(set(over), nil); !hasCode(errs, string(f), validation.CodeTooLong) {
					t.Errorf("%d code points of %s: errors %v, want too_long on %s", limit+1, u.name, codes(errs), f)
				}
				// One over by a single trailing character, whatever came before.
				if errs := eng.Validate(set(fill(u, limit)+"x"), nil); !hasCode(errs, string(f), validation.CodeTooLong) {
					t.Errorf("%s + 1 trailing char: errors %v, want too_long", u.name, codes(errs))
				}
			})
		}
	}
}

func measured(m content.Measurement, f content.Field) content.FieldMeasure {
	switch f {
	case content.FieldSMS:
		return m.SMS
	case content.FieldEmailSubject:
		return m.EmailSubject
	}
	return m.EmailBody
}

// Bytes and UTF-16 units must not decide: 160 two-byte letters and 160 emoji
// (320 UTF-16 units) are 160 characters and are accepted by the validator
// (the UI shows the UCS-2 part count; the case's limit is "160 characters").
func TestMultiByteTextIsNotPenalisedByBytesOrUTF16Units(t *testing.T) {
	t.Parallel()
	eng := content.NewEngine(nil)
	for _, text := range []string{strings.Repeat("ş", 160), strings.Repeat("😀", 160), strings.Repeat("İ", 160)} {
		c := okCopy()
		c.SMS = text
		if errs := eng.Validate(c, nil); len(errs) != 0 {
			t.Errorf("160 code points rejected: %v", codes(errs))
		}
	}
	c := okCopy()
	c.EmailSubject = strings.Repeat("😀", 80)
	if errs := eng.Validate(c, nil); len(errs) != 0 {
		t.Errorf("80 emoji subject rejected: %v", codes(errs))
	}
	c.EmailSubject = strings.Repeat("😀", 81)
	if errs := eng.Validate(c, nil); !hasCode(errs, "email_subject", validation.CodeTooLong) {
		t.Errorf("81 emoji subject accepted: %v", codes(errs))
	}
}

// A right-to-left mark is one code point. It is not a control character in
// Unicode terms (category Cf), so the strict reading is that it counts as one
// and is not itself a length error; the validator may still refuse it as a
// bidi control. Either way the length verdict must be by code points.
func TestRTLMarkCountsAsOneCodePoint(t *testing.T) {
	t.Parallel()
	eng := content.NewEngine(nil)
	for _, mark := range []string{"\u200f", "\u200e", "\u061c"} {
		c := okCopy()
		c.SMS = strings.Repeat("a", 159) + mark // 160 code points
		if errs := eng.Validate(c, nil); hasCode(errs, "sms", validation.CodeTooLong) {
			t.Errorf("mark U+%04X: 159 letters + 1 mark = 160 code points reported too_long", []rune(mark)[0])
		}
		c.SMS = strings.Repeat("a", 160) + mark // 161
		if errs := eng.Validate(c, nil); !hasCode(errs, "sms", validation.CodeTooLong) {
			t.Errorf("mark U+%04X: 161 code points not reported too_long: %v", []rune(mark)[0], codes(errs))
		}
	}
}

// Worst-case placeholder expansion: each placeholder counts as the longer of
// its longest real value and its fallback, in code points, every time it
// appears.
func TestWorstCasePlaceholderExpansion(t *testing.T) {
	t.Parallel()
	eng := content.NewEngine(nil)
	lengths := content.PlaceholderLengths{"first_name": 25, "last_name": 12, "city": 9}
	fallback30 := strings.Repeat("ş", 30)
	family := "👨\u200d👩\u200d👧" // 5 code points

	cases := []struct {
		name      string
		template  func(literal string) string
		literal   int // code points of literal text added by the test
		perFill   int // worst-case code points the placeholders add
		wantOKAt  int // the literal length that lands exactly on 160
		lengthsIn content.PlaceholderLengths
	}{
		{"real_value_longer_than_fallback", func(l string) string { return l + "{{first_name|Hi}}" }, 0, 25, 135, lengths},
		{"fallback_longer_than_real_value", func(l string) string { return l + "{{first_name|" + fallback30 + "}}" }, 0, 30, 130, lengths},
		{"fallback_of_zwj_sequence", func(l string) string { return l + "{{last_name|" + family + "}}" }, 0, 12, 148, lengths}, // 12 > 5
		{"fallback_zwj_beats_short_value", func(l string) string { return l + "{{city|" + family + family + "}}" }, 0, 10, 150, content.PlaceholderLengths{"city": 2}},
		{"two_placeholders", func(l string) string { return l + "{{first_name}}{{last_name}}" }, 0, 37, 123, lengths},
		{"same_placeholder_three_times", func(l string) string { return l + "{{city}}{{city}}{{city}}" }, 0, 27, 133, lengths},
		{"no_known_value_and_no_fallback_counts_zero", func(l string) string { return l + "{{first_name}}" }, 0, 0, 160, content.PlaceholderLengths{}},
		{"same_real_value_as_first_case", func(l string) string { return l + "{{first_name}}" }, 0, 25, 135, content.PlaceholderLengths{"first_name": 25}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			at := tc.template(strings.Repeat("ı", tc.wantOKAt)) // dotless ı: multi-byte, 1 code point
			c := okCopy()
			c.SMS = at
			if errs := eng.Validate(c, tc.lengthsIn); len(errs) != 0 {
				t.Errorf("literal %d + placeholders %d = 160 exactly: errors %v, want none", tc.wantOKAt, tc.perFill, codes(errs))
			}
			if got := eng.Measure(c, tc.lengthsIn).SMS.WorstCase; got != 160 {
				t.Errorf("worst case = %d, want 160", got)
			}
			c.SMS = tc.template(strings.Repeat("ı", tc.wantOKAt+1))
			if errs := eng.Validate(c, tc.lengthsIn); !hasCode(errs, "sms", validation.CodeTooLong) {
				t.Errorf("one code point over: errors %v, want too_long", codes(errs))
			}
			// The same in the subject, at 80.
			s := okCopy()
			s.EmailSubject = tc.template(strings.Repeat("ı", 80-tc.perFill))
			if errs := eng.Validate(s, tc.lengthsIn); hasCode(errs, "email_subject", validation.CodeTooLong) {
				t.Errorf("subject exactly 80 after expansion reported too_long")
			}
			s.EmailSubject = tc.template(strings.Repeat("ı", 80-tc.perFill+1))
			if errs := eng.Validate(s, tc.lengthsIn); !hasCode(errs, "email_subject", validation.CodeTooLong) {
				t.Errorf("subject 81 after expansion: errors %v, want too_long", codes(errs))
			}
		})
	}
}

// The typed length counts placeholders as typed; the worst case counts them
// expanded. The two differ and the limit applies to the worst case.
func TestMeasureReportsTypedLengthAndWorstCase(t *testing.T) {
	t.Parallel()
	eng := content.NewEngine(nil)
	c := okCopy()
	c.SMS = "Hi {{first_name}}!" // 3 + 14 + 1 = 18 typed
	m := eng.Measure(c, content.PlaceholderLengths{"first_name": 25})
	if m.SMS.Length != 18 || m.SMS.WorstCase != 3+25+1 || m.SMS.Limit != 160 {
		t.Errorf("sms measure = %+v, want length 18, worst case 29, limit 160", m.SMS)
	}
	if m.EmailSubject.Limit != 80 || m.EmailBody.Limit != 2000 {
		t.Errorf("limits = %d, %d; want 80 and 2000", m.EmailSubject.Limit, m.EmailBody.Limit)
	}
}

// SMS encoding and part counts, as documented in content/types.go: GSM-7
// counts septets (extension characters count 2); UCS-2 counts UTF-16 units
// (an emoji is 2). They are shown, not enforced.
func TestSMSEncodingAndParts(t *testing.T) {
	t.Parallel()
	eng := content.NewEngine(nil)
	cases := []struct {
		name  string
		sms   string
		enc   content.Encoding
		units int
		parts int
	}{
		{"gsm_160", strings.Repeat("a", 160), content.GSM7, 160, 1},
		{"gsm_161_splits", strings.Repeat("a", 161), content.GSM7, 161, 2},
		{"gsm_extension_counts_two", strings.Repeat("€", 80), content.GSM7, 160, 1},
		{"gsm_extension_over", strings.Repeat("€", 81), content.GSM7, 162, 2},
		{"turkish_s_cedilla_is_ucs2", strings.Repeat("ş", 70), content.UCS2, 70, 1},
		{"turkish_71_splits", strings.Repeat("ş", 71), content.UCS2, 71, 2},
		{"turkish_dotted_I_is_ucs2", "İstanbul", content.UCS2, 8, 1},
		{"emoji_is_two_units", strings.Repeat("😀", 35), content.UCS2, 70, 1},
		{"emoji_36_splits", strings.Repeat("😀", 36), content.UCS2, 72, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := okCopy()
			c.SMS = tc.sms
			info := eng.Measure(c, nil).SMSInfo
			if info.Encoding != tc.enc || info.Units != tc.units || info.Parts != tc.parts {
				t.Errorf("sms info = %+v; want %s, %d units, %d parts", info, tc.enc, tc.units, tc.parts)
			}
		})
	}
}

// Through the API with real Postgres: the worst case comes from the audience.
// The longest first name among reachable users is 25 code points (İ × 25, a
// two-byte letter that PostgreSQL's char_length counts as one). The unreachable
// user's 60-character name must not widen the worst case, because they will
// never receive a message.
func TestWorstCaseUsesTheReachableAudiencesLongestValues(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	st.seedAudience()
	c := st.create(hostileBrief)
	r := st.putSegment(c.ID, istanbulRule)
	if r.Status != http.StatusOK {
		t.Fatalf("put segment: %d %s", r.Status, r.Body)
	}
	got := r.campaign(t).Segment.PlaceholderLengths
	if got["first_name"] != 25 {
		t.Errorf("placeholder_lengths.first_name = %d, want 25 (user 10, 60 code points, is unreachable)", got["first_name"])
	}
	if got["city"] != 8 { // İstanbul
		t.Errorf("placeholder_lengths.city = %d, want 8", got["city"])
	}

	put := func(sms string) resp {
		b := copyJSON(content.FieldSMS, sms)
		return st.putContent(c.ID, b)
	}
	atLimit := strings.Repeat("x", 135) + "{{first_name}}" // 135 + 25
	if r := put(atLimit); r.Status != http.StatusOK {
		t.Fatalf("exactly 160 after worst-case rendering: status %d: %s", r.Status, r.Body)
	}
	over := strings.Repeat("x", 136) + "{{first_name}}"
	r = put(over)
	if r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("161 after worst-case rendering: status %d, want 422: %s", r.Status, r.Body)
	}
	if e := r.errBody(t); e.Code != httpapi.CodeValidationFailed || !hasField(e, validation.CodeTooLong, "sms") {
		t.Errorf("error = %+v, want validation_failed with too_long on sms", e)
	}

	// The counters the UI shows agree with the validator.
	if r := put(atLimit); r.Status != http.StatusOK {
		t.Fatal(r.Body)
	}
	pr := st.do("GET", "/api/campaigns/"+c.ID+"/preview?n=3", "", nil)
	if pr.Status != http.StatusOK {
		t.Fatalf("preview: %d %s", pr.Status, pr.Body)
	}
	var prev httpapi.PreviewResponse
	if err := jsonUnmarshal(pr.Body, &prev); err != nil {
		t.Fatal(err)
	}
	if prev.Measurement.SMS.WorstCase != 160 || prev.Measurement.SMS.Limit != 160 {
		t.Errorf("preview measurement = %+v, want worst case 160 of 160", prev.Measurement.SMS)
	}
	for _, s := range prev.Samples {
		if s.SMS != nil && s.SMS.Length > 160 {
			t.Errorf("rendered SMS of user %d has %d code points, over the limit", s.UserID, s.SMS.Length)
		}
	}
}

// A user with a name made of combining marks counts by code points: ten
// "e + acute" pairs are 20 code points although they read as 10 letters.
func TestCombiningMarkNamesCountByCodePoints(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	name := strings.Repeat("e\u0301", 10) // 20 code points
	if _, err := st.pool.Exec(contextBackground(), `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		                   gdpr_optin, sms_optin, email_optin) VALUES
		(1, $1, 'x', 'a@example.com', '+905551110001', 'İstanbul', 'TR', 'tr', 'female', true, true, true)`, name); err != nil {
		t.Fatal(err)
	}
	c := st.create(hostileBrief)
	r := st.putSegment(c.ID, istanbulRule)
	if r.Status != http.StatusOK {
		t.Fatalf("put segment: %d %s", r.Status, r.Body)
	}
	if got := r.campaign(t).Segment.PlaceholderLengths["first_name"]; got != 20 {
		t.Fatalf("placeholder_lengths.first_name = %d, want 20 code points", got)
	}
	if r := st.putContent(c.ID, copyJSON(content.FieldSMS, strings.Repeat("x", 140)+"{{first_name}}")); r.Status != http.StatusOK {
		t.Errorf("140 + 20 = 160: status %d: %s", r.Status, r.Body)
	}
	if r := st.putContent(c.ID, copyJSON(content.FieldSMS, strings.Repeat("x", 141)+"{{first_name}}")); r.Status != http.StatusUnprocessableEntity {
		t.Errorf("141 + 20 = 161: status %d, want 422: %s", r.Status, r.Body)
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func contextBackground() context.Context { return context.Background() }
