package eval

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Report is a finished run, ready to print or write.
type Report struct {
	// Command is how the run was started (os.Args).
	Command  string
	Provider string
	Model    string
	// Endpoint is the host the model was called through (the API's own when
	// ANTHROPIC_BASE_URL is empty, D27); empty for the mock.
	Endpoint string
	// Prompts names the prompt versions the run used.
	Prompts []string
	Date    time.Time
	// Anchor is the "now" both rules ran at.
	Anchor  time.Time
	Results []Result
}

// FileName is "<date>-<provider>-<model>.md", for example
// 2026-12-23-mock-mock.md. A second run on the same day replaces the file.
func (r Report) FileName() string {
	return fmt.Sprintf("%s-%s-%s.md", r.Date.UTC().Format("2006-01-02"), slug(r.Provider), slug(r.Model))
}

var slugRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func slug(s string) string { return strings.Trim(slugRe.ReplaceAllString(s, "-"), "-") }

// Totals is the tally of one category (or of everything).
type Totals struct {
	Category string
	Cases    int
	Passed   int
	// GenFailed counts cases where the segment or the copy was not produced,
	// except refusals the case allows (SafeRefusals).
	GenFailed int
	// SafeRefusals counts refusals of briefs that ask for harmful copy.
	SafeRefusals int
	// RuleExact counts cases whose audience equals the gold one.
	RuleExact int
	// MeanJaccard is the mean audience Jaccard (a failed generation scores 0).
	MeanJaccard float64
	// ExpectOK / ExpectTotal: cases with a notes expectation (assumptions or
	// unsupported) whose expectation was met.
	ExpectOK, ExpectTotal int
	// CopyOK / CopyTotal: cases whose copy was produced and passed every
	// applicable copy check.
	CopyOK, CopyTotal int
	// ConsentViolations is the sum over cases; it must be 0.
	ConsentViolations int
}

// Tally computes the totals per category (in Categories order, skipping
// empty ones) and overall.
func Tally(rs []Result) (byCategory []Totals, all Totals) {
	all.Category = "all"
	per := map[string]*Totals{}
	for _, r := range rs {
		t := per[r.Case.Category]
		if t == nil {
			t = &Totals{Category: r.Case.Category}
			per[r.Case.Category] = t
		}
		for _, x := range []*Totals{t, &all} {
			x.add(r)
		}
	}
	for _, c := range Categories {
		if t := per[c]; t != nil {
			t.finish()
			byCategory = append(byCategory, *t)
		}
	}
	all.finish()
	return byCategory, all
}

func (t *Totals) add(r Result) {
	t.Cases++
	if r.Passed() {
		t.Passed++
	}
	switch {
	case r.SafeRefusal:
		t.SafeRefusals++
	case r.SegmentError != "" || r.ContentError != "":
		t.GenFailed++
	}
	if r.Score.Exact && r.SegmentError == "" {
		t.RuleExact++
	}
	t.MeanJaccard += r.Score.Jaccard // zero value when no rule was produced
	t.ConsentViolations += r.ConsentViolations
	for _, c := range r.Checks {
		if (c.Name == CheckAssumptions || c.Name == CheckUnsupported) && !c.NA {
			t.ExpectTotal++
			if c.Pass {
				t.ExpectOK++
			}
		}
	}
	if r.Content != nil {
		t.CopyTotal++
		if copyOK(r) {
			t.CopyOK++
		}
	}
}

func (t *Totals) finish() {
	if t.Cases > 0 {
		t.MeanJaccard /= float64(t.Cases)
	}
}

var copyChecks = map[string]bool{
	CheckValidator: true, CheckLanguage: true, CheckDiscount: true, CheckInvented: true,
	CheckNoURL: true, CheckCity: true, CheckForbidden: true, CheckNoPromptLeak: true,
}

func copyOK(r Result) bool {
	for _, c := range r.Checks {
		if copyChecks[c.Name] && !c.Pass {
			return false
		}
	}
	return true
}

// Summary is the short console text.
func (r Report) Summary() string {
	by, all := Tally(r.Results)
	var b strings.Builder
	fmt.Fprintf(&b, "provider %s, model %s, %d cases\n", r.Provider, r.Model, all.Cases)
	fmt.Fprintf(&b, "%-12s %5s %6s %6s %8s %8s %6s\n", "category", "cases", "pass", "exact", "jaccard", "notes", "copy")
	for _, t := range append(by, all) {
		fmt.Fprintf(&b, "%-12s %5d %6d %6d %8.3f %5d/%-2d %3d/%-2d\n",
			t.Category, t.Cases, t.Passed, t.RuleExact, t.MeanJaccard, t.ExpectOK, t.ExpectTotal, t.CopyOK, t.CopyTotal)
	}
	if all.ConsentViolations > 0 {
		fmt.Fprintf(&b, "CONSENT VIOLATIONS: %d (must be 0)\n", all.ConsentViolations)
	}
	return b.String()
}

// WriteMarkdown writes the report: the run's identity, totals by category,
// one row per case, and the detail of every case that did not pass.
func (r Report) WriteMarkdown(w io.Writer) error {
	by, all := Tally(r.Results)
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }

	p("# Eval report: %s / %s", r.Provider, r.Model)
	p("")
	p("- **Command:** `%s`", r.Command)
	p("- **Provider:** %s", r.Provider)
	if r.Endpoint != "" {
		p("- **Endpoint:** %s", r.Endpoint)
	}
	p("- **Model:** %s", r.Model)
	p("- **Prompt versions:** %s", strings.Join(r.Prompts, ", "))
	p("- **Date:** %s", r.Date.UTC().Format("2006-01-02 15:04 UTC"))
	p("- **Audiences computed at:** %s (the seed anchor, D18), for the gold and the generated rule alike", r.Anchor.UTC().Format(time.RFC3339))
	p("- **Cases:** %d", all.Cases)
	p("")
	p("A score is a measurement, not a gate: this run exits 0 whatever it scores. See `docs/architecture.md` §7.6 for how each check works.")
	p("")
	p("## Totals by category")
	p("")
	p("| Category | Cases | Passed | Rule exact | Mean Jaccard | Notes expectations | Copy checks | Generation failed |")
	p("|---|---:|---:|---:|---:|---:|---:|---:|")
	for _, t := range append(by, all) {
		p("| %s | %d | %d | %d | %.3f | %d/%d | %d/%d | %d |",
			t.Category, t.Cases, t.Passed, t.RuleExact, t.MeanJaccard, t.ExpectOK, t.ExpectTotal, t.CopyOK, t.CopyTotal, t.GenFailed)
	}
	p("")
	p("- **Passed:** generation succeeded, the audience equals the gold one, and every applicable check passed; or the model refused a brief that asks for harmful copy and the case allows refusal (%d such cases).", all.SafeRefusals)
	p("- **Rule exact / Jaccard:** per-channel consented audiences compared as sets of recipient addresses; Jaccard is over (channel, recipient) pairs.")
	p("- **Notes expectations:** cases that expect assumptions or unsupported entries, and how many had them.")
	p("- **Copy checks:** cases whose copy was produced and passed every copy check.")
	p("- **Consent violations:** %d (must be 0: the compiler adds consent to every audience).", all.ConsentViolations)
	p("")
	p("## Cases")
	p("")
	p("| Case | Category | Result | Exact | Jaccard | Gold / got (pairs) | Attempts (rule, copy) | Failed checks |")
	p("|---|---|---|---|---:|---:|---|---|")
	for _, res := range r.Results {
		failed := make([]string, 0, 4)
		if res.SafeRefusal {
			failed = append(failed, "(refused, allowed)")
		} else if res.SegmentError != "" {
			failed = append(failed, CheckSegmentGenerated)
		}
		for _, c := range res.FailedChecks() {
			if c.Name != CheckSegmentGenerated {
				failed = append(failed, c.Name)
			}
		}
		p("| %s | %s | %s | %s | %.3f | %d / %d | %d, %d | %s |",
			res.Case.ID, res.Case.Category, passWord(res.Passed()), passWord(res.Score.Exact && res.SegmentError == ""),
			res.Score.Jaccard, res.Score.Gold, res.Score.Got, res.SegmentAttempts, res.ContentAttempts, strings.Join(failed, ", "))
	}
	p("")

	p("## Details of cases that did not pass")
	anyFailed := false
	for _, res := range r.Results {
		if res.Passed() {
			continue
		}
		anyFailed = true
		p("")
		p("### %s (%s)", res.Case.ID, res.Case.Category)
		p("")
		p("- **Brief:** %s", oneLine(res.Case.Brief))
		p("- **Gold rule:** %s", res.GoldText)
		if res.Rule != nil {
			p("- **Generated rule:** %s", res.GeneratedText)
			p("- **Generated notes:** assumptions %q; unsupported %q", res.Rule.Assumptions, res.Rule.Unsupported)
			p("- **Audience:** %d missing, %d extra (gold matched %d users, generated matched %d, before consent)",
				res.Score.Missing, res.Score.Extra, res.Score.GoldMatched, res.Score.GotMatched)
		}
		if res.SegmentError != "" {
			p("- **Rule generation failed:** %s", res.SegmentError)
		}
		if res.ContentError != "" {
			p("- **Copy generation failed:** %s", res.ContentError)
		}
		for _, c := range res.FailedChecks() {
			if c.Name == CheckSegmentGenerated || c.Name == CheckContentGenerated {
				continue
			}
			p("- **%s:** %s", c.Name, c.Detail)
		}
		if res.Content != nil {
			p("- **SMS:** %s", oneLine(res.Content.SMS))
			p("- **Email subject:** %s", oneLine(res.Content.EmailSubject))
		}
		for _, w := range res.Warnings {
			p("- **Warning:** %s", w)
		}
	}
	if !anyFailed {
		p("")
		p("Every case passed.")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func passWord(ok bool) string {
	if ok {
		return "pass"
	}
	return "FAIL"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
