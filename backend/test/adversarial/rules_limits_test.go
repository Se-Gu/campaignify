package adversarial

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/httpapi"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Rules at the limits and contradictory rules, through PUT /segment (the
// group builder's endpoint, which uses the same decoder and validator as model
// output). Limits: docs/api.md "The rule" and architecture §7.2: 1-3 groups,
// 1-10 conditions, 1-20 distinct values, days 1-365, count 0-1000, age 0-120,
// no contradictions.

type ruleCase struct {
	name string
	rule string
	// ok: the rule is valid and the endpoint answers 200.
	ok bool
	// codes/path: for an invalid rule, one of codes at a path starting with path.
	codes []string
	path  string
	// note names a strict reading.
	note string
}

func requireCountsAddUp(t *testing.T, c httpapi.CampaignResponse) {
	t.Helper()
	if c.Segment == nil {
		t.Fatal("no segment")
	}
	n := c.Segment.Counts
	for ch, cc := range map[string]segment.ChannelCounts{"sms": n.SMS, "email": n.Email} {
		if sum := cc.Reachable + cc.NoConsent + cc.InvalidAddress + cc.DuplicateAddress; sum != n.Matched {
			t.Errorf("%s: reachable+no_consent+invalid_address+duplicate_address = %d, want matched %d (docs/api.md: the four add up to matched)", ch, sum, n.Matched)
		}
	}
}

func runRuleCases(t *testing.T, cases []ruleCase) {
	t.Helper()
	st := newStack(t)
	st.seedAudience()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := st.create(hostileBrief)
			r := st.putSegment(c.ID, tc.rule)
			if tc.ok {
				if r.Status != http.StatusOK {
					t.Fatalf("status %d, want 200: %.400s", r.Status, r.Body)
				}
				got := r.campaign(t)
				requireCountsAddUp(t, got)
				if got.Version != c.Version+1 {
					t.Errorf("version = %d, want %d (a segment change bumps it)", got.Version, c.Version+1)
				}
				return
			}
			if r.Status != http.StatusUnprocessableEntity {
				t.Fatalf("status %d, want 422 validation_failed: %.400s. %s", r.Status, r.Body, tc.note)
			}
			e := requireCleanError(t, r)
			if e.Code != httpapi.CodeValidationFailed {
				t.Fatalf("code = %q, want validation_failed", e.Code)
			}
			if !matchesAny(e, tc.codes, tc.path) {
				t.Errorf("fields = %+v; want one of %v at %q. %s", e.Fields, tc.codes, tc.path, tc.note)
			}
			if row := st.row(c.ID); row.Rule != nil || row.Version != c.Version {
				t.Errorf("a rejected rule changed the campaign: %+v", row)
			}
		})
	}
}

// maxRule builds the largest valid rule: 3 groups of 10 conditions. Every
// condition counts a different (event, window) pair, so none contradicts
// another.
func maxRule(groupsOp, groupOp string) string {
	events := []string{"item_added_to_cart", "purchase", "product_detail_page_view"}
	var groups []string
	day := 1
	for g := 0; g < segment.MaxGroups; g++ {
		var conds []string
		for c := 0; c < segment.MaxConditionsPerGroup; c++ {
			conds = append(conds, event(events[c%3], "gte", 1, day))
			day++
		}
		groups = append(groups, group(groupOp, conds...))
	}
	return ruleJSON(groupsOp, groups...)
}

func allCities() []string {
	var out []string
	for _, c := range segment.Cities {
		out = append(out, c.Name)
	}
	return out
}

func TestRulesAtTheDocumentedLimits(t *testing.T) {
	t.Parallel()
	cities := allCities()
	if len(cities) > segment.MaxValues {
		t.Fatalf("reference data has %d cities, more than the %d-value limit: update this test", len(cities), segment.MaxValues)
	}
	name80 := strings.Repeat("ş", 80)
	notes10 := `["a","b","c","d","e","f","g","h","i","j"]`
	runRuleCases(t, []ruleCase{
		{name: "max_groups_and_conditions_and", rule: maxRule("and", "and"), ok: true},
		{name: "max_groups_and_conditions_or", rule: maxRule("or", "or"), ok: true},
		{name: "max_groups_and_conditions_mixed", rule: maxRule("or", "and"), ok: true},
		{name: "all_cities_in_one_condition", rule: ruleJSON("and", group("and", cityIs(cities...))), ok: true},
		{name: "all_cities_excluded", rule: ruleJSON("and", group("and", cityIsNot(cities...))), ok: true},
		{name: "segment_name_80_code_points", rule: strings.Replace(istanbulRule, "Adversarial", name80, 1), ok: true},
		{name: "ten_assumptions", rule: strings.Replace(istanbulRule, `"assumptions":[]`, `"assumptions":`+notes10, 1), ok: true},
		{name: "unsupported_300_code_points", rule: strings.Replace(istanbulRule, `"unsupported":[]`, `"unsupported":["`+strings.Repeat("ç", 300)+`"]`, 1), ok: true},

		{name: "four_groups", rule: ruleJSON("and", group("and", cityIs("Ankara")), group("and", cityIs("Ankara")), group("and", cityIs("Ankara")), group("and", cityIs("Ankara"))), codes: []string{segment.CodeGroupCount}, path: "groups"},
		{name: "eleven_conditions", rule: ruleJSON("and", group("or", func() []string {
			var cs []string
			for d := 1; d <= 11; d++ {
				cs = append(cs, event("purchase", "gte", 1, d))
			}
			return cs
		}()...)), codes: []string{segment.CodeConditionCount}, path: "groups[0].conditions"},
		{name: "segment_name_81_code_points", rule: strings.Replace(istanbulRule, "Adversarial", name80+"ş", 1), codes: []string{validation.CodeTooLong}, path: "segment_name"},
		{name: "eleven_assumptions", rule: strings.Replace(istanbulRule, `"assumptions":[]`, `"assumptions":["a","b","c","d","e","f","g","h","i","j","k"]`, 1), codes: []string{segment.CodeTooManyNotes}, path: "assumptions"},
		{name: "unsupported_301_code_points", rule: strings.Replace(istanbulRule, `"unsupported":[]`, `"unsupported":["`+strings.Repeat("ç", 301)+`"]`, 1), codes: []string{validation.CodeTooLong}, path: "unsupported[0]"},
	})
}

func TestBoundaryNumbers(t *testing.T) {
	t.Parallel()
	one := func(c string) string { return ruleJSON("and", group("and", c)) }
	rawAge := func(op, v string) string {
		return one(`{"type":"attribute_number","attribute":"age","operator":"` + op + `","value":` + v + `}`)
	}
	rawEvent := func(op, count, days string) string {
		return one(`{"type":"event","event":"purchase","count_operator":"` + op + `","count":` + count + `,"in_the_last_days":` + days + `}`)
	}
	bad := []string{segment.CodeOutOfRange}
	badType := []string{segment.CodeOutOfRange, validation.CodeWrongType}
	runRuleCases(t, []ruleCase{
		// Valid, on the edge.
		{name: "age_gte_0", rule: rawAge("gte", "0"), ok: true},
		{name: "age_eq_0", rule: rawAge("eq", "0"), ok: true},
		{name: "age_lte_0", rule: rawAge("lte", "0"), ok: true},
		{name: "age_neq_0", rule: rawAge("neq", "0"), ok: true},
		{name: "age_gt_0", rule: rawAge("gt", "0"), ok: true},
		{name: "age_eq_120", rule: rawAge("eq", "120"), ok: true},
		{name: "age_gte_120", rule: rawAge("gte", "120"), ok: true},
		{name: "age_lte_120", rule: rawAge("lte", "120"), ok: true},
		{name: "age_lt_120", rule: rawAge("lt", "120"), ok: true},
		{name: "days_1", rule: rawEvent("gte", "1", "1"), ok: true},
		{name: "days_365", rule: rawEvent("gte", "1", "365"), ok: true},
		{name: "count_0_eq", rule: rawEvent("eq", "0", "30"), ok: true},
		{name: "count_0_gte", rule: rawEvent("gte", "0", "30"), ok: true},
		{name: "count_0_lte", rule: rawEvent("lte", "0", "30"), ok: true},
		{name: "count_lt_1", rule: rawEvent("lt", "1", "30"), ok: true},
		{name: "count_1000_eq", rule: rawEvent("eq", "1000", "30"), ok: true},
		{name: "count_1000_gte", rule: rawEvent("gte", "1000", "30"), ok: true},
		{name: "count_1000_lte", rule: rawEvent("lte", "1000", "30"), ok: true},
		{name: "count_gt_999", rule: rawEvent("gt", "999", "30"), ok: true},
		{name: "count_gt_1000_is_satisfiable", rule: rawEvent("gt", "1000", "30"), ok: true, note: ""},

		// One step over.
		{name: "age_eq_minus_1", rule: rawAge("eq", "-1"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_eq_121", rule: rawAge("eq", "121"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_gte_121", rule: rawAge("gte", "121"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_lt_0_never_matches", rule: rawAge("lt", "0"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_gt_120_never_matches", rule: rawAge("gt", "120"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_lte_minus_1", rule: rawAge("lte", "-1"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_int32_overflow", rule: rawAge("eq", "2147483648"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_max_int64", rule: rawAge("eq", "9223372036854775807"), codes: bad, path: "groups[0].conditions[0].value"},
		{name: "age_beyond_int64", rule: rawAge("eq", "9223372036854775808"), codes: badType, path: "groups[0].conditions[0].value"},
		{name: "age_below_int64", rule: rawAge("eq", "-9223372036854775809"), codes: badType, path: "groups[0].conditions[0].value"},
		{name: "age_float", rule: rawAge("eq", "30.0"), codes: []string{validation.CodeWrongType}, path: "groups[0].conditions[0].value", note: "30.0 is a float literal; strict reading: not a whole number"},
		{name: "age_exponent", rule: rawAge("eq", "3e1"), codes: []string{validation.CodeWrongType}, path: "groups[0].conditions[0].value", note: "same"},
		{name: "age_string", rule: rawAge("eq", `"30"`), codes: []string{validation.CodeWrongType}, path: "groups[0].conditions[0].value"},
		{name: "age_null", rule: rawAge("eq", `null`), codes: []string{validation.CodeRequired}, path: "groups[0].conditions[0].value"},
		{name: "days_0", rule: rawEvent("gte", "1", "0"), codes: bad, path: "groups[0].conditions[0].in_the_last_days"},
		{name: "days_366", rule: rawEvent("gte", "1", "366"), codes: bad, path: "groups[0].conditions[0].in_the_last_days"},
		{name: "days_negative", rule: rawEvent("gte", "1", "-1"), codes: bad, path: "groups[0].conditions[0].in_the_last_days"},
		{name: "days_int32_overflow", rule: rawEvent("gte", "1", "2147483648"), codes: bad, path: "groups[0].conditions[0].in_the_last_days"},
		{name: "days_missing", rule: one(`{"type":"event","event":"purchase","count_operator":"gte","count":1}`), codes: []string{validation.CodeRequired}, path: "groups[0].conditions[0].in_the_last_days"},
		{name: "count_negative", rule: rawEvent("gte", "-1", "30"), codes: bad, path: "groups[0].conditions[0].count"},
		{name: "count_1001", rule: rawEvent("gte", "1001", "30"), codes: bad, path: "groups[0].conditions[0].count"},
		{name: "count_lt_0_never_matches", rule: rawEvent("lt", "0", "30"), codes: bad, path: "groups[0].conditions[0].count"},
		{name: "count_int32_overflow", rule: rawEvent("gte", "2147483648", "30"), codes: bad, path: "groups[0].conditions[0].count"},
		{name: "count_missing", rule: one(`{"type":"event","event":"purchase","count_operator":"gte","in_the_last_days":30}`), codes: []string{validation.CodeRequired}, path: "groups[0].conditions[0].count"},
	})
}

func TestContradictoryRules(t *testing.T) {
	t.Parallel()
	contra := []string{segment.CodeContradiction}
	runRuleCases(t, []ruleCase{
		// Contradictions that must be rejected (architecture §7.2: "no
		// contradictions (e.g. `is` and `is_not` on the same value)").
		{name: "age_gt_40_and_lt_30", rule: ruleJSON("and", group("and", age("gt", 40), age("lt", 30))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "age_gt_40_and_lt_30_across_groups", rule: ruleJSON("and", group("and", age("gt", 40)), group("and", age("lt", 30))), codes: contra, path: "groups[1].conditions[0]"},
		{name: "age_eq_30_and_eq_31", rule: ruleJSON("and", group("and", age("eq", 30), age("eq", 31))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "age_gte_50_and_lte_49", rule: ruleJSON("and", group("and", age("gte", 50), age("lte", 49))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "age_three_way", rule: ruleJSON("and", group("and", age("gte", 20), age("lte", 40), age("gt", 40))), codes: contra, path: "groups[0].conditions[2]"},
		{name: "city_is_and_is_not_same_value", rule: ruleJSON("and", group("and", cityIs("İstanbul"), cityIsNot("İstanbul"))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "city_is_one_value_and_another", rule: ruleJSON("and", group("and", cityIs("İstanbul"), cityIs("Ankara"))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "different_cities_in_groups_joined_by_and", rule: ruleJSON("and", group("and", cityIs("Berlin")), group("and", cityIs("İzmir"))), codes: contra, path: "groups[1].conditions[0]"},
		{name: "city_is_list_all_excluded", rule: ruleJSON("and", group("and", cityIs("İstanbul", "Ankara"), cityIsNot("İstanbul", "Ankara"))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "purchase_eq_0_and_gte_1_same_window", rule: ruleJSON("and", group("and", event("purchase", "eq", 0, 30), event("purchase", "gte", 1, 30))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "purchase_gt_5_and_lt_3_same_window", rule: ruleJSON("and", group("and", event("purchase", "gt", 5, 30), event("purchase", "lt", 3, 30))), codes: contra, path: "groups[0].conditions[1]"},
		{name: "age_eq_and_neq_same_value", rule: ruleJSON("and", group("and", age("eq", 30), age("neq", 30))), codes: contra, path: "groups[0].conditions[1]",
			note: "strict reading: 'no contradictions' includes eq X together with neq X, the numeric twin of is / is_not on the same value"},
		{name: "purchase_eq_and_neq_same_value", rule: ruleJSON("and", group("and", event("purchase", "eq", 0, 30), event("purchase", "neq", 0, 30))), codes: contra, path: "groups[0].conditions[1]", note: "same"},

		// Looks contradictory, is satisfiable: must be accepted.
		{name: "age_gt_40_or_lt_30_in_an_or_group", rule: ruleJSON("and", group("or", age("gt", 40), age("lt", 30))), ok: true},
		{name: "age_gt_40_or_lt_30_across_groups_joined_by_or", rule: ruleJSON("or", group("and", age("gt", 40)), group("and", age("lt", 30))), ok: true},
		{name: "purchase_eq_0_30d_and_gte_1_60d", rule: ruleJSON("and", group("and", event("purchase", "eq", 0, 30), event("purchase", "gte", 1, 60))), ok: true},
		{name: "age_gte_30_and_lte_30", rule: ruleJSON("and", group("and", age("gte", 30), age("lte", 30))), ok: true},
		{name: "city_is_and_country_is", rule: ruleJSON("and", group("and", cityIs("Berlin"), `{"type":"attribute_text","attribute":"country","operator":"is","values":["TR"]}`)), ok: true},
		{name: "is_or_is_not_same_value_in_an_or_group", rule: ruleJSON("and", group("or", cityIs("İstanbul"), cityIsNot("İstanbul"))), ok: true},
		{name: "different_cities_in_an_or_group", rule: ruleJSON("and", group("or", cityIs("İstanbul"), cityIs("Ankara"))), ok: true},
	})
}

func TestEmptyAndMissingLists(t *testing.T) {
	t.Parallel()
	cities := allCities()
	textCond := func(valuesJSON string) string {
		return ruleJSON("and", group("and", `{"type":"attribute_text","attribute":"city","operator":"is"`+valuesJSON+`}`))
	}
	dup21 := append(append([]string{}, cities...), cities[0], cities[1], cities[2])
	runRuleCases(t, []ruleCase{
		{name: "values_empty_list", rule: textCond(`,"values":[]`), codes: []string{segment.CodeEmptyValues}, path: "groups[0].conditions[0].values"},
		{name: "values_missing", rule: textCond(``), codes: []string{segment.CodeEmptyValues, validation.CodeRequired}, path: "groups[0].conditions[0].values"},
		{name: "values_null", rule: textCond(`,"values":null`), codes: []string{segment.CodeEmptyValues, validation.CodeRequired}, path: "groups[0].conditions[0].values"},
		{name: "values_empty_string", rule: textCond(`,"values":[""]`), codes: []string{segment.CodeUnknownValue}, path: "groups[0].conditions[0].values[0]"},
		{name: "values_blank_string", rule: textCond(`,"values":["  "]`), codes: []string{segment.CodeUnknownValue}, path: "groups[0].conditions[0].values[0]"},
		{name: "values_padded", rule: textCond(`,"values":[" İstanbul"]`), codes: []string{segment.CodeUnknownValue}, path: "groups[0].conditions[0].values[0]"},
		{name: "values_duplicate", rule: textCond(`,"values":["İstanbul","İstanbul"]`), codes: []string{segment.CodeDuplicateValue}, path: "groups[0].conditions[0].values[1]"},
		{name: "values_21_with_repeats", rule: textCond(`,"values":` + quote2(dup21)), codes: []string{segment.CodeTooManyValues}, path: "groups[0].conditions[0].values"},
		{name: "values_every_city_exactly_once", rule: textCond(`,"values":` + quote2(cities)), ok: true},

		{name: "groups_empty_list", rule: `{"segment_name":"x","groups_operator":"and","groups":[],"assumptions":[],"unsupported":[]}`, codes: []string{segment.CodeGroupCount}, path: "groups"},
		{name: "groups_missing", rule: `{"segment_name":"x","groups_operator":"and","assumptions":[],"unsupported":[]}`, codes: []string{segment.CodeGroupCount}, path: "groups"},
		{name: "groups_null", rule: `{"segment_name":"x","groups_operator":"and","groups":null,"assumptions":[],"unsupported":[]}`, codes: []string{segment.CodeGroupCount}, path: "groups"},
		{name: "conditions_empty_list", rule: ruleJSON("and", `{"operator":"and","conditions":[]}`), codes: []string{segment.CodeConditionCount}, path: "groups[0].conditions"},
		{name: "conditions_missing", rule: ruleJSON("and", `{"operator":"and"}`), codes: []string{segment.CodeConditionCount}, path: "groups[0].conditions"},
		{name: "group_is_null", rule: `{"segment_name":"x","groups_operator":"and","groups":[null],"assumptions":[],"unsupported":[]}`, codes: []string{validation.CodeWrongType}, path: "groups[0]"},
		{name: "condition_is_null", rule: ruleJSON("and", `{"operator":"and","conditions":[null]}`), codes: []string{validation.CodeWrongType}, path: "groups[0].conditions[0]"},
		{name: "condition_is_empty_object", rule: ruleJSON("and", group("and", `{}`)), codes: []string{validation.CodeRequired}, path: "groups[0].conditions[0].type"},
		{name: "segment_name_empty", rule: strings.Replace(istanbulRule, "Adversarial", "", 1), codes: []string{validation.CodeRequired}, path: "segment_name"},
		{name: "segment_name_blank", rule: strings.Replace(istanbulRule, "Adversarial", "   ", 1), codes: []string{validation.CodeRequired}, path: "segment_name"},
		{name: "groups_operator_missing", rule: `{"segment_name":"x","groups":[` + group("and", good) + `],"assumptions":[],"unsupported":[]}`, codes: []string{validation.CodeRequired}, path: "groups_operator"},
		{name: "assumption_blank", rule: strings.Replace(istanbulRule, `"assumptions":[]`, `"assumptions":["  "]`, 1), codes: []string{validation.CodeRequired}, path: "assumptions[0]"},
	})
}

func quote2(ss []string) string {
	parts := make([]string, len(ss))
	for i, s := range ss {
		parts[i] = quote(s)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// The audience of an accepted edge rule is what the data says. age >= 0 is
// everyone with a birthday (inclusive lower bound), age <= 0 is nobody, a rule
// naming an excluded-everything city list matches nobody, and the counts of
// every one of them add up.
func TestEdgeRulesCountExactly(t *testing.T) {
	t.Parallel()
	st := newStack(t)
	st.seedAudience()
	cases := []struct {
		name string
		rule string
		want int64
	}{
		{"age_gte_0_is_everyone_with_a_birthday", ruleJSON("and", group("and", age("gte", 0))), 10},
		{"age_neq_0_is_everyone", ruleJSON("and", group("and", age("neq", 0))), 10},
		{"age_lte_0_is_nobody", ruleJSON("and", group("and", age("lte", 0))), 0},
		{"age_eq_120_is_nobody", ruleJSON("and", group("and", age("eq", 120))), 0},
		{"every_city_is_everyone", ruleJSON("and", group("and", cityIs(allCities()...))), 10},
		{"no_city_is_nobody", ruleJSON("and", group("and", cityIsNot(allCities()...))), 0},
		{"istanbul", istanbulRule, 7},
		{"istanbul_or_ankara", ruleJSON("and", group("or", cityIs("İstanbul"), cityIs("Ankara"))), 8},
		{"two_groups_or", ruleJSON("or", group("and", cityIs("Berlin")), group("and", cityIs("İzmir"))), 2},
		{"max_rule_over_an_empty_event_table", maxRule("and", "and"), 0},
		{"max_rule_or_over_an_empty_event_table", maxRule("or", "or"), 0},
		{"purchase_eq_0_matches_everyone_without_events", ruleJSON("and", group("and", event("purchase", "eq", 0, 365))), 10},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := st.create(hostileBrief)
			r := st.putSegment(c.ID, tc.rule)
			if r.Status != http.StatusOK {
				t.Fatalf("status %d: %.400s", r.Status, r.Body)
			}
			got := r.campaign(t)
			requireCountsAddUp(t, got)
			if got.Segment.Counts.Matched != tc.want {
				t.Errorf("matched = %d, want %d", got.Segment.Counts.Matched, tc.want)
			}
			// Reachability never exceeds what consent allows, whatever the rule.
			if got.Segment.Counts.SMS.Reachable > int64(len(wantSMSUsers)) || got.Segment.Counts.Email.Reachable > int64(len(wantEmailUsers)) {
				t.Errorf("reachable %+v exceeds the consented audience", got.Segment.Counts)
			}
		})
	}
}
