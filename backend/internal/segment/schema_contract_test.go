package segment

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"
)

var update = flag.Bool("update", false, "rewrite contracts/fixtures/http/segment-schema.json from Schema()")

const schemaFixture = "../../../contracts/fixtures/http/segment-schema.json"

// The builder schema is a contract with the web: the group builder offers
// exactly what this fixture lists (D12).
func TestSchemaMatchesFixture(t *testing.T) {
	got, err := json.MarshalIndent(Schema(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile(schemaFixture, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(schemaFixture)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("Schema() differs from %s; if the change is intended, it is a contract change: rerun with -update and review the diff", schemaFixture)
	}
}

func TestReferenceDataIsConsistent(t *testing.T) {
	countries := map[string]bool{}
	for _, c := range Countries {
		countries[c.Value] = true
	}
	seen := map[string]bool{}
	for _, c := range Cities {
		if !countries[c.Country] {
			t.Errorf("city %s has unknown country %s", c.Name, c.Country)
		}
		if seen[c.Name] {
			t.Errorf("duplicate city %s", c.Name)
		}
		seen[c.Name] = true
	}
	for _, a := range Attributes() {
		switch a.Type {
		case TypeAttributeText:
			if len(a.Values) == 0 || a.Min != nil || a.Max != nil {
				t.Errorf("text attribute %s needs values and no bounds", a.Name)
			}
		case TypeAttributeNumber:
			if len(a.Values) != 0 || a.Min == nil || a.Max == nil {
				t.Errorf("number attribute %s needs bounds and no values", a.Name)
			}
		default:
			t.Errorf("attribute %s has type %s", a.Name, a.Type)
		}
	}
}
