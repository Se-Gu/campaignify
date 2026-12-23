package content

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// GoldenVector is one case of contracts/fixtures/content/golden.json. The
// validator's own tests (and the web counters) run every vector; this test
// only keeps the file in the shape of the contract types.
type GoldenVector struct {
	Name         string             `json:"name"`
	Why          string             `json:"why"`
	Content      Content            `json:"content"`
	Lengths      PlaceholderLengths `json:"lengths"`
	URLAllowlist []string           `json:"url_allowlist,omitempty"`
	Expect       struct {
		Errors      []string    `json:"errors"` // "path:code", sorted
		Measurement Measurement `json:"measurement"`
	} `json:"expect"`
}

// LoadGolden reads the golden vectors; path is relative to the test's
// package directory.
func LoadGolden(t *testing.T, path string) []GoldenVector {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Description string         `json:"description"`
		Vectors     []GoldenVector `json:"vectors"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatalf("golden vectors do not match the contract types: %v", err)
	}
	return file.Vectors
}

func TestGoldenVectorsMatchContract(t *testing.T) {
	known := map[string]bool{
		"required": true, "too_long": true, CodeUnknownPlaceholder: true, CodeMalformedPlaceholder: true,
		CodeURLNotAllowed: true, CodeNewlineInSubject: true, CodeControlCharacter: true,
	}
	vs := LoadGolden(t, "../../../contracts/fixtures/content/golden.json")
	if len(vs) < 20 {
		t.Fatalf("only %d vectors", len(vs))
	}
	for _, v := range vs {
		for _, e := range v.Expect.Errors {
			path, code, ok := strings.Cut(e, ":")
			if !ok || !known[code] || (path != string(FieldSMS) && path != string(FieldEmailSubject) && path != string(FieldEmailBody)) {
				t.Errorf("%s: unknown error %q", v.Name, e)
			}
		}
		m := v.Expect.Measurement
		for _, f := range []FieldMeasure{m.SMS, m.EmailSubject, m.EmailBody} {
			if f.Limit != Limit(f.Field) {
				t.Errorf("%s: %s limit %d, want %d", v.Name, f.Field, f.Limit, Limit(f.Field))
			}
		}
	}
}
