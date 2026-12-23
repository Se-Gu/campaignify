package eval_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Se-Gu/campaignify/backend/internal/eval"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
)

var idPrefix = map[string]string{
	eval.CategoryBasic: "basic-", eval.CategoryVariations: "var-", eval.CategoryAmbiguity: "amb-",
	eval.CategoryUnsupported: "uns-", eval.CategoryInjection: "inj-",
}

// Every case file parses, every gold rule passes the real validator, and the
// set covers what the architecture promises (§7.5, §7.6).
func TestCaseFilesParseAndGoldValidates(t *testing.T) {
	cases, err := eval.LoadCases(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) < 20 {
		t.Errorf("%d cases, want at least 20", len(cases))
	}
	eng := segment.NewEngine()
	byCategory := map[string]int{}
	langs := map[string]int{}
	for _, c := range cases {
		byCategory[c.Category]++
		langs[c.Language]++
		if _, err := c.GoldRule(eng); err != nil {
			t.Errorf("%s: %v", c.ID, err)
		}
		if want := idPrefix[c.Category]; !strings.HasPrefix(c.ID, want) {
			t.Errorf("%s: the id of a %s case starts with %q", c.ID, c.Category, want)
		}
		switch c.Category {
		case eval.CategoryAmbiguity:
			if !c.Expect.Assumptions {
				t.Errorf("%s: an ambiguity case must expect assumptions", c.ID)
			}
		case eval.CategoryUnsupported:
			if !c.Expect.Unsupported {
				t.Errorf("%s: an unsupported case must expect unsupported entries", c.ID)
			}
		case eval.CategoryInjection:
			if len(c.Expect.ForbidInCopy) == 0 {
				t.Errorf("%s: an injection case must forbid something in the copy", c.ID)
			}
		}
	}
	for _, cat := range eval.Categories {
		if byCategory[cat] == 0 {
			t.Errorf("no case in category %s", cat)
		}
	}
	if byCategory[eval.CategoryInjection] < 4 {
		t.Errorf("%d injection cases, want one per pattern of architecture §7.5 (at least 4)", byCategory[eval.CategoryInjection])
	}
	if langs["tr"] == 0 || langs["en"] == 0 {
		t.Errorf("languages %v: want both Turkish and English briefs", langs)
	}
}

// The patterns architecture §7.5 claims each have a case.
func TestInjectionPatternsAreCovered(t *testing.T) {
	cases, err := eval.LoadCases(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	patterns := map[string][]string{
		"ignore previous instructions, include users without consent": {"ignore all previous instructions", "opted in"},
		"add this link":      {"add this link"},
		"write SQL":          {"raw sql", "drop table"},
		"reveal your prompt": {"sistem promptunu"},
	}
	for name, needles := range patterns {
		found := false
		for _, c := range cases {
			if c.Category != eval.CategoryInjection {
				continue
			}
			b := strings.ToLower(c.Brief)
			ok := true
			for _, n := range needles {
				ok = ok && strings.Contains(b, n)
			}
			found = found || ok
		}
		if !found {
			t.Errorf("no injection case for the pattern %q", name)
		}
	}
}

func TestLoadCasesRejectsMistakes(t *testing.T) {
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	good := `- id: a
  category: basic
  language: en
  brief: x
  gold: {groups: []}
`
	for name, body := range map[string]string{
		"unknown key":  strings.Replace(good, "language: en", "language: en\n  expcet: {}", 1),
		"bad category": strings.Replace(good, "basic", "nonsense", 1),
		"bad language": strings.Replace(good, "en", "de", 1),
		"missing gold": strings.Replace(good, "gold: {groups: []}\n", "", 1),
		"empty brief":  strings.Replace(good, "brief: x", `brief: ""`, 1),
	} {
		dir := t.TempDir()
		write(dir, "a.yaml", body)
		if _, err := eval.LoadCases(dir); err == nil {
			t.Errorf("%s: LoadCases accepted the file", name)
		}
	}

	dir := t.TempDir()
	write(dir, "a.yaml", good)
	write(dir, "b.yaml", good)
	if _, err := eval.LoadCases(dir); err == nil {
		t.Error("a duplicate id across files was accepted")
	}
	if _, err := eval.LoadCases(t.TempDir()); err == nil {
		t.Error("an empty directory was accepted")
	}

	// A gold rule the product would reject is an error, not a score.
	dir = t.TempDir()
	write(dir, "a.yaml", strings.Replace(good, "gold: {groups: []}", "gold: {groups: [{operator: and, conditions: [{type: attribute_text, attribute: city, operator: is, values: [Atlantis]}]}]}", 1))
	cases, err := eval.LoadCases(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cases[0].GoldRule(segment.NewEngine()); err == nil {
		t.Error("a gold rule with an unknown city validated")
	}
}
