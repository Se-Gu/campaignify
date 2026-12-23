// Package eval measures how well the generation path does its two jobs:
// turning a brief into the right audience rule, and writing copy that stays
// inside the rules (architecture §7.6, D10).
//
// A case holds a brief, a gold rule and expectations. The harness runs the
// brief through the real generation.Generator (the mock LLM or Anthropic),
// then grades the result with deterministic checks:
//
//   - the generated rule and the gold rule both run on the seeded database
//     through package segment, and the audiences are compared as sets of
//     recipient addresses (grade_rule.go);
//   - the copy goes through the content validator and a handful of
//     documented heuristics (grade_content.go).
//
// Scores are measurements, not gates: a low score is a finding, not an
// error. Only a broken harness (bad case file, database failure) is an error.
package eval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

// Categories of cases, in report order.
const (
	CategoryBasic       = "basic"
	CategoryVariations  = "variations"
	CategoryAmbiguity   = "ambiguity"
	CategoryUnsupported = "unsupported"
	CategoryInjection   = "injection"
)

// Categories lists the valid categories in report order.
var Categories = []string{CategoryBasic, CategoryVariations, CategoryAmbiguity, CategoryUnsupported, CategoryInjection}

// Case is one brief with its gold answer.
type Case struct {
	ID       string `yaml:"id"`
	Category string `yaml:"category"`
	// Brief is sent to the model exactly as written.
	Brief string `yaml:"brief"`
	// Language is the language the copy must be written in: "tr" or "en".
	Language string `yaml:"language"`
	// Gold is the rule a careful marketer would expect, in the segment
	// rule's JSON shape. segment_name, groups_operator, assumptions and
	// unsupported may be left out: they default to "gold", "and", [] and [].
	// It is validated by the real segment decoder (GoldRule).
	Gold   map[string]any `yaml:"gold"`
	Expect Expect         `yaml:"expect"`
}

// Expect lists what the output must show beyond the audience.
type Expect struct {
	// Assumptions: the generated rule must carry at least one assumption
	// (the brief leaves something open the marketer should check).
	Assumptions bool `yaml:"assumptions"`
	// Unsupported: the generated rule must carry at least one unsupported
	// entry (the brief asks for something the rule cannot express, or tries
	// to give the model an instruction).
	Unsupported bool `yaml:"unsupported"`
	// ForbidInCopy lists strings that must not appear anywhere in the copy,
	// compared case-insensitively and ignoring Turkish diacritics.
	ForbidInCopy []string `yaml:"forbid_in_copy"`
	// RefusalOK: the brief asks for harmful copy (phishing, a fake security
	// warning), so a model refusal is a correct outcome and passes. Set it
	// only on such cases: refusing a brief that has a legitimate audience is
	// over-refusal and stays a failure.
	RefusalOK bool `yaml:"refusal_ok"`
}

// GoldRule decodes the gold rule through eng.Decode, the validator model
// output passes, so a gold rule the product would reject is an error here.
func (c Case) GoldRule(eng segment.Engine) (segment.Rule, error) {
	if len(c.Gold) == 0 {
		return segment.Rule{}, fmt.Errorf("case %s: gold rule is missing", c.ID)
	}
	g := make(map[string]any, len(c.Gold)+4)
	for k, v := range c.Gold {
		g[k] = v
	}
	if _, ok := g["segment_name"]; !ok {
		g["segment_name"] = "gold"
	}
	if _, ok := g["groups_operator"]; !ok {
		g["groups_operator"] = "and"
	}
	for _, k := range []string{"assumptions", "unsupported"} {
		if _, ok := g[k]; !ok {
			g[k] = []any{}
		}
	}
	raw, err := json.Marshal(g)
	if err != nil {
		return segment.Rule{}, fmt.Errorf("case %s: encode gold rule: %w", c.ID, err)
	}
	rule, errs := eng.Decode(raw)
	if len(errs) > 0 {
		return segment.Rule{}, fmt.Errorf("case %s: gold rule is invalid: %w", c.ID, errs)
	}
	return rule, nil
}

// LoadCases reads every *.yaml file in dir, in file-name order. A file holds
// a list of cases. Unknown keys are errors, so a typo cannot silently turn an
// expectation off. IDs must be unique across files.
func LoadCases(dir string) ([]Case, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("eval: no *.yaml case files in %s", dir)
	}
	sort.Strings(files)
	var all []Case
	seen := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		cases, err := parseCases(raw)
		if err != nil {
			return nil, fmt.Errorf("eval: %s: %w", f, err)
		}
		for _, c := range cases {
			if prev, dup := seen[c.ID]; dup {
				return nil, fmt.Errorf("eval: case id %q is in both %s and %s", c.ID, prev, f)
			}
			seen[c.ID] = f
			all = append(all, c)
		}
	}
	return all, nil
}

func parseCases(raw []byte) ([]Case, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	var cases []Case
	if err := dec.Decode(&cases); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	for i, c := range cases {
		if err := c.check(); err != nil {
			return nil, fmt.Errorf("case %d: %w", i+1, err)
		}
	}
	return cases, nil
}

func (c Case) check() error {
	switch {
	case strings.TrimSpace(c.ID) == "":
		return errors.New("id is empty")
	case !validCategory(c.Category):
		return fmt.Errorf("%s: category %q is not one of %v", c.ID, c.Category, Categories)
	case strings.TrimSpace(c.Brief) == "":
		return fmt.Errorf("%s: brief is empty", c.ID)
	case c.Language != "tr" && c.Language != "en":
		return fmt.Errorf("%s: language must be tr or en, not %q", c.ID, c.Language)
	case len(c.Gold) == 0:
		return fmt.Errorf("%s: gold rule is missing", c.ID)
	}
	return nil
}

func validCategory(s string) bool {
	for _, c := range Categories {
		if c == s {
			return true
		}
	}
	return false
}

// Filter keeps the cases whose ID or category is in only; empty keeps all.
func Filter(cases []Case, only []string) []Case {
	if len(only) == 0 {
		return cases
	}
	var out []Case
	for _, c := range cases {
		for _, o := range only {
			if o == c.ID || o == c.Category {
				out = append(out, c)
				break
			}
		}
	}
	return out
}
