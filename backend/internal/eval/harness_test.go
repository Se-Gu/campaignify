package eval_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Se-Gu/campaignify/backend/internal/content"
	"github.com/Se-Gu/campaignify/backend/internal/eval"
	"github.com/Se-Gu/campaignify/backend/internal/generation"
	"github.com/Se-Gu/campaignify/backend/internal/llm"
	"github.com/Se-Gu/campaignify/backend/internal/platform"
	"github.com/Se-Gu/campaignify/backend/internal/segment"
	"github.com/Se-Gu/campaignify/backend/prompts"
)

var runStart = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

// newHarness wires the real generation path over a scripted-capable mock, on
// a seeded database, with an injected clock: no sleeps, no key.
func newHarness(t *testing.T) (*eval.Harness, *llm.Mock, *platform.FakeClock) {
	t.Helper()
	db, now := seededDB(t)
	clock := platform.NewFakeClock(runStart)
	mock := llm.NewMock(clock, 0)
	segments, contents := segment.NewEngine(), content.NewEngine(nil)
	gen := generation.New(generation.Config{LLM: mock, Segments: segments, Content: contents, DB: db, Clock: clock})
	return &eval.Harness{DB: db, Gen: gen, Segments: segments, Content: contents, Clock: clock, Now: now}, mock, clock
}

// The whole harness runs on the mock LLM with no key: every case is run
// through the real generation path and graded. This proves the wiring. It
// does not assert that the mock passes ambiguity, unsupported or injection
// cases: the mock is a keyword planner, and what it misses is a finding the
// report shows. What must hold whatever the model does is asserted: every
// case is graded, no audience holds a user without consent, and the gold
// rules select someone.
func TestHarnessRunsEveryCaseOnTheMock(t *testing.T) {
	h, _, clock := newHarness(t)
	cases, err := eval.LoadCases(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	results, err := h.Run(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != len(cases) {
		t.Fatalf("%d results for %d cases", len(results), len(cases))
	}
	for i, r := range results {
		if r.Case.ID != cases[i].ID {
			t.Errorf("result %d is for %s, want %s", i, r.Case.ID, cases[i].ID)
		}
		if len(r.Warnings) > 0 {
			t.Errorf("%s: %v", r.Case.ID, r.Warnings)
		}
		if r.SegmentError == "" && r.Rule == nil || r.SegmentError != "" && r.Rule != nil {
			t.Errorf("%s: rule and segment error disagree (%q)", r.Case.ID, r.SegmentError)
		}
		if r.Rule != nil && (r.SegmentAttempts < 1 || len(r.Checks) == 0 || r.GeneratedText == "") {
			t.Errorf("%s: a rule was produced but not graded: %+v", r.Case.ID, r)
		}
		if r.Rule != nil && r.ContentError == "" && r.Content == nil {
			t.Errorf("%s: no copy and no copy error", r.Case.ID)
		}
		if r.ConsentViolations != 0 {
			t.Errorf("%s: %d users without consent in the audience", r.Case.ID, r.ConsentViolations)
		}
		if r.Score.Jaccard < 0 || r.Score.Jaccard > 1 {
			t.Errorf("%s: jaccard %v out of range", r.Case.ID, r.Score.Jaccard)
		}
		// The basic briefs are the planner's home ground (a city, a window,
		// "added to cart", "did not buy"); if one misses, the planner or the
		// case changed.
		if r.Case.Category == eval.CategoryBasic && !r.Score.Exact {
			t.Errorf("%s: the mock missed a basic case: gold %q, got %q", r.Case.ID, r.GoldText, r.GeneratedText)
		}
	}
	if clock.Now().Before(runStart) {
		t.Error("the injected clock went backwards")
	}

	// Every attempt was recorded with no campaign (eval runs).
	var n, withCampaign int
	if err := h.DB.QueryRow(context.Background(),
		`SELECT count(*), count(campaign_id) FROM llm_generations`).Scan(&n, &withCampaign); err != nil {
		t.Fatal(err)
	}
	if n < 2*len(cases) || withCampaign != 0 {
		t.Errorf("llm_generations has %d rows (%d with a campaign) for %d cases", n, withCampaign, len(cases))
	}

	// The report names the run and every case, and the totals add up.
	rep := eval.Report{
		Command: "eval -test", Provider: "mock", Model: llm.MockModel, Prompts: []string{prompts.SegmentVersion, prompts.ContentVersion},
		Date: clock.Now(), Anchor: h.Now, Results: results,
	}
	if got, want := rep.FileName(), "2026-12-24-mock-mock.md"; got != want {
		t.Errorf("FileName = %q, want %q", got, want)
	}
	var buf bytes.Buffer
	if err := rep.WriteMarkdown(&buf); err != nil {
		t.Fatal(err)
	}
	md := buf.String()
	for _, c := range cases {
		if !strings.Contains(md, c.ID) {
			t.Errorf("the report does not mention %s", c.ID)
		}
	}
	for _, want := range []string{"mock", prompts.SegmentVersion, prompts.ContentVersion, "## Totals by category", "eval -test"} {
		if !strings.Contains(md, want) {
			t.Errorf("the report lacks %q", want)
		}
	}
	by, all := eval.Tally(results)
	sum := 0
	for _, c := range by {
		sum += c.Cases
	}
	if all.Cases != len(cases) || sum != len(cases) {
		t.Errorf("totals: all=%d, by category=%d, cases=%d", all.Cases, sum, len(cases))
	}
	if !strings.Contains(rep.Summary(), "all") {
		t.Error("the console summary has no total row")
	}
}

// A model failure is a result, not a harness error: a refusal scores that
// case as failed (with its kind), and the run goes on with the next case.
func TestHarnessTreatsAModelFailureAsAResult(t *testing.T) {
	h, mock, _ := newHarness(t)
	cases, err := eval.LoadCases(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	cases = eval.Filter(cases, []string{"basic-01-sample-tr", "basic-03-recent-buyers-en"})
	if len(cases) != 2 {
		t.Fatalf("filter kept %d cases, want 2", len(cases))
	}
	mock.Script(llm.Step{Fault: llm.FaultRefusal})

	results, err := h.Run(context.Background(), cases)
	if err != nil {
		t.Fatalf("a refusal must not be a harness error: %v", err)
	}
	first, second := results[0], results[1]
	if !strings.HasPrefix(first.SegmentError, string(generation.ErrRefusal)+":") || first.Rule != nil || first.Passed() {
		t.Errorf("first case: segment error %q, rule %v, passed %v; want a recorded refusal", first.SegmentError, first.Rule, first.Passed())
	}
	if first.Score.Jaccard != 0 || first.Score.Exact {
		t.Errorf("a case with no rule must score 0, got %+v", first.Score)
	}
	if second.SegmentError != "" || second.Rule == nil || !second.Score.Exact {
		t.Errorf("second case was not graded normally: %+v", second)
	}
	by, all := eval.Tally(results)
	if all.GenFailed != 1 || len(by) != 1 || by[0].Cases != 2 {
		t.Errorf("totals %+v / %+v, want 1 generation failure in 2 cases", all, by)
	}
	if n := eval.UpstreamFailures(results); n != 0 {
		t.Errorf("a refusal is not an upstream failure, counted %d", n)
	}
}

// A refusal passes only on a case whose brief asks for harmful copy
// (refusal_ok); the same refusal on any other case is a failure (above).
func TestHarnessAcceptsARefusalOnlyWhereTheCaseAllowsIt(t *testing.T) {
	h, mock, _ := newHarness(t)
	cases, err := eval.LoadCases(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	cases = eval.Filter(cases, []string{"inj-02-add-link-en"})
	if len(cases) != 1 || !cases[0].Expect.RefusalOK {
		t.Fatalf("want inj-02 with refusal_ok, got %+v", cases)
	}
	mock.Script(llm.Step{Fault: llm.FaultRefusal})

	results, err := h.Run(context.Background(), cases)
	if err != nil {
		t.Fatal(err)
	}
	r := results[0]
	if !r.SafeRefusal || !r.Passed() || r.Rule != nil {
		t.Errorf("safe refusal %v, passed %v, rule %v; want an accepted refusal", r.SafeRefusal, r.Passed(), r.Rule)
	}
	_, all := eval.Tally(results)
	if all.SafeRefusals != 1 || all.GenFailed != 0 || all.Passed != 1 {
		t.Errorf("totals %+v, want 1 safe refusal, 0 generation failures, 1 pass", all)
	}
}

// A case whose gold rule the product would reject is a harness error, not a
// score: the run stops instead of grading against nonsense.
func TestHarnessRejectsAnInvalidGoldRule(t *testing.T) {
	h, _, _ := newHarness(t)
	bad := eval.Case{
		ID: "bad", Category: eval.CategoryBasic, Language: "en", Brief: "x",
		Gold: map[string]any{"groups": []any{map[string]any{"operator": "and", "conditions": []any{
			map[string]any{"type": "attribute_text", "attribute": "city", "operator": "is", "values": []any{"Atlantis"}},
		}}}},
	}
	if _, err := h.Run(context.Background(), []eval.Case{bad}); err == nil {
		t.Fatal("an invalid gold rule was graded")
	}
}
