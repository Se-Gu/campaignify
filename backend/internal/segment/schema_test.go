package segment_test

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

// Keywords structured outputs accept that the schema may use. Length and
// numeric keywords (minLength, maxItems, minimum, ...) are rejected by the
// API, and $ref could make the schema recursive; none may appear.
var allowedKeywords = map[string]bool{
	"type": true, "properties": true, "required": true, "additionalProperties": true,
	"items": true, "enum": true, "anyOf": true, "description": true,
}

func walkSchema(t *testing.T, path string, s map[string]any) {
	t.Helper()
	for k := range s {
		if !allowedKeywords[k] {
			t.Errorf("%s: keyword %q is not accepted by structured outputs (or not allowed here)", path, k)
		}
	}
	if s["type"] == "object" {
		if s["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties must be false", path)
		}
		props, _ := s["properties"].(map[string]any)
		var keys []string
		for k := range props {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		req, _ := s["required"].([]string)
		if !slices.Equal(keys, req) {
			t.Errorf("%s: required %v, want every property %v", path, req, keys)
		}
		for k, v := range props {
			walkSchema(t, path+"."+k, v.(map[string]any))
		}
	}
	if items, ok := s["items"]; ok {
		walkSchema(t, path+"[]", items.(map[string]any))
	}
	if variants, ok := s["anyOf"]; ok {
		for i, v := range variants.([]any) {
			walkSchema(t, fmt.Sprintf("%s|%d", path, i), v.(map[string]any))
		}
	}
}

func TestOutputSchemaUsesOnlyAcceptedKeywords(t *testing.T) {
	s := segment.NewEngine().OutputSchema()
	if _, err := json.Marshal(s); err != nil {
		t.Fatalf("OutputSchema is not JSON: %v", err)
	}
	walkSchema(t, "$", s)
}

// conforms checks v (decoded JSON) against the schema subset used above.
func conforms(s map[string]any, v any) error {
	if variants, ok := s["anyOf"].([]any); ok {
		for _, variant := range variants {
			if conforms(variant.(map[string]any), v) == nil {
				return nil
			}
		}
		return fmt.Errorf("%v matches no variant", v)
	}
	switch s["type"] {
	case "object":
		m, ok := v.(map[string]any)
		if !ok {
			return fmt.Errorf("%v is not an object", v)
		}
		props := s["properties"].(map[string]any)
		for _, k := range s["required"].([]string) {
			if _, ok := m[k]; !ok {
				return fmt.Errorf("missing %q", k)
			}
		}
		for k, val := range m {
			p, ok := props[k]
			if !ok {
				return fmt.Errorf("extra property %q", k)
			}
			if err := conforms(p.(map[string]any), val); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
	case "array":
		a, ok := v.([]any)
		if !ok {
			return fmt.Errorf("%v is not an array", v)
		}
		for i, el := range a {
			if err := conforms(s["items"].(map[string]any), el); err != nil {
				return fmt.Errorf("[%d]: %w", i, err)
			}
		}
	case "string":
		str, ok := v.(string)
		if !ok {
			return fmt.Errorf("%v is not a string", v)
		}
		if e, ok := s["enum"].([]string); ok && !slices.Contains(e, str) {
			return fmt.Errorf("%q is not in %v", str, e)
		}
	case "integer":
		f, ok := v.(float64)
		if !ok || f != math.Trunc(f) {
			return fmt.Errorf("%v is not an integer", v)
		}
	default:
		return fmt.Errorf("unexpected schema type %v", s["type"])
	}
	return nil
}

func asJSONValue(t *testing.T, r segment.Rule) any {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// The schema accepts real rules of every condition form, and its enums keep
// out what the validator rejects: an unknown spelling, a consent field.
func TestOutputSchemaAcceptsValidRulesAndEnforcesEnums(t *testing.T) {
	s := segment.NewEngine().OutputSchema()
	for _, r := range []segment.Rule{
		sampleRule(),
		rule(segment.Or, and(age(segment.OpGte, 30), text("gender", segment.OpIsNot, "male")), or(text("language", segment.OpIs, "en", "tr"))),
	} {
		if err := conforms(s, asJSONValue(t, r)); err != nil {
			t.Errorf("schema rejects a valid rule: %v", err)
		}
	}
	bad := sampleRule()
	bad.Groups[0].Conditions[0].Values = []string{"Istanbul"}
	if conforms(s, asJSONValue(t, bad)) == nil {
		t.Error("schema accepts an unknown city")
	}
	v := asJSONValue(t, sampleRule()).(map[string]any)
	v["groups"].([]any)[0].(map[string]any)["conditions"].([]any)[0].(map[string]any)["gdpr_optin"] = false
	if conforms(s, v) == nil {
		t.Error("schema accepts a consent field")
	}
}

// Each text attribute's values in the schema are exactly the reference
// data, the same source as the validator and Schema().
func TestOutputSchemaEnumsComeFromTheReferenceData(t *testing.T) {
	s := segment.NewEngine().OutputSchema()
	group := s["properties"].(map[string]any)["groups"].(map[string]any)["items"].(map[string]any)
	variants := group["properties"].(map[string]any)["conditions"].(map[string]any)["items"].(map[string]any)["anyOf"].([]any)
	found := map[string][]string{}
	for _, v := range variants {
		props := v.(map[string]any)["properties"].(map[string]any)
		if attr, ok := props["attribute"]; ok {
			name := attr.(map[string]any)["enum"].([]string)[0]
			if values, ok := props["values"]; ok {
				found[name] = values.(map[string]any)["items"].(map[string]any)["enum"].([]string)
			} else {
				found[name] = nil
			}
		}
		if e, ok := props["event"]; ok {
			var want []string
			for _, ev := range segment.Events {
				want = append(want, ev.Name)
			}
			if got := e.(map[string]any)["enum"].([]string); !reflect.DeepEqual(got, want) {
				t.Errorf("event enum %v, want %v", got, want)
			}
		}
	}
	for _, a := range segment.Attributes() {
		got, ok := found[a.Name]
		if !ok {
			t.Errorf("attribute %s has no variant", a.Name)
			continue
		}
		var want []string
		for _, o := range a.Values {
			want = append(want, o.Value)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s values %v, want %v", a.Name, got, want)
		}
	}
	if len(found) != len(segment.Attributes()) {
		t.Errorf("variants for %d attributes, want %d", len(found), len(segment.Attributes()))
	}
}

// Every option the builder schema offers is accepted by the validator: the
// builder can only offer what the server takes (D12). Each option is tried
// with neutral partners, so a valid combination exists for it.
func TestEveryBuilderOptionValidates(t *testing.T) {
	e := segment.NewEngine()
	b := segment.Schema()
	check := func(name string, r segment.Rule) {
		t.Helper()
		if errs := e.Validate(r); errs != nil {
			t.Errorf("%s: %v", name, errs)
		}
	}
	for _, l := range b.Logic {
		check("logic "+l.Value, rule(segment.Logic(l.Value), segment.Group{Operator: segment.Logic(l.Value), Conditions: []segment.Condition{age(segment.OpGte, 1)}}))
	}
	types := map[string]bool{}
	for _, a := range b.Attributes {
		types[string(a.Type)] = true
		switch a.Type {
		case segment.TypeAttributeText:
			for _, op := range b.TextOperators {
				for _, v := range a.Values {
					check(fmt.Sprintf("%s %s %s", a.Name, op.Value, v.Value), one(text(a.Name, op.Value, v.Value)))
				}
			}
		case segment.TypeAttributeNumber:
			for _, op := range b.CompareOperators {
				check(fmt.Sprintf("%s %s mid", a.Name, op.Value), one(segment.Condition{Type: a.Type, Attribute: a.Name, Operator: op.Value, Value: ptr((*a.Min + *a.Max) / 2)}))
			}
			check(a.Name+" min", one(segment.Condition{Type: a.Type, Attribute: a.Name, Operator: segment.OpGte, Value: a.Min}))
			check(a.Name+" max", one(segment.Condition{Type: a.Type, Attribute: a.Name, Operator: segment.OpLte, Value: a.Max}))
		}
	}
	types[string(segment.TypeEvent)] = true
	for _, ct := range b.ConditionTypes {
		if !types[ct.Value] {
			t.Errorf("condition type %s has no attribute or event to use", ct.Value)
		}
	}
	for _, evt := range b.Events {
		for _, op := range b.CompareOperators {
			check(evt.Name+" "+op.Value, one(ev(evt.Name, op.Value, 1, 30)))
		}
	}
	lim := b.Limits
	check("min days", one(ev("purchase", segment.OpGte, 1, lim.MinDays)))
	check("max days", one(ev("purchase", segment.OpGte, 1, lim.MaxDays)))
	check("min count", one(ev("purchase", segment.OpGte, lim.MinCount, 30)))
	check("max count", one(ev("purchase", segment.OpGte, lim.MaxCount, 30)))
	allCities := make([]string, 0, lim.MaxValues)
	for _, c := range segment.Cities {
		allCities = append(allCities, c.Name)
	}
	check("max values", one(text("city", segment.OpIs, allCities[:min(lim.MaxValues, len(allCities))]...)))
	groups := make([]segment.Group, lim.MaxGroups)
	for i := range groups {
		groups[i] = and(conds(lim.MaxConditionsPerGroup)...)
	}
	check("max groups and conditions", rule(segment.Or, groups...))
	check("max name", with(sampleRule(), func(r *segment.Rule) {
		r.SegmentName = strings.Repeat("ş", lim.MaxSegmentNameLength)
	}))
}
