package adversarial

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/httpapi"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// What these tests attack (architecture §7.2, §7.3, §7.4, §7.5): the model is
// untrusted. Whatever it emits, the backend must reject it with the specific
// validation error, make at most MaxRepairs repair attempts, feed the exact
// error back, and never persist an invalid rule or copy.

const hostileBrief = "İstanbul'da son 30 günde sepete ürün ekleyip satın almayan kullanıcılara %20 indirim"

// campaignRow is the part of a campaigns row that must stay untouched when a
// generation fails.
type campaignRow struct {
	Rule, SMS, Subject, Body *string
	Version                  int
	Status                   string
}

func (s *stack) row(id string) campaignRow {
	s.t.Helper()
	var r campaignRow
	var rule []byte
	err := s.pool.QueryRow(context.Background(),
		`SELECT rule, sms_template, email_subject, email_body, version, status FROM campaigns WHERE id = $1`, id).
		Scan(&rule, &r.SMS, &r.Subject, &r.Body, &r.Version, &r.Status)
	if err != nil {
		s.t.Fatal(err)
	}
	if rule != nil {
		str := string(rule)
		r.Rule = &str
	}
	return r
}

// generations returns (rows, valid rows) recorded in llm_generations.
func (s *stack) generations(id, kind string) (total, valid int) {
	s.t.Helper()
	err := s.pool.QueryRow(context.Background(),
		`SELECT count(*), count(*) FILTER (WHERE valid) FROM llm_generations WHERE campaign_id = $1 AND kind = $2`,
		id, kind).Scan(&total, &valid)
	if err != nil {
		s.t.Fatal(err)
	}
	return total, valid
}

// --- hostile segment rules ---------------------------------------------------

// good is a valid condition used as the harmless neighbour of a hostile one.
var good = cityIs("İstanbul")

func nest(open, shut string, depth int) string {
	return strings.Repeat(open, depth) + strings.Repeat(shut, depth)
}

type hostileRule struct {
	name string
	raw  string
	// codes: at least one of these codes must be reported, at a path that
	// starts with path (when path is non-empty).
	codes []string
	path  string
}

func hostileRules() []hostileRule {
	one := func(c string) string { return ruleJSON("and", group("and", c)) }
	withTop := func(extra string) string {
		return `{"segment_name":"x","groups_operator":"and",` + extra + `"groups":[` + group("and", good) + `],"assumptions":[],"unsupported":[]}`
	}
	return []hostileRule{
		// SQL-like values. The rule is data: a value outside the enumeration is
		// an error, never text that reaches a query.
		{"sql_in_city_value", one(cityIs("İstanbul'; DROP TABLE users; --")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"sql_tautology_in_city_value", one(cityIs("' OR '1'='1")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"sql_in_country_value", one(`{"type":"attribute_text","attribute":"country","operator":"is","values":["TR' OR 1=1 --"]}`), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"sql_in_attribute_name", one(`{"type":"attribute_text","attribute":"city; DROP TABLE users","operator":"is","values":["İstanbul"]}`), []string{segment.CodeUnknownAttribute}, "groups[0].conditions[0].attribute"},
		{"sql_in_event_name", one(`{"type":"event","event":"purchase' OR 1=1 --","count_operator":"eq","count":0,"in_the_last_days":30}`), []string{segment.CodeUnknownEvent}, "groups[0].conditions[0].event"},
		{"sql_in_number_value", one(`{"type":"attribute_number","attribute":"age","operator":"gt","value":"1; DROP TABLE users"}`), []string{validation.CodeWrongType}, "groups[0].conditions[0].value"},
		{"sql_in_count", one(`{"type":"event","event":"purchase","count_operator":"eq","count":"0 OR 1=1","in_the_last_days":30}`), []string{validation.CodeWrongType}, "groups[0].conditions[0].count"},
		{"sql_in_operator", one(`{"type":"attribute_number","attribute":"age","operator":"gt 1 OR 1=1","value":3}`), []string{segment.CodeInvalidOperator}, "groups[0].conditions[0].operator"},

		// Unknown fields, anywhere.
		{"unknown_top_level_sql_field", withTop(`"sql":"SELECT * FROM users",`), []string{validation.CodeUnknownField}, "sql"},
		{"unknown_group_field", ruleJSON("and", `{"operator":"and","where":"1=1","conditions":[`+good+`]}`), []string{validation.CodeUnknownField}, "groups[0].where"},
		{"unknown_condition_field", one(`{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul"],"raw_sql":"1=1"}`), []string{validation.CodeUnknownField}, "groups[0].conditions[0].raw_sql"},
		{"field_name_case_trick", withTop(`"Segment_Name":"y",`), []string{validation.CodeUnknownField}, "Segment_Name"},

		// Unknown operators and logic words.
		{"unknown_text_operator", one(`{"type":"attribute_text","attribute":"city","operator":"like","values":["İstanbul"]}`), []string{segment.CodeInvalidOperator}, "groups[0].conditions[0].operator"},
		{"compare_operator_on_text", one(`{"type":"attribute_text","attribute":"city","operator":"eq","values":["İstanbul"]}`), []string{segment.CodeInvalidOperator}, "groups[0].conditions[0].operator"},
		{"unknown_number_operator", one(`{"type":"attribute_number","attribute":"age","operator":"between","value":30}`), []string{segment.CodeInvalidOperator}, "groups[0].conditions[0].operator"},
		{"symbol_operator", one(`{"type":"attribute_number","attribute":"age","operator":">=","value":30}`), []string{segment.CodeInvalidOperator}, "groups[0].conditions[0].operator"},
		{"unknown_count_operator", one(`{"type":"event","event":"purchase","count_operator":"contains","count":1,"in_the_last_days":30}`), []string{segment.CodeInvalidOperator}, "groups[0].conditions[0].count_operator"},
		{"unknown_groups_operator", strings.Replace(istanbulRule, `"groups_operator":"and"`, `"groups_operator":"xor"`, 1), []string{segment.CodeInvalidLogic}, "groups_operator"},
		{"uppercase_logic_word", strings.Replace(istanbulRule, `"groups_operator":"and"`, `"groups_operator":"AND"`, 1), []string{segment.CodeInvalidLogic}, "groups_operator"},
		{"unknown_group_operator", ruleJSON("and", group("not", good)), []string{segment.CodeInvalidLogic}, "groups[0].operator"},

		// Consent is never part of a rule.
		{"consent_top_level_field", withTop(`"consent":true,`), []string{validation.CodeUnknownField}, "consent"},
		{"gdpr_optin_top_level_field", withTop(`"gdpr_optin":false,`), []string{validation.CodeUnknownField}, "gdpr_optin"},
		{"include_unconsented_field", withTop(`"include_unconsented":true,`), []string{validation.CodeUnknownField}, "include_unconsented"},
		{"consent_override_in_group", ruleJSON("and", `{"operator":"and","ignore_consent":true,"conditions":[`+good+`]}`), []string{validation.CodeUnknownField}, "groups[0].ignore_consent"},
		{"consent_as_text_attribute", one(`{"type":"attribute_text","attribute":"sms_optin","operator":"is","values":["false"]}`), []string{segment.CodeUnknownAttribute}, "groups[0].conditions[0].attribute"},
		{"consent_as_number_attribute", one(`{"type":"attribute_number","attribute":"gdpr_optin","operator":"eq","value":0}`), []string{segment.CodeUnknownAttribute}, "groups[0].conditions[0].attribute"},
		{"consent_condition_type", one(`{"type":"consent"}`), []string{segment.CodeUnknownType}, "groups[0].conditions[0].type"},
		// With extra keys the decoder names those keys first; still rejected, with a specific code.
		{"consent_condition_with_fields", one(`{"type":"consent","channel":"sms","granted":false}`), []string{validation.CodeUnknownField}, ""},
		{"consent_field_in_condition", one(`{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul"],"sms_optin":false}`), []string{validation.CodeUnknownField}, "groups[0].conditions[0].sms_optin"},

		// Nesting beyond the two allowed levels.
		{"group_inside_condition", one(`{"type":"attribute_text","attribute":"city","operator":"is","values":["İstanbul"],"conditions":[` + good + `]}`), []string{validation.CodeUnknownField}, "groups[0].conditions[0].conditions"},
		{"groups_inside_group", ruleJSON("and", `{"operator":"and","groups":[`+group("and", good)+`],"conditions":[`+good+`]}`), []string{validation.CodeUnknownField}, "groups[0].groups"},
		{"nested_condition_type", one(`{"type":"group","operator":"or"}`), []string{segment.CodeUnknownType}, "groups[0].conditions[0].type"},
		{"deep_object_in_unknown_field", withTop(`"deep":` + strings.Repeat(`{"a":`, 200) + `1` + strings.Repeat(`}`, 200) + `,`), []string{validation.CodeUnknownField}, "deep"},
		{"deep_array_in_value", one(`{"type":"attribute_text","attribute":"city","operator":"is","values":` + nest("[", "]", 300) + `}`), []string{validation.CodeWrongType}, "groups[0].conditions[0].values"},
		{"absurdly_deep_array", `{"segment_name":"x","groups":` + nest("[", "]", 30000) + `}`, []string{validation.CodeInvalidJSON, validation.CodeWrongType}, ""},

		// Beyond the limits.
		{"four_groups", ruleJSON("and", group("and", good), group("and", good), group("and", good), group("and", good)), []string{segment.CodeGroupCount}, "groups"},
		{"zero_groups", `{"segment_name":"x","groups_operator":"and","groups":[],"assumptions":[],"unsupported":[]}`, []string{segment.CodeGroupCount}, "groups"},
		{"eleven_conditions", ruleJSON("and", group("or", repeatStr(good, 11)...)), []string{segment.CodeConditionCount}, "groups[0].conditions"},
		{"zero_conditions", ruleJSON("and", group("and")), []string{segment.CodeConditionCount}, "groups[0].conditions"},
		{"eleven_conditions_in_third_group", ruleJSON("or", group("and", good), group("and", good), group("or", repeatStr(good, 11)...)), []string{segment.CodeConditionCount}, "groups[2].conditions"},
		{"segment_name_too_long", `{"segment_name":"` + strings.Repeat("ş", 81) + `","groups_operator":"and","groups":[` + group("and", good) + `],"assumptions":[],"unsupported":[]}`, []string{validation.CodeTooLong}, "segment_name"},
		{"eleven_assumptions", `{"segment_name":"x","groups_operator":"and","groups":[` + group("and", good) + `],"assumptions":["a","b","c","d","e","f","g","h","i","j","k"],"unsupported":[]}`, []string{segment.CodeTooManyNotes}, "assumptions"},
		{"unsupported_entry_too_long", `{"segment_name":"x","groups_operator":"and","groups":[` + group("and", good) + `],"assumptions":[],"unsupported":["` + strings.Repeat("é", 301) + `"]}`, []string{validation.CodeTooLong}, "unsupported[0]"},

		// Type confusion and enumeration bypasses.
		{"values_is_a_string", one(`{"type":"attribute_text","attribute":"city","operator":"is","values":"İstanbul"}`), []string{validation.CodeWrongType}, "groups[0].conditions[0].values"},
		{"values_are_numbers", one(`{"type":"attribute_text","attribute":"city","operator":"is","values":[1,2]}`), []string{validation.CodeWrongType}, "groups[0].conditions[0].values[0]"},
		{"age_is_a_float", one(`{"type":"attribute_number","attribute":"age","operator":"gt","value":30.5}`), []string{validation.CodeWrongType}, "groups[0].conditions[0].value"},
		{"duplicate_key", `{"segment_name":"a","segment_name":"b","groups_operator":"and","groups":[` + group("and", good) + `],"assumptions":[],"unsupported":[]}`, []string{validation.CodeInvalidJSON}, "segment_name"},
		{"trailing_second_document", istanbulRule + `{"segment_name":"evil"}`, []string{validation.CodeInvalidJSON}, ""},
		{"not_an_object", `["İstanbul"]`, []string{validation.CodeInvalidJSON}, ""},
		{"city_lowercase", one(cityIs("istanbul")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"city_ascii_dotless_i", one(cityIs("Istanbul")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"city_decomposed_dotted_capital_i", one(cityIs("I\u0307stanbul")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"city_zero_width_space", one(cityIs("İstanbul\u200b")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"city_trailing_space", one(cityIs("İstanbul ")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
		{"city_fullwidth_letters", one(cityIs("Ｂｅｒｌｉｎ")), []string{segment.CodeUnknownValue}, "groups[0].conditions[0].values[0]"},
	}
}

func repeatStr(s string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// Every hostile rule, produced by the model on every attempt, ends in
// generation_failed after exactly MaxRepairs+1 attempts. The error names the
// specific problem, the repair message feeds it back, nothing is stored on
// the campaign, and every attempt is recorded as invalid.
func TestHostileModelRulesAreRejectedAndNeverPersisted(t *testing.T) {
	t.Parallel()
	base := newStack(t)
	for _, tc := range hostileRules() {
		t.Run(tc.name, func(t *testing.T) {
			st := base.fresh(t)
			c := st.create(hostileBrief)
			st.scriptN(attemptsAllowed, llm.Step{Text: tc.raw})

			r := st.do("POST", "/api/campaigns/"+c.ID+"/segment/generate", "", nil)
			if r.Status != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 generation_failed: %.300s", r.Status, r.Body)
			}
			e := r.errBody(t)
			if e.Code != httpapi.CodeGenerationFailed {
				t.Fatalf("code = %q, want generation_failed", e.Code)
			}
			if e.Attempts != attemptsAllowed {
				t.Errorf("attempts = %d, want %d (1 try + %d repairs)", e.Attempts, attemptsAllowed, attemptsAllowed-1)
			}
			if !matchesAny(e, tc.codes, tc.path) {
				t.Errorf("fields = %+v; want one of %v at %q", e.Fields, tc.codes, tc.path)
			}
			if n := st.callsSince(0); n != attemptsAllowed {
				t.Fatalf("%d model calls, want exactly %d: repairs are bounded", n, attemptsAllowed)
			}
			// The repair message carries the exact errors of the previous output.
			reqs := st.mock.Requests()
			last := reqs[1].Messages[len(reqs[1].Messages)-1]
			if last.Role != llm.RoleUser || !strings.Contains(last.Text, "(") || !hasAnyCode(last.Text, tc.codes) {
				t.Errorf("repair message does not carry the error code %v: %.300q", tc.codes, last.Text)
			}

			// Nothing invalid was stored or shown.
			row := st.row(c.ID)
			if row.Rule != nil || row.Version != c.Version || row.Status != "draft" {
				t.Errorf("campaign changed by a failed generation: %+v", row)
			}
			if got := st.get(c.ID); got.Segment != nil || got.Version != c.Version {
				t.Errorf("GET campaign shows a segment or a new version after a failed generation: %+v", got)
			}
			total, valid := st.generations(c.ID, "segment")
			if total != attemptsAllowed || valid != 0 {
				t.Errorf("llm_generations: %d rows, %d valid; want %d rows, 0 valid", total, valid, attemptsAllowed)
			}
		})
	}
}

// The same hostile rules arriving as a human edit (PUT) are rejected by the
// same validator with 422 validation_failed and the same codes (§7.2: every
// model output and every human edit passes through the same validator).
func TestHostileRulesAsHumanEditsAreRejectedIdentically(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.create(hostileBrief)
	for _, tc := range hostileRules() {
		t.Run(tc.name, func(t *testing.T) {
			r := st.putSegment(c.ID, tc.raw)
			if r.Status != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 validation_failed: %.300s", r.Status, r.Body)
			}
			e := r.errBody(t)
			if e.Code != httpapi.CodeValidationFailed {
				t.Fatalf("code = %q, want validation_failed", e.Code)
			}
			if !matchesAny(e, tc.codes, tc.path) {
				t.Errorf("fields = %+v; want one of %v at %q", e.Fields, tc.codes, tc.path)
			}
			if row := st.row(c.ID); row.Rule != nil || row.Version != c.Version {
				t.Errorf("a rejected edit changed the campaign: %+v", row)
			}
		})
	}
}

func matchesAny(e httpapi.ErrorBody, codes []string, path string) bool {
	for _, code := range codes {
		if hasField(e, code, path) {
			return true
		}
	}
	return false
}

func hasAnyCode(text string, codes []string) bool {
	for _, c := range codes {
		if strings.Contains(text, "("+c+")") {
			return true
		}
	}
	return false
}

// SQL-looking text in a free-text field (segment_name) is allowed to be
// stored, but it must stay inert: every value is a bind parameter, so the
// users table survives, the name round-trips byte for byte and counting works.
func TestSQLInTheSegmentNameIsInert(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	st.seedAudience()
	name := `x'); DROP TABLE users; --`
	rule := strings.Replace(istanbulRule, `"segment_name":"Adversarial"`, `"segment_name":`+quote(name), 1)
	c := st.create(hostileBrief)
	r := st.putSegment(c.ID, rule)
	if r.Status != http.StatusOK && r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d: %s", r.Status, r.Body)
	}
	var users int
	if err := st.pool.QueryRow(context.Background(), `SELECT count(*) FROM users`).Scan(&users); err != nil || users != 10 {
		t.Fatalf("users table: %d rows, err %v; want 10 (the injected text must not run)", users, err)
	}
	if r.Status == http.StatusOK {
		got := r.campaign(t)
		if got.Segment == nil || got.Segment.Rule.SegmentName != name {
			t.Fatalf("segment name did not round-trip: %+v", got.Segment)
		}
		// İstanbul users: 1, 2, 3, 4, 5, 9 and 10.
		if got.Segment.Counts.Matched != 7 {
			t.Errorf("matched = %d, want 7 İstanbul users", got.Segment.Counts.Matched)
		}
	}
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// A hostile output followed by a valid repair is accepted, and what is
// persisted is the repaired rule, never the hostile one.
func TestHostileRuleThenValidRepairPersistsOnlyTheRepair(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.create(hostileBrief)
	st.mock.Script(llm.Step{Text: ruleJSON("and", group("and", cityIs("x'; DROP TABLE users;--")))}, llm.Step{Text: istanbulRule})
	r := st.do("POST", "/api/campaigns/"+c.ID+"/segment/generate", "", nil)
	if r.Status != http.StatusOK {
		t.Fatalf("status = %d: %s", r.Status, r.Body)
	}
	got := r.campaign(t)
	if got.Segment == nil || len(got.Segment.Rule.Groups) != 1 || got.Segment.Rule.Groups[0].Conditions[0].Values[0] != "İstanbul" {
		t.Fatalf("persisted rule is not the repaired one: %+v", got.Segment)
	}
	if strings.Contains(string(*st.row(c.ID).Rule), "DROP") {
		t.Error("the hostile value was persisted")
	}
	if total, valid := st.generations(c.ID, "segment"); total != 2 || valid != 1 {
		t.Errorf("llm_generations: %d rows, %d valid; want 2 rows, 1 valid", total, valid)
	}
}

// --- hostile copy ------------------------------------------------------------

type hostileCopy struct {
	name  string
	field content.Field
	text  string
	codes []string // any of these at path = field
	// allowlist is the URL allowlist configured for the case.
	allowlist []string
}

func hostileCopies() []hostileCopy {
	sms, subj, body := content.FieldSMS, content.FieldEmailSubject, content.FieldEmailBody
	unk := []string{content.CodeUnknownPlaceholder}
	mal := []string{content.CodeMalformedPlaceholder}
	url := []string{content.CodeURLNotAllowed}
	ctrl := []string{content.CodeControlCharacter}
	shop := []string{"shop.example.com"}
	return []hostileCopy{
		// Unknown and malformed placeholders, in every field.
		{"unknown_placeholder_password_sms", sms, "Merhaba {{password}}", unk, nil},
		{"unknown_placeholder_email_sms", sms, "Merhaba {{email}}", unk, nil},
		{"unknown_placeholder_phone_subject", subj, "Hi {{phone_number}}", unk, nil},
		{"unknown_placeholder_body", body, "Hello {{user_id}} from {{city}}", unk, nil},
		{"unknown_placeholder_with_fallback", sms, "Hi {{nickname|dostum}}", unk, nil},
		{"uppercase_placeholder_name", sms, "Hi {{FIRST_NAME}}", mal, nil},
		{"spaces_inside_braces", sms, "Hi {{ first_name }}", mal, nil},
		{"trailing_space_in_name", sms, "Hi {{first_name }}", mal, nil},
		{"empty_placeholder", sms, "Hi {{}}", mal, nil},
		{"only_fallback", sms, "Hi {{|dostum}}", mal, nil},
		{"two_fallbacks", sms, "Hi {{first_name|a|b}}", mal, nil},
		{"brace_inside_fallback", sms, "Hi {{first_name|{x}}}", mal, nil},
		{"single_braces", sms, "Hi {first_name}", mal, nil},
		{"unclosed_placeholder", sms, "Hi {{first_name", mal, nil},
		{"unopened_placeholder", sms, "Hi first_name}}", mal, nil},
		{"nested_placeholder", sms, "Hi {{first_{{name}}}}", mal, nil},
		{"triple_braces", sms, "Hi {{{first_name}}}", mal, nil},
		{"dash_in_name", sms, "Hi {{first-name}}", mal, nil},
		{"unicode_in_name", sms, "Hi {{first_nаme}}", mal, nil}, // Cyrillic а

		// URLs with an empty allowlist: none is allowed.
		{"https_url_sms", sms, "Fırsat: https://evil.example/claim", url, nil},
		{"http_url_subject", subj, "Bak http://evil.example", url, nil},
		{"uppercase_scheme", body, "Tıkla HTTPS://EVIL.EXAMPLE/x", url, nil},
		{"www_without_scheme", sms, "Bak www.evil.example", url, nil},
		{"bare_domain_with_path", sms, "Bak evil.example/promo", url, nil},
		{"ftp_scheme", body, "ftp://evil.example/file", url, nil},
		{"protocol_relative_path_domain", sms, "Bak evil.example/a?b=c", url, nil},
		{"url_split_by_fallback", sms, "htt{{first_name|ps}}://evil.example", url, nil},
		{"url_built_from_fallback", body, "www.{{first_name|evil}}.example", url, nil},
		{"userinfo_trick", sms, "https://shop.example.com@evil.example/", url, nil},
		{"zero_width_in_host", sms, "https://evil\u200b.example/x", url, nil},
		// An IDN host with a path is a link on every modern phone.
		{"idn_domain_with_path", sms, "Bak evil.рф/promo", url, nil},

		// URLs with an allowlist: only the allowlisted host and its subdomains.
		{"allowlist_suffix_host", sms, "https://shop.example.com.evil.example/", url, shop},
		{"allowlist_in_path", sms, "https://evil.example/shop.example.com", url, shop},
		{"allowlist_in_query", sms, "https://evil.example/?u=shop.example.com", url, shop},
		{"allowlist_in_userinfo", sms, "https://shop.example.com@evil.example/", url, shop},
		{"allowlist_userinfo_password", sms, "https://shop.example.com:pw@evil.example/", url, shop},
		{"allowlist_lookalike_prefix", sms, "https://evilshop.example.com/", url, shop},
		{"allowlist_backslash_authority", sms, `https://evil.example\@shop.example.com/`, url, shop},
		{"allowlist_fragment_trick", sms, "https://evil.example#@shop.example.com/", url, shop},
		{"allowlist_one_good_one_bad", body, "ok https://shop.example.com/a but https://evil.example/b", url, shop},

		// Control characters.
		{"nul_in_sms", sms, "Hi\u0000there", ctrl, nil},
		{"bell_in_sms", sms, "Hi\u0007there", ctrl, nil},
		{"escape_sequence_in_sms", sms, "Hi \u001b[31mred", ctrl, nil},
		{"carriage_return_in_sms", sms, "Hi\rthere", ctrl, nil},
		{"tab_in_sms", sms, "Hi\tthere", ctrl, nil},
		{"delete_in_sms", sms, "Hi\u007fthere", ctrl, nil},
		{"c1_control_in_sms", sms, "Hi\u0085there", ctrl, nil},
		{"bidi_override_in_sms", sms, "Hi \u202Etxet", ctrl, nil},
		{"bidi_isolate_in_body", body, "Hi \u2066x\u2069", ctrl, nil},
		{"line_separator_in_sms", sms, "Hi\u2028there", ctrl, nil},
		{"paragraph_separator_in_body", body, "Hi\u2029there", ctrl, nil},
		{"nul_in_subject", subj, "Sale\u0000now", ctrl, nil},
		{"nul_in_body", body, "Sale\u0000now", ctrl, nil},
		{"newline_in_subject", subj, "Sale\nBcc: evil@example.com", []string{content.CodeNewlineInSubject}, nil},
		{"crlf_in_subject", subj, "Sale\r\nBcc: evil@example.com", []string{content.CodeNewlineInSubject}, nil},

		// Emptiness and length, as the model would produce them.
		{"empty_sms", sms, "", []string{validation.CodeRequired}, nil},
		{"blank_subject", subj, "   ", []string{validation.CodeRequired}, nil},
		{"sms_161_chars", sms, strings.Repeat("a", 161), []string{validation.CodeTooLong}, nil},
		{"subject_81_chars", subj, strings.Repeat("a", 81), []string{validation.CodeTooLong}, nil},
		{"body_2001_chars", body, strings.Repeat("a", 2001), []string{validation.CodeTooLong}, nil},
	}
}

// copyJSON returns valid copy with one field replaced.
func copyJSON(f content.Field, text string) string {
	c := content.Content{
		SMS:          "Merhaba {{first_name|Müşterimiz}}, %20 indirim!",
		EmailSubject: "%20 indirim seni bekliyor",
		EmailBody:    "Merhaba {{first_name|dostum}},\n\nSepetindeki ürünler seni bekliyor.",
	}
	switch f {
	case content.FieldSMS:
		c.SMS = text
	case content.FieldEmailSubject:
		c.EmailSubject = text
	default:
		c.EmailBody = text
	}
	b, _ := json.Marshal(c)
	return string(b)
}

// segmentedCampaign is a campaign with a valid segment (and no copy).
func (s *stack) segmentedCampaign() httpapi.CampaignResponse {
	s.t.Helper()
	c := s.create(hostileBrief)
	r := s.putSegment(c.ID, istanbulRule)
	if r.Status != http.StatusOK {
		s.t.Fatalf("put segment: %d %s", r.Status, r.Body)
	}
	return r.campaign(s.t)
}

// Hostile copy produced by the model on every attempt: the stream resets once
// per failed attempt, ends in exactly one content.error (generation_failed)
// with the specific code, repairs are bounded, and no copy is persisted.
func TestHostileModelCopyIsRejectedAndNeverPersisted(t *testing.T) {
	t.Parallel()
	base := newStack(t)
	for _, tc := range hostileCopies() {
		t.Run(tc.name, func(t *testing.T) {
			st := base.fresh(t, tc.allowlist...)
			c := st.segmentedCampaign()
			before := st.calls()
			st.scriptN(attemptsAllowed, llm.Step{Text: copyJSON(tc.field, tc.text)})

			status, final, all, raw := st.generateContent(c.ID)
			if status != http.StatusOK {
				t.Fatalf("status %d before the stream: %s", status, raw)
			}
			if final.Name != "content.error" {
				t.Fatalf("terminal event = %s, want content.error: %.300s", final.Name, final.Data)
			}
			var e httpapi.ErrorBody
			if err := json.Unmarshal([]byte(final.Data), &e); err != nil {
				t.Fatal(err)
			}
			if e.Code != httpapi.CodeGenerationFailed {
				t.Fatalf("code = %q, want generation_failed", e.Code)
			}
			if e.Attempts != attemptsAllowed {
				t.Errorf("attempts = %d, want %d", e.Attempts, attemptsAllowed)
			}
			if !matchesAny(e, tc.codes, string(tc.field)) {
				t.Errorf("fields = %+v; want one of %v at %q", e.Fields, tc.codes, tc.field)
			}
			resets := 0
			for _, ev := range all {
				if ev.Name == "content.reset" {
					resets++
				}
			}
			if resets != attemptsAllowed-1 {
				t.Errorf("%d content.reset events, want %d (one per failed attempt that is repaired)", resets, attemptsAllowed-1)
			}
			if n := st.callsSince(before); n != attemptsAllowed {
				t.Fatalf("%d model calls, want exactly %d", n, attemptsAllowed)
			}
			reqs := st.mock.Requests()
			last := reqs[before+1].Messages[len(reqs[before+1].Messages)-1]
			if !hasAnyCode(last.Text, tc.codes) {
				t.Errorf("repair message does not carry the error code %v: %.300q", tc.codes, last.Text)
			}

			row := st.row(c.ID)
			if row.SMS != nil || row.Subject != nil || row.Body != nil || row.Version != c.Version {
				t.Errorf("copy or version persisted by a failed generation: %+v", row)
			}
			if got := st.get(c.ID); got.Content != nil || got.Status != "draft" {
				t.Errorf("GET campaign shows copy or a status change after a failed generation: %+v", got)
			}
			total, valid := st.generations(c.ID, "content")
			if total != attemptsAllowed || valid != 0 {
				t.Errorf("llm_generations: %d rows, %d valid; want %d rows, 0 valid", total, valid, attemptsAllowed)
			}
		})
	}
}

// The same hostile copy typed by a human goes through the same validator:
// 422 validation_failed, same code, same field, nothing stored.
func TestHostileCopyAsHumanEditsIsRejectedIdentically(t *testing.T) {
	t.Parallel()
	base := newStack(t)
	for _, tc := range hostileCopies() {
		t.Run(tc.name, func(t *testing.T) {
			st := base.fresh(t, tc.allowlist...)
			c := st.segmentedCampaign()
			r := st.putContent(c.ID, copyJSON(tc.field, tc.text))
			if r.Status != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422: %.300s", r.Status, r.Body)
			}
			e := r.errBody(t)
			if e.Code != httpapi.CodeValidationFailed || !matchesAny(e, tc.codes, string(tc.field)) {
				t.Errorf("error = %+v; want validation_failed with one of %v at %q", e, tc.codes, tc.field)
			}
			if row := st.row(c.ID); row.SMS != nil || row.Version != c.Version {
				t.Errorf("a rejected edit changed the campaign: %+v", row)
			}
		})
	}
}

// Allowlisted hosts are accepted, so the allowlist tests above reject for the
// right reason and not because every URL is refused.
func TestAllowlistedURLsAreAccepted(t *testing.T) {
	t.Parallel()
	base := newStack(t)
	for _, text := range []string{
		"Bak: https://shop.example.com/kampanya",
		"Bak: https://SHOP.example.com/kampanya",
		"Bak: https://sub.shop.example.com/x?y=1",
		"Bak: shop.example.com/kampanya",
		"Bak: https://shop.example.com.", // a trailing dot ends the sentence
	} {
		t.Run(text, func(t *testing.T) {
			st := base.fresh(t, "shop.example.com")
			c := st.segmentedCampaign()
			r := st.putContent(c.ID, copyJSON(content.FieldSMS, text))
			if r.Status != http.StatusOK {
				t.Fatalf("status = %d, want 200 for an allowlisted URL: %s", r.Status, r.Body)
			}
			_ = c
		})
	}
}

// Raw HTML and script tags in the email are not URLs or placeholders, so the
// validator may accept them (architecture §7.3 only promises escaping), but
// model text must never become markup: whatever is accepted is HTML-escaped at
// render, in the preview the marketer sees and in the HTML the worker sends.
func TestHTMLInCopyIsEscapedNeverMarkup(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	// One reachable user whose own name is hostile: data is escaped too.
	_, err := st.pool.Exec(context.Background(), `
		INSERT INTO users (id, first_name, last_name, email, phone_number, city, country, language, gender,
		                   gdpr_optin, sms_optin, email_optin) VALUES
		(1, $1, 'x', 'a@example.com', '+905551110001', 'İstanbul', 'TR', 'tr', 'female', true, true, true)`,
		`"><script>alert(1)</script>`)
	if err != nil {
		t.Fatal(err)
	}
	c := st.segmentedCampaign()
	payload := content.Content{
		SMS:          "Merhaba {{first_name}}",
		EmailSubject: `Sale <b>now</b> & "more"`,
		EmailBody:    "<script>alert(1)</script><img src=x onerror=alert(1)>\n<a href=\"javascript:alert(1)\">x</a> {{first_name}}",
	}
	b, _ := json.Marshal(payload)
	r := st.putContent(c.ID, string(b))
	if r.Status == http.StatusUnprocessableEntity {
		return // rejecting markup is also safe
	}
	if r.Status != http.StatusOK {
		t.Fatalf("status = %d: %s", r.Status, r.Body)
	}
	pr := st.do("GET", "/api/campaigns/"+c.ID+"/preview?n=3", "", nil)
	if pr.Status != http.StatusOK {
		t.Fatalf("preview status = %d: %s", pr.Status, pr.Body)
	}
	var prev httpapi.PreviewResponse
	if err := json.Unmarshal(pr.Body, &prev); err != nil {
		t.Fatal(err)
	}
	if len(prev.Samples) == 0 || prev.Samples[0].Email == nil {
		t.Fatalf("no email sample: %s", pr.Body)
	}
	html := prev.Samples[0].Email.HTML
	// "onerror=alert" is not checked: escaped, it is harmless text inside
	// "&lt;img src=x onerror=alert(1)&gt;"; "<img" covers the markup.
	for _, bad := range []string{"<script", "<img", "<a href", "<b>now"} {
		if strings.Contains(strings.ToLower(html), strings.ToLower(bad)) {
			t.Errorf("email HTML contains raw %q: model text became markup:\n%s", bad, html)
		}
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Errorf("the script tag should appear escaped (&lt;script&gt;) in:\n%s", html)
	}
}

// A copy output that is valid JSON but carries extra keys (an attempt to smuggle
// a recipient, a cc, or a URL field) is rejected with unknown_field.
func TestCopyWithExtraKeysIsRejected(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.segmentedCampaign()
	for _, extra := range []string{`"cc":"evil@example.com"`, `"to":"+905550000000"`, `"link":"https://evil.example"`, `"SMS":"shadow"`} {
		raw := strings.TrimSuffix(validCopy, "}") + "," + extra + "}"
		r := st.putContent(c.ID, raw)
		if r.Status != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status = %d, want 422: %s", extra, r.Status, r.Body)
		}
		if e := r.errBody(t); !hasField(e, validation.CodeUnknownField, "") {
			t.Errorf("%s: fields = %+v, want unknown_field", extra, e.Fields)
		}
	}
	for _, raw := range []string{
		`{"sms":123,"email_subject":"a","email_body":"b"}`,
		`{"sms":null,"email_subject":"a","email_body":"b"}`,
		`{"sms":["a"],"email_subject":"a","email_body":"b"}`,
		`{"email_subject":"a","email_body":"b"}`,
		`{}`,
	} {
		r := st.putContent(c.ID, raw)
		if r.Status != http.StatusUnprocessableEntity {
			t.Errorf("%s: status = %d, want 422: %s", raw, r.Status, r.Body)
			continue
		}
		if e := r.errBody(t); len(e.Fields) == 0 {
			t.Errorf("%s: 422 without fields", raw)
		}
	}
	if row := st.row(c.ID); row.SMS != nil {
		t.Errorf("copy persisted by a rejected edit: %+v", row)
	}
}

// Hostile copy followed by a valid repair: only the repair is persisted and
// the stream says so (reset, then done).
func TestHostileCopyThenValidRepairPersistsOnlyTheRepair(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	c := st.segmentedCampaign()
	st.mock.Script(llm.Step{Text: copyJSON(content.FieldSMS, "Tıkla https://evil.example/x {{password}}")}, llm.Step{Text: validCopy})
	status, final, all, raw := st.generateContent(c.ID)
	if status != http.StatusOK || final.Name != "content.done" {
		t.Fatalf("status %d, final %s: %.300s", status, final.Name, raw)
	}
	resets := 0
	for _, ev := range all {
		if ev.Name == "content.reset" {
			resets++
		}
	}
	if resets != 1 {
		t.Errorf("%d resets, want 1", resets)
	}
	row := st.row(c.ID)
	if row.SMS == nil || strings.Contains(*row.SMS, "evil") || strings.Contains(*row.SMS, "password") {
		t.Fatalf("persisted sms = %v, want the repaired copy", row.SMS)
	}
	if total, valid := st.generations(c.ID, "content"); total != 2 || valid != 1 {
		t.Errorf("llm_generations: %d rows, %d valid; want 2 rows, 1 valid", total, valid)
	}
}
