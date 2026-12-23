package segment_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/internal/validation"
)

const sampleJSON = `{
  "segment_name": "İstanbul sepeti terk edenler",
  "groups_operator": "and",
  "groups": [{"operator": "and", "conditions": [
    {"type": "attribute_text", "attribute": "city", "operator": "is", "values": ["İstanbul"]},
    {"type": "event", "event": "item_added_to_cart", "count_operator": "gte", "count": 1, "in_the_last_days": 30},
    {"type": "event", "event": "purchase", "count_operator": "eq", "count": 0, "in_the_last_days": 30}
  ]}],
  "assumptions": [],
  "unsupported": []
}`

func TestDecodeAcceptsTheSampleRule(t *testing.T) {
	got, errs := segment.NewEngine().Decode([]byte(sampleJSON))
	if errs != nil {
		t.Fatalf("Decode: %v", errs)
	}
	if !reflect.DeepEqual(got, sampleRule()) {
		t.Fatalf("Decode = %+v, want %+v", got, sampleRule())
	}
}

// The rule inside the frozen API fixture decodes, so what the API returns
// can be sent straight back by the builder.
func TestDecodeAcceptsTheFixtureRule(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/fixtures/http/campaign-segment.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Segment struct {
			Rule json.RawMessage `json:"rule"`
		} `json:"segment"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if _, errs := segment.NewEngine().Decode(doc.Segment.Rule); errs != nil {
		t.Fatalf("Decode(fixture rule): %v", errs)
	}
}

// json.Marshal of a Go rule (nil notes become null) decodes back unchanged
// apart from null meaning absent.
func TestDecodeRoundTripsMarshal(t *testing.T) {
	r := sampleRule()
	r.Assumptions, r.Unsupported = nil, nil
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	got, errs := segment.NewEngine().Decode(raw)
	if errs != nil {
		t.Fatalf("Decode(%s): %v", raw, errs)
	}
	if !reflect.DeepEqual(got, r) {
		t.Fatalf("round trip = %+v, want %+v", got, r)
	}
}

func TestDecodeRejects(t *testing.T) {
	const c1 = "groups[0].conditions[1]"
	cases := []struct {
		name       string
		raw        string
		path, code string
	}{
		{"empty", ``, "", validation.CodeInvalidJSON},
		{"not JSON", `segment: everyone`, "", validation.CodeInvalidJSON},
		{"an array", `[` + sampleJSON + `]`, "", validation.CodeInvalidJSON},
		{"a string", `"SELECT * FROM users"`, "", validation.CodeInvalidJSON},
		{"truncated", sampleJSON[:len(sampleJSON)/2], "", validation.CodeInvalidJSON},
		{"trailing data", sampleJSON + `{}`, "", validation.CodeInvalidJSON},
		{"trailing garbage", sampleJSON + ` x`, "", validation.CodeInvalidJSON},

		// Exact field names (found at Gate 1: encoding/json matched case-insensitively).
		{"wrong-case root field", strings.Replace(sampleJSON, `"segment_name"`, `"Segment_Name"`, 1), "Segment_Name", validation.CodeUnknownField},
		{"upper-case root field", strings.Replace(sampleJSON, `"groups_operator"`, `"GROUPS_OPERATOR"`, 1), "GROUPS_OPERATOR", validation.CodeUnknownField},
		{"wrong-case group field", strings.Replace(sampleJSON, `"conditions"`, `"Conditions"`, 1), "groups[0].Conditions", validation.CodeUnknownField},
		{"wrong-case condition field", strings.Replace(sampleJSON, `"values"`, `"Values"`, 1), "groups[0].conditions[0].Values", validation.CodeUnknownField},

		// Unknown fields: the schema has no consent, SQL or send capability.
		{"unknown root field", strings.Replace(sampleJSON, `"assumptions"`, `"sql": "DROP TABLE users", "assumptions"`, 1), "sql", validation.CodeUnknownField},
		{"consent field in a condition", strings.Replace(sampleJSON, `"type": "attribute_text",`, `"type": "attribute_text", "gdpr_optin": false,`, 1),
			"groups[0].conditions[0].gdpr_optin", validation.CodeUnknownField},
		{"unknown group field", strings.Replace(sampleJSON, `"operator": "and", "conditions"`, `"operator": "and", "include_unsubscribed": true, "conditions"`, 1),
			"groups[0].include_unsubscribed", validation.CodeUnknownField},
		{"duplicate key", strings.Replace(sampleJSON, `"assumptions"`, `"segment_name": "again", "assumptions"`, 1), "segment_name", validation.CodeInvalidJSON},

		// JSON types, reported at indexed paths.
		{"count as a string", strings.Replace(sampleJSON, `"count": 1,`, `"count": "1",`, 1), c1 + ".count", validation.CodeWrongType},
		{"count as a fraction", strings.Replace(sampleJSON, `"count": 1,`, `"count": 1.5,`, 1), c1 + ".count", validation.CodeWrongType},
		{"count with an exponent", strings.Replace(sampleJSON, `"count": 1,`, `"count": 1e2,`, 1), c1 + ".count", validation.CodeWrongType},
		{"count too big for int", strings.Replace(sampleJSON, `"count": 1,`, `"count": 99999999999999999999999,`, 1), c1 + ".count", validation.CodeWrongType},
		{"values as a string", strings.Replace(sampleJSON, `["İstanbul"]`, `"İstanbul"`, 1), "groups[0].conditions[0].values", validation.CodeWrongType},
		{"value in values as a number", strings.Replace(sampleJSON, `["İstanbul"]`, `["İstanbul", 34]`, 1), "groups[0].conditions[0].values[1]", validation.CodeWrongType},
		{"unbalanced brackets", strings.Replace(sampleJSON, `"groups": [{`, `"groups": [[{`, 1), "", validation.CodeInvalidJSON},
		{"a group as an array", `{"segment_name":"x","groups_operator":"and","groups":[[]],"assumptions":[],"unsupported":[]}`, "groups[0]", validation.CodeWrongType},
		{"segment_name as an object", strings.Replace(sampleJSON, `"İstanbul sepeti terk edenler"`, `{"$gt": ""}`, 1), "segment_name", validation.CodeWrongType},
		{"type as a boolean", strings.Replace(sampleJSON, `"type": "attribute_text"`, `"type": true`, 1), "groups[0].conditions[0].type", validation.CodeWrongType},

		// After decoding, every semantic check runs.
		{"semantic check", strings.Replace(sampleJSON, `"in_the_last_days": 30}`, `"in_the_last_days": 400}`, 1), c1 + ".in_the_last_days", segment.CodeOutOfRange},
		{"null scalar is absent", strings.Replace(sampleJSON, `"count": 1,`, `"count": null,`, 1), c1 + ".count", validation.CodeRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, errs := segment.NewEngine().Decode([]byte(tc.raw))
			if !hasError(errs, tc.path, tc.code) {
				t.Fatalf("want %s at %q, got %#v", tc.code, tc.path, errs)
			}
			if tc.code != segment.CodeOutOfRange && tc.code != validation.CodeRequired && !reflect.DeepEqual(r, segment.Rule{}) {
				t.Errorf("a document that failed decoding returned a rule: %+v", r)
			}
		})
	}
}

// A wrong-case field name is not silently mapped; the message names the
// right one, so the repair attempt can fix it.
func TestWrongCaseFieldIsRejectedWithASuggestion(t *testing.T) {
	_, errs := segment.NewEngine().Decode([]byte(strings.Replace(sampleJSON, `"segment_name"`, `"Segment_Name"`, 1)))
	if !hasError(errs, "Segment_Name", validation.CodeUnknownField) {
		t.Fatalf("got %#v", errs)
	}
	for _, e := range errs {
		if e.Path == "Segment_Name" && !strings.Contains(e.Message, `did you mean "segment_name"?`) {
			t.Errorf("message %q does not suggest segment_name", e.Message)
		}
	}
}

// Several shape errors are reported together, not one per attempt.
func TestDecodeReportsEveryShapeError(t *testing.T) {
	raw := strings.NewReplacer(`"count": 1,`, `"count": "1",`, `"segment_name"`, `"name"`, `"values"`, `"vals"`).Replace(sampleJSON)
	_, errs := segment.NewEngine().Decode([]byte(raw))
	for _, want := range [][2]string{
		{"name", validation.CodeUnknownField},
		{"groups[0].conditions[0].vals", validation.CodeUnknownField},
		{"groups[0].conditions[1].count", validation.CodeWrongType},
	} {
		if !hasError(errs, want[0], want[1]) {
			t.Errorf("missing %s at %q in %#v", want[1], want[0], errs)
		}
	}
}

// The validator's errors are exactly the frozen fixture's fields for the
// same mistakes, so the API example and the code cannot drift apart.
func TestErrorsMatchTheValidationFixture(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/fixtures/http/error-validation-segment.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Error struct {
			Fields validation.Errors `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	bad := strings.NewReplacer(`["İstanbul"]`, `["Istanbul"]`, `"count": 1, "in_the_last_days": 30`, `"count": 1, "in_the_last_days": 400`).Replace(sampleJSON)
	_, errs := segment.NewEngine().Decode([]byte(bad))
	if !reflect.DeepEqual(errs, doc.Error.Fields) {
		t.Fatalf("errors:\n got %#v\nwant %#v", errs, doc.Error.Fields)
	}
}
