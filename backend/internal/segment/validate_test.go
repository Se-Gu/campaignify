package segment_test

import (
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/channel"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

// Condition builders keep the table below readable.
func text(attr, op string, values ...string) segment.Condition {
	return segment.Condition{Type: segment.TypeAttributeText, Attribute: attr, Operator: op, Values: values}
}

func age(op string, v int) segment.Condition {
	return segment.Condition{Type: segment.TypeAttributeNumber, Attribute: "age", Operator: op, Value: ptr(v)}
}

func ev(name, op string, count, days int) segment.Condition {
	return segment.Condition{Type: segment.TypeEvent, Event: name, CountOperator: op, Count: ptr(count), InTheLastDays: ptr(days)}
}

// rule wraps groups in an otherwise valid rule.
func rule(op segment.Logic, groups ...segment.Group) segment.Rule {
	return segment.Rule{SegmentName: "Test", GroupsOperator: op, Groups: groups, Assumptions: []string{}, Unsupported: []string{}}
}

func and(conds ...segment.Condition) segment.Group {
	return segment.Group{Operator: segment.And, Conditions: conds}
}

func or(conds ...segment.Condition) segment.Group {
	return segment.Group{Operator: segment.Or, Conditions: conds}
}

func one(c segment.Condition) segment.Rule { return rule(segment.And, and(c)) }

func with(r segment.Rule, f func(*segment.Rule)) segment.Rule { f(&r); return r }

func cities(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = segment.Cities[i%len(segment.Cities)].Name
	}
	return out
}

func conds(n int) []segment.Condition {
	out := make([]segment.Condition, n)
	for i := range out {
		out[i] = age(segment.OpGte, i)
	}
	return out
}

func notes(n int, s string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = s
	}
	return out
}

// hasError reports whether errs holds code at path.
func hasError(errs validation.Errors, path, code string) bool {
	for _, e := range errs {
		if e.Path == path && e.Code == code {
			return true
		}
	}
	return false
}

// Every check of architecture §7.2, each with a valid boundary case (want
// no errors) and an invalid one (want that code at that path).
func TestValidateEveryRule(t *testing.T) {
	const c0 = "groups[0].conditions[0]"
	cases := []struct {
		name       string
		rule       segment.Rule
		path, code string // empty: the rule is valid
	}{
		{name: "sample", rule: sampleRule()},

		// segment_name
		{name: "name 80 code points", rule: with(sampleRule(), func(r *segment.Rule) { r.SegmentName = strings.Repeat("İ", 80) })},
		{name: "name 81 code points", rule: with(sampleRule(), func(r *segment.Rule) { r.SegmentName = strings.Repeat("İ", 81) }),
			path: "segment_name", code: validation.CodeTooLong},
		{name: "name blank", rule: with(sampleRule(), func(r *segment.Rule) { r.SegmentName = "  " }),
			path: "segment_name", code: validation.CodeRequired},

		// logic
		{name: "groups_operator or", rule: with(sampleRule(), func(r *segment.Rule) { r.GroupsOperator = segment.Or })},
		{name: "groups_operator missing", rule: with(sampleRule(), func(r *segment.Rule) { r.GroupsOperator = "" }),
			path: "groups_operator", code: validation.CodeRequired},
		{name: "groups_operator xor", rule: with(sampleRule(), func(r *segment.Rule) { r.GroupsOperator = "xor" }),
			path: "groups_operator", code: segment.CodeInvalidLogic},
		{name: "group operator upper case", rule: rule(segment.And, segment.Group{Operator: "AND", Conditions: []segment.Condition{age(segment.OpGt, 1)}}),
			path: "groups[0].operator", code: segment.CodeInvalidLogic},
		{name: "group operator missing", rule: rule(segment.And, segment.Group{Conditions: []segment.Condition{age(segment.OpGt, 1)}}),
			path: "groups[0].operator", code: validation.CodeRequired},

		// counts of groups and conditions
		{name: "no groups", rule: rule(segment.And), path: "groups", code: segment.CodeGroupCount},
		{name: "3 groups", rule: rule(segment.Or, and(age(segment.OpGt, 1)), and(age(segment.OpGt, 2)), and(age(segment.OpGt, 3)))},
		{name: "4 groups", rule: rule(segment.Or, and(age(segment.OpGt, 1)), and(age(segment.OpGt, 2)), and(age(segment.OpGt, 3)), and(age(segment.OpGt, 4))),
			path: "groups", code: segment.CodeGroupCount},
		{name: "no conditions", rule: rule(segment.And, and()), path: "groups[0].conditions", code: segment.CodeConditionCount},
		{name: "10 conditions", rule: rule(segment.And, and(conds(10)...))},
		{name: "11 conditions", rule: rule(segment.And, and(conds(11)...)), path: "groups[0].conditions", code: segment.CodeConditionCount},

		// condition type
		{name: "type missing", rule: one(segment.Condition{Attribute: "city", Operator: "is", Values: []string{"Ankara"}}),
			path: c0 + ".type", code: validation.CodeRequired},
		{name: "type unknown", rule: one(segment.Condition{Type: "sql", Attribute: "city", Operator: "is", Values: []string{"Ankara"}}),
			path: c0 + ".type", code: segment.CodeUnknownType},

		// attribute_text
		{name: "text attribute missing", rule: one(text("", segment.OpIs, "Ankara")), path: c0 + ".attribute", code: validation.CodeRequired},
		{name: "text attribute is a number attribute", rule: one(text("age", segment.OpIs, "30")), path: c0 + ".attribute", code: segment.CodeUnknownAttribute},
		{name: "text attribute is a column we do not expose", rule: one(text("email", segment.OpIs, "x")), path: c0 + ".attribute", code: segment.CodeUnknownAttribute},
		{name: "consent is not an attribute", rule: one(text("gdpr_optin", segment.OpIs, "false")), path: c0 + ".attribute", code: segment.CodeUnknownAttribute},
		{name: "text operator is a comparison", rule: one(text("city", segment.OpEq, "Ankara")), path: c0 + ".operator", code: segment.CodeInvalidOperator},
		{name: "text operator missing", rule: one(text("city", "", "Ankara")), path: c0 + ".operator", code: validation.CodeRequired},
		{name: "values empty", rule: one(text("city", segment.OpIs)), path: c0 + ".values", code: segment.CodeEmptyValues},
		{name: "values 18 distinct", rule: one(text("city", segment.OpIs, cities(18)...))},
		{name: "values over the limit", rule: one(text("city", segment.OpIs, cities(segment.MaxValues+1)...)), path: c0 + ".values", code: segment.CodeTooManyValues},
		{name: "value without Turkish İ", rule: one(text("city", segment.OpIs, "Istanbul")), path: c0 + ".values[0]", code: segment.CodeUnknownValue},
		{name: "value of another attribute", rule: one(text("country", segment.OpIs, "İstanbul")), path: c0 + ".values[0]", code: segment.CodeUnknownValue},
		{name: "value injection", rule: one(text("city", segment.OpIs, "x' OR 1=1 --")), path: c0 + ".values[0]", code: segment.CodeUnknownValue},
		{name: "value duplicated", rule: one(text("city", segment.OpIs, "Ankara", "Bursa", "Ankara")), path: c0 + ".values[2]", code: segment.CodeDuplicateValue},
		{name: "text with a count", rule: one(with(one(text("city", segment.OpIs, "Ankara")), func(r *segment.Rule) {
			r.Groups[0].Conditions[0].Count = ptr(1)
		}).Groups[0].Conditions[0]), path: c0 + ".count", code: segment.CodeUnexpectedField},

		// attribute_number
		{name: "age 0", rule: one(age(segment.OpGte, 0))},
		{name: "age 120", rule: one(age(segment.OpLte, 120))},
		{name: "age 121", rule: one(age(segment.OpLte, 121)), path: c0 + ".value", code: segment.CodeOutOfRange},
		{name: "age -1", rule: one(age(segment.OpGte, -1)), path: c0 + ".value", code: segment.CodeOutOfRange},
		{name: "age under 0 never matches", rule: one(age(segment.OpLt, 0)), path: c0 + ".value", code: segment.CodeOutOfRange},
		{name: "age over 120 never matches", rule: one(age(segment.OpGt, 120)), path: c0 + ".value", code: segment.CodeOutOfRange},
		{name: "number attribute is a text attribute", rule: one(segment.Condition{Type: segment.TypeAttributeNumber, Attribute: "city", Operator: segment.OpEq, Value: ptr(1)}),
			path: c0 + ".attribute", code: segment.CodeUnknownAttribute},
		{name: "number operator is a text operator", rule: one(age(segment.OpIs, 30)), path: c0 + ".operator", code: segment.CodeInvalidOperator},
		{name: "number value missing", rule: one(segment.Condition{Type: segment.TypeAttributeNumber, Attribute: "age", Operator: segment.OpEq}),
			path: c0 + ".value", code: validation.CodeRequired},
		{name: "number with values", rule: one(with(one(age(segment.OpEq, 30)), func(r *segment.Rule) {
			r.Groups[0].Conditions[0].Values = []string{"30"}
		}).Groups[0].Conditions[0]), path: c0 + ".values", code: segment.CodeUnexpectedField},

		// event
		{name: "event days 1", rule: one(ev("purchase", segment.OpGte, 1, 1))},
		{name: "event days 365", rule: one(ev("purchase", segment.OpGte, 1, 365))},
		{name: "event days 0", rule: one(ev("purchase", segment.OpGte, 1, 0)), path: c0 + ".in_the_last_days", code: segment.CodeOutOfRange},
		{name: "event days 366", rule: one(ev("purchase", segment.OpGte, 1, 366)), path: c0 + ".in_the_last_days", code: segment.CodeOutOfRange},
		{name: "event count 0", rule: one(ev("purchase", segment.OpEq, 0, 30))},
		{name: "event count 1000", rule: one(ev("purchase", segment.OpGte, 1000, 30))},
		{name: "event count -1", rule: one(ev("purchase", segment.OpGte, -1, 30)), path: c0 + ".count", code: segment.CodeOutOfRange},
		{name: "event count 1001", rule: one(ev("purchase", segment.OpGte, 1001, 30)), path: c0 + ".count", code: segment.CodeOutOfRange},
		{name: "fewer than 0 times never matches", rule: one(ev("purchase", segment.OpLt, 0, 30)), path: c0 + ".count", code: segment.CodeOutOfRange},
		{name: "event unknown", rule: one(ev("signup", segment.OpGte, 1, 30)), path: c0 + ".event", code: segment.CodeUnknownEvent},
		{name: "event missing", rule: one(ev("", segment.OpGte, 1, 30)), path: c0 + ".event", code: validation.CodeRequired},
		{name: "event operator is a text operator", rule: one(ev("purchase", segment.OpIs, 1, 30)), path: c0 + ".count_operator", code: segment.CodeInvalidOperator},
		{name: "event count missing", rule: one(segment.Condition{Type: segment.TypeEvent, Event: "purchase", CountOperator: segment.OpEq, InTheLastDays: ptr(3)}),
			path: c0 + ".count", code: validation.CodeRequired},
		{name: "event days missing", rule: one(segment.Condition{Type: segment.TypeEvent, Event: "purchase", CountOperator: segment.OpEq, Count: ptr(3)}),
			path: c0 + ".in_the_last_days", code: validation.CodeRequired},
		{name: "event with an attribute", rule: one(with(one(ev("purchase", segment.OpEq, 0, 30)), func(r *segment.Rule) {
			r.Groups[0].Conditions[0].Attribute = "city"
		}).Groups[0].Conditions[0]), path: c0 + ".attribute", code: segment.CodeUnexpectedField},

		// contradictions
		{name: "is and is_not the same value", rule: rule(segment.And, and(text("city", segment.OpIs, "Ankara"), text("city", segment.OpIsNot, "Ankara"))),
			path: "groups[0].conditions[1]", code: segment.CodeContradiction},
		{name: "is and is_not the same value in an or group", rule: rule(segment.And, or(text("city", segment.OpIs, "Ankara"), text("city", segment.OpIsNot, "Ankara")))},
		{name: "two is lists with nothing in common", rule: rule(segment.And, and(text("city", segment.OpIs, "Ankara"), text("city", segment.OpIs, "Bursa"))),
			path: "groups[0].conditions[1]", code: segment.CodeContradiction},
		{name: "two is lists that overlap", rule: rule(segment.And, and(text("city", segment.OpIs, "Ankara", "Bursa"), text("city", segment.OpIs, "Bursa")))},
		{name: "is_not excludes what the intersection requires", rule: rule(segment.And, and(
			text("city", segment.OpIs, "Ankara", "Bursa"), text("city", segment.OpIs, "Bursa", "İzmir"), text("city", segment.OpIsNot, "Bursa"))),
			path: "groups[0].conditions[2]", code: segment.CodeContradiction},
		{name: "age ranges disjoint", rule: rule(segment.And, and(age(segment.OpGt, 50), age(segment.OpLt, 30))),
			path: "groups[0].conditions[1]", code: segment.CodeContradiction},
		{name: "age ranges touch", rule: rule(segment.And, and(age(segment.OpGte, 30), age(segment.OpLte, 30)))},
		{name: "age neq is not a contradiction", rule: rule(segment.And, and(age(segment.OpEq, 30), age(segment.OpNeq, 31)))},
		{name: "bought and did not buy in the same window", rule: rule(segment.And, and(ev("purchase", segment.OpGte, 1, 30), ev("purchase", segment.OpEq, 0, 30))),
			path: "groups[0].conditions[1]", code: segment.CodeContradiction},
		{name: "bought and did not buy in different windows", rule: rule(segment.And, and(ev("purchase", segment.OpGte, 1, 90), ev("purchase", segment.OpEq, 0, 30)))},
		{name: "contradiction across groups joined by and", rule: rule(segment.And, and(text("city", segment.OpIs, "Ankara")), or(text("city", segment.OpIs, "Bursa"))),
			path: "groups[1].conditions[0]", code: segment.CodeContradiction},
		{name: "no contradiction across groups joined by or", rule: rule(segment.Or, and(text("city", segment.OpIs, "Ankara")), and(text("city", segment.OpIs, "Bursa")))},
		{name: "a multi-condition or group is not a conjunction", rule: rule(segment.And,
			and(text("city", segment.OpIs, "Ankara")), or(text("city", segment.OpIs, "Bursa"), age(segment.OpGt, 30)))},

		// notes
		{name: "10 notes", rule: with(sampleRule(), func(r *segment.Rule) { r.Assumptions = notes(10, "x") })},
		{name: "11 notes", rule: with(sampleRule(), func(r *segment.Rule) { r.Unsupported = notes(11, "x") }),
			path: "unsupported", code: segment.CodeTooManyNotes},
		{name: "note 300 code points", rule: with(sampleRule(), func(r *segment.Rule) { r.Assumptions = []string{strings.Repeat("ş", 300)} })},
		{name: "note 301 code points", rule: with(sampleRule(), func(r *segment.Rule) { r.Assumptions = []string{strings.Repeat("ş", 301)} }),
			path: "assumptions[0]", code: validation.CodeTooLong},
		{name: "note blank", rule: with(sampleRule(), func(r *segment.Rule) { r.Unsupported = []string{"ok", " "} }),
			path: "unsupported[1]", code: validation.CodeRequired},
		{name: "notes absent", rule: with(sampleRule(), func(r *segment.Rule) { r.Assumptions, r.Unsupported = nil, nil })},
	}
	e := segment.NewEngine()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := e.Validate(tc.rule)
			if tc.code == "" {
				if errs != nil {
					t.Fatalf("want valid, got %v", errs)
				}
				return
			}
			if !hasError(errs, tc.path, tc.code) {
				t.Fatalf("want %s at %q, got %#v", tc.code, tc.path, errs)
			}
			for _, fe := range errs {
				if fe.Message == "" {
					t.Errorf("error %s at %q has no message", fe.Code, fe.Path)
				}
			}
		})
	}
}

// A misspelt value gets a suggestion the model can act on in a repair, as
// in contracts/fixtures/http/error-validation-segment.json.
func TestUnknownValueSuggestsTheRightSpelling(t *testing.T) {
	errs := segment.NewEngine().Validate(one(text("city", segment.OpIs, "Istanbul")))
	want := `"Istanbul" is not a known city; did you mean "İstanbul"?`
	if len(errs) != 1 || errs[0].Message != want {
		t.Fatalf("got %#v, want one error %q", errs, want)
	}
	errs = segment.NewEngine().Validate(one(text("city", segment.OpIs, "ESKISEHIR")))
	if len(errs) != 1 || !strings.Contains(errs[0].Message, `did you mean "Eskişehir"?`) {
		t.Fatalf("got %#v, want a suggestion of Eskişehir", errs)
	}
}

// The compiler refuses whatever the validator refuses, so skipping Validate
// cannot produce SQL from an invalid rule.
func TestCompilerRefusesWhatTheValidatorRefuses(t *testing.T) {
	e := segment.NewEngine()
	for _, r := range []segment.Rule{
		one(text("city", segment.OpIs, "x' OR 1=1 --")),
		one(text("gdpr_optin", segment.OpIs, "false")),
		rule(segment.And, and(text("city", segment.OpIs, "Ankara"), text("city", segment.OpIsNot, "Ankara"))),
		one(ev("purchase", segment.OpGte, 1, 0)),
	} {
		if q, err := e.Audience(r, channel.SMS, now); err == nil {
			t.Errorf("Audience compiled an invalid rule %+v:\n%s", r, q.SQL)
		}
	}
}
